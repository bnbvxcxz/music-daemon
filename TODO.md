# music-daemon TODO

## v0.0.1

- **Squash SQL Database Migrations**: Collapse `internal/store/migrations/001_init.sql`..`031_wanted_active_index.sql` into a single clean `001_init.sql` baseline (and sync `schema.sql` + `ARCHITECTURE.md`) for the `v0.0.1` release. Treat `v0.0.1` as a fresh-schema baseline (no upgrade path from pre-`0.0.1` dev databases).
- **Release Verification Gates**:
  - `./scripts/check.sh` (format, `go vet`, `golangci-lint`, `node --check`, `arch_test.go`, race-enabled unit tests)
  - `./scripts/drift_check.sh`
  - `./scripts/test-stack.sh --pg-only --pkg ./internal/store`
  - `BROWSER=all ./scripts/test-stack.sh --all` (Playwright E2E across Chromium & Firefox, media/stream, and compose stack smoke)
