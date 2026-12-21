#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

RUN_LINT=true
RUN_BUILD_VET=true
RUN_TESTS=true
RUN_RACE=true
RUN_DRIFT=false
DRIFT_EXPLICIT=false
PKGS=()

usage() {
  cat <<EOF
Usage: $0 [options]
  --no-lint        Skip golangci-lint
  --lint-only      Run gofmt, go build, go vet, and golangci-lint only
  --unit           Run go test only (skip gofmt, build, vet, lint, drift)
  --pkg <path...>  Target specific Go package(s) for go test
  --no-race        Run go test without -race
  --drift          Run scripts/drift_check.sh (enabled by default in full mode)
  -h, --help       Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --no-lint)
      RUN_LINT=false
      shift
      ;;
    --lint-only)
      RUN_TESTS=false
      RUN_LINT=true
      shift
      ;;
    --unit)
      RUN_LINT=false
      RUN_BUILD_VET=false
      RUN_TESTS=true
      shift
      ;;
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
    --no-race)
      RUN_RACE=false
      shift
      ;;
    --drift)
      RUN_DRIFT=true
      DRIFT_EXPLICIT=true
      shift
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

# Enable drift check automatically in default full mode.
if [[ "${DRIFT_EXPLICIT}" == "false" && "${RUN_LINT}" == "true" && "${RUN_BUILD_VET}" == "true" && "${RUN_TESTS}" == "true" && ${#PKGS[@]} -eq 0 ]]; then
  RUN_DRIFT=true
fi

if [[ ${#PKGS[@]} -eq 0 ]]; then
  PKGS=("./...")
fi

run_step() {
  local name="$1"
  shift
  local out
  if ! out="$("$@" 2>&1)"; then
    printf 'FAIL [%s]\n%s\n' "$name" "$out" >&2
    exit 1
  fi
}

if [[ "${RUN_BUILD_VET}" == "true" ]]; then
  unformatted="$(gofmt -l .)"
  if [[ -n "$unformatted" ]]; then
    printf 'FAIL [gofmt]\n%s\n' "$unformatted" >&2
    exit 1
  fi

  if command -v node >/dev/null 2>&1; then
    for js in internal/web/static/*.js; do
      [[ "$(basename "$js")" == "htmx.min.js" ]] && continue
      run_step "node --check $(basename "$js")" node --check "$js"
    done
  fi

  run_step "go build" go build -buildvcs=false ./...
  run_step "go vet" go vet ./...
fi

if [[ "${RUN_LINT}" == "true" ]]; then
  run_step "golangci-lint" golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...
fi

if [[ "${RUN_TESTS}" == "true" ]]; then
  TEST_FLAGS=(-count=1)
  if [[ "${RUN_RACE}" == "true" ]]; then
    TEST_FLAGS=(-race "${TEST_FLAGS[@]}")
  fi
  run_step "go test" go test "${TEST_FLAGS[@]}" "${PKGS[@]}"
fi

if [[ "${RUN_DRIFT}" == "true" ]]; then
  run_step "drift_check" ./scripts/drift_check.sh
fi

printf 'check.sh: ALL CHECKS PASSED\n'
