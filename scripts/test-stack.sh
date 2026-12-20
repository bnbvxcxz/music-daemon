#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO_BIN="${GO_BIN:-$(command -v go)}"
WORK_TMP="${TMPDIR:-/tmp}/md-test"
RUN_UNIT=true
RUN_LINT=true
RUN_PG=false
RUN_E2E=false
RUN_FUZZ=false
RUN_SOAK=false
PKGS=()
PG_CONTAINER=""
DAEMON_PID=""

usage() {
  cat <<EOF
Usage: $0 [options]
  --pg             Run PostgreSQL integration tests
  --e2e            Run Playwright E2E smoke tests
  --fuzz           Run 5s fuzz smoke checks (matcher, worker, tagger)
  --soak           Run TestOvernightSoakStability (SOAK_DURATION=30s)
  --all            Run full suite (unit, lint, drift, compose, fuzz, pg, e2e)
  --no-lint        Skip golangci-lint
  --no-unit        Skip go build, go vet, and unit go test
  --pg-only        Run only PostgreSQL integration tests (implies --pg --no-lint --no-unit)
  --e2e-only       Run only Playwright E2E tests (implies --e2e --no-lint --no-unit)
  --pkg <path...>  Target specific Go package(s) for unit/PG tests
  -h, --help       Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --pg) RUN_PG=true; shift ;;
    --e2e) RUN_E2E=true; shift ;;
    --fuzz) RUN_FUZZ=true; shift ;;
    --soak) RUN_SOAK=true; shift ;;
    --all) RUN_PG=true; RUN_E2E=true; RUN_FUZZ=true; shift ;;
    --no-lint) RUN_LINT=false; shift ;;
    --no-unit) RUN_UNIT=false; shift ;;
    --pg-only) RUN_PG=true; RUN_LINT=false; RUN_UNIT=false; shift ;;
    --e2e-only) RUN_E2E=true; RUN_LINT=false; RUN_UNIT=false; shift ;;
    --pkg)
      shift
      if [[ $# -eq 0 || "$1" == -* ]]; then
        echo "Error: --pkg requires at least one package path" >&2
        exit 1
      fi
      while [[ $# -gt 0 && "$1" != -* ]]; do
        PKGS+=("$1")
        shift
      done
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Unknown flag: $1" >&2
      usage >&2
      exit 1
      ;;
  esac
done

cleanup() {
  if [[ -n "${DAEMON_PID}" ]]; then
    kill "${DAEMON_PID}" >/dev/null 2>&1 || true
    wait "${DAEMON_PID}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${PG_CONTAINER}" ]]; then
    docker rm -f "${PG_CONTAINER}" >/dev/null 2>&1 || true
  fi
  rm -rf "${WORK_TMP}"
}
trap cleanup EXIT

mkdir -p "${WORK_TMP}/music" "${WORK_TMP}/staging"

cd "${ROOT_DIR}"

UNIT_PKGS=("./...")
PG_PKGS=("./internal/store/...")
if [[ ${#PKGS[@]} -gt 0 ]]; then
  UNIT_PKGS=("${PKGS[@]}")
  PG_PKGS=("${PKGS[@]}")
fi

if [[ "${RUN_UNIT}" == "true" ]]; then
  echo "==> Running go build"
  "${GO_BIN}" build -buildvcs=false ./...

  echo "==> Running go vet"
  "${GO_BIN}" vet ./...

  echo "==> Running go test -race -count=1"
  "${GO_BIN}" test -race -count=1 "${UNIT_PKGS[@]}"
fi

if [[ "${RUN_LINT}" == "true" ]] && command -v golangci-lint >/dev/null 2>&1; then
  echo "==> Running golangci-lint"
  golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...
fi

if [[ "${RUN_UNIT}" == "true" || "${RUN_LINT}" == "true" ]] && [[ -x "${ROOT_DIR}/scripts/drift_check.sh" ]]; then
  echo "==> Running drift_check.sh"
  "${ROOT_DIR}/scripts/drift_check.sh"
fi

if [[ "${RUN_UNIT}" == "true" || "${RUN_LINT}" == "true" ]] && command -v docker >/dev/null 2>&1; then
  for compose_file in "${ROOT_DIR}/compose.yml"; do
    if [[ -f "${compose_file}" ]]; then
      echo "==> Validating ${compose_file#${ROOT_DIR}/} syntax"
      docker compose -f "${compose_file}" config -q
    fi
  done
fi

start_ephemeral_pg() {
  if [[ -n "${PG_TEST_DSN:-}" ]]; then
    return 0
  fi
  if ! command -v docker >/dev/null 2>&1; then
    echo "PG_TEST_DSN is not set and docker is unavailable" >&2
    exit 1
  fi
  echo "==> Starting ephemeral PostgreSQL container"
  PG_CONTAINER="md-pg-test-$$"
  docker run -d --rm --name "${PG_CONTAINER}" \
    -e POSTGRES_USER=music \
    -e POSTGRES_PASSWORD=music \
    -e POSTGRES_DB=music_test \
    -p 127.0.0.1:0:5432 \
    postgres:16-alpine >/dev/null
  local pg_port
  pg_port="$(docker port "${PG_CONTAINER}" 5432/tcp | head -n1 | awk -F: '{print $NF}')"
  export PG_TEST_DSN="postgres://music:music@127.0.0.1:${pg_port}/music_test?sslmode=disable"
  for _ in $(seq 1 30); do
    if docker exec "${PG_CONTAINER}" pg_isready -h 127.0.0.1 -U music -d music_test >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  echo "PostgreSQL failed to become ready" >&2
  exit 1
}

if [[ "${RUN_PG}" == "true" ]]; then
  start_ephemeral_pg
  echo "==> Running PostgreSQL integration tests"
  PG_TEST_DSN="${PG_TEST_DSN}" "${GO_BIN}" test -race -count=1 "${PG_PKGS[@]}"
fi

if [[ "${RUN_E2E}" == "true" ]]; then
  if [[ ! -d "${ROOT_DIR}/scripts/e2e/node_modules" ]]; then
    echo "Playwright dependencies not installed in scripts/e2e (run: npm --prefix scripts/e2e install)" >&2
    exit 1
  fi
  if [[ -z "${BASE_URL:-}" ]]; then
    start_ephemeral_pg
    if [[ "${RUN_PG}" == "true" && -n "${PG_CONTAINER}" ]]; then
      docker exec "${PG_CONTAINER}" psql -U music -d music_test -c "DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;" >/dev/null
    fi
    echo "==> Starting music-daemon for E2E smoke tests"
    if command -v ffmpeg >/dev/null 2>&1; then
      mkdir -p "${WORK_TMP}/music/E2E Artist/E2E Album"
      ffmpeg -v error -y -f lavfi -i "color=c=0x2563eb:s=320x320" -frames:v 1 "${WORK_TMP}/music/E2E Artist/E2E Album/cover.jpg"
      ffmpeg -v error -y -f lavfi -i "sine=frequency=440:duration=2" -metadata artist="E2E Artist" -metadata album="E2E Album" -metadata title="Track One" -metadata track="1" "${WORK_TMP}/music/E2E Artist/E2E Album/01 - Track One.mp3"
      ffmpeg -v error -y -f lavfi -i "sine=frequency=523:duration=2" -metadata artist="E2E Artist" -metadata album="E2E Album" -metadata title="Track Two" -metadata track="2" "${WORK_TMP}/music/E2E Artist/E2E Album/02 - Track Two.mp3"
    fi
    "${GO_BIN}" build -buildvcs=false -o "${WORK_TMP}/music-daemon" ./cmd/music-daemon
    DATABASE_URL="${PG_TEST_DSN}" \
    HTTP_ADDR="127.0.0.1:18080" \
    MUSIC_ROOT="${WORK_TMP}/music" \
    STAGING_ROOT="${WORK_TMP}/staging" \
    AUTH_DISABLED="true" \
    "${WORK_TMP}/music-daemon" >"${WORK_TMP}/daemon.log" 2>&1 &
    DAEMON_PID=$!
    export BASE_URL="http://127.0.0.1:18080"
    for _ in $(seq 1 30); do
      if curl -sf "${BASE_URL}/healthz" >/dev/null 2>&1; then
        break
      fi
      sleep 1
    done
    if ! curl -sf "${BASE_URL}/healthz" >/dev/null 2>&1; then
      cat "${WORK_TMP}/daemon.log" >&2 || true
      echo "music-daemon failed to become ready on ${BASE_URL}" >&2
      exit 1
    fi
  fi
  echo "==> Running Playwright E2E smoke suite (BROWSER=${BROWSER:-firefox})"
  BASE_URL="${BASE_URL}" BROWSER="${BROWSER:-firefox}" node "${ROOT_DIR}/scripts/e2e/e2e_smoke.mjs"

  if [[ -n "${PG_CONTAINER:-}" ]]; then
    kill "${DAEMON_PID}" >/dev/null 2>&1 || true
    wait "${DAEMON_PID}" >/dev/null 2>&1 || true
    DAEMON_PID=""
    docker exec "${PG_CONTAINER}" psql -U music -d music_test -c "DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;" >/dev/null
    echo "==> Starting auth-enabled music-daemon for E2E auth smoke tests"
    DATABASE_URL="${PG_TEST_DSN}" \
    HTTP_ADDR="127.0.0.1:18081" \
    MUSIC_ROOT="${WORK_TMP}/music" \
    STAGING_ROOT="${WORK_TMP}/staging" \
    AUTH_DISABLED="false" \
    "${WORK_TMP}/music-daemon" >"${WORK_TMP}/daemon-auth.log" 2>&1 &
    DAEMON_PID=$!
    AUTH_URL="http://127.0.0.1:18081"
    for _ in $(seq 1 30); do
      if curl -sf "${AUTH_URL}/healthz" >/dev/null 2>&1; then
        break
      fi
      sleep 1
    done
    echo "==> Running Playwright E2E auth suite (BROWSER=${BROWSER:-firefox})"
    BASE_URL="${AUTH_URL}" BROWSER="${BROWSER:-firefox}" node "${ROOT_DIR}/scripts/e2e/e2e_auth_smoke.mjs"
  fi
fi

if [[ "${RUN_FUZZ}" == "true" ]]; then
  echo "==> Running fuzz smoke checks (5s each)"
  "${GO_BIN}" test -run='^$' -fuzz=FuzzSplitAndCrossScript -fuzztime=5s ./internal/matcher
  "${GO_BIN}" test -run='^$' -fuzz=FuzzParseCueSheet -fuzztime=5s ./internal/worker
  "${GO_BIN}" test -run='^$' -fuzz=FuzzPathGuardAndSanitize -fuzztime=5s ./internal/tagger
fi

if [[ "${RUN_SOAK}" == "true" ]]; then
  echo "==> Running overnight soak stability test (SOAK_DURATION=${SOAK_DURATION:-30s})"
  SOAK_DURATION="${SOAK_DURATION:-30s}" "${GO_BIN}" test -race -v -count=1 -run TestOvernightSoakStability ./internal/web/...
fi

echo "==> All checks passed"
