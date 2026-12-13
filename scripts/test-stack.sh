#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO_BIN="${GO_BIN:-$(command -v go)}"
WORK_TMP="${TMPDIR:-/tmp}/md-test"
RUN_PG=false
RUN_E2E=false
PG_CONTAINER=""
DAEMON_PID=""

for arg in "$@"; do
  case "${arg}" in
    --pg) RUN_PG=true ;;
    --e2e) RUN_E2E=true ;;
    --all) RUN_PG=true; RUN_E2E=true ;;
    -h|--help)
      echo "Usage: $0 [--pg] [--e2e] [--all]"
      exit 0
      ;;
    *)
      echo "Unknown flag: ${arg}" >&2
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
echo "==> Running go build"
"${GO_BIN}" build -buildvcs=false ./...

echo "==> Running go vet"
"${GO_BIN}" vet ./...

echo "==> Running go test -race -count=1"
"${GO_BIN}" test -race -count=1 ./...

if command -v golangci-lint >/dev/null 2>&1; then
  echo "==> Running golangci-lint"
  golangci-lint run
fi

if command -v docker >/dev/null 2>&1; then
  for compose_file in "${ROOT_DIR}/compose.yml" "${ROOT_DIR}/dev/compose.yml"; do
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
  PG_TEST_DSN="${PG_TEST_DSN}" "${GO_BIN}" test -race -count=1 ./internal/store/...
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
fi

echo "==> All checks passed"
