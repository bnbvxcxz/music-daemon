#!/usr/bin/env bash
set -euo pipefail

run_step() {
  local name="$1"
  shift
  local out
  if ! out="$("$@" 2>&1)"; then
    printf 'FAIL [%s]\n%s\n' "$name" "$out" >&2
    exit 1
  fi
}

unformatted="$(gofmt -l .)"
if [[ -n "$unformatted" ]]; then
  printf 'FAIL [gofmt]\n%s\n' "$unformatted" >&2
  exit 1
fi

run_step "go build" go build -buildvcs=false ./...
run_step "go vet" go vet ./...
run_step "golangci-lint" golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...
run_step "go test" go test -race -count=1 ./...

printf 'check.sh: ALL CHECKS PASSED\n'
