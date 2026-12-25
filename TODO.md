# music-daemon TODO

## v0.0.1

- **Squash SQL Database Migrations**: Collapse `internal/store/migrations/001_init.sql`..`031_wanted_active_index.sql` into a single clean `001_init.sql` baseline (and sync `schema.sql` + `ARCHITECTURE.md`) for the `v0.0.1` release. Treat `v0.0.1` as a fresh-schema baseline (no upgrade path from pre-`0.0.1` dev databases).
- **Release Verification Gates**:
  - `./scripts/check.sh` (format, `go vet`, `golangci-lint`, `node --check`, `arch_test.go`, race-enabled unit tests)
  - `./scripts/drift_check.sh`
  - `./scripts/test-stack.sh --pg-only --pkg ./internal/store`
  - `BROWSER=all ./scripts/test-stack.sh --all` (Playwright E2E across Chromium & Firefox, media/stream, auth, and compose stack smoke)

## Post-v0.0.1 / Backlog

- **Auth & Rate-Limit Hardening**:
  - Migrate password hashing in `internal/app/store_auth.go` / `internal/web/auth.go` from PBKDF2-HMAC-SHA256 to `argon2id` with transparent rehash on login, and raise the minimum password length above 4 characters.
  - Bucket IPv6 addresses by `/56` prefix in `AllowLoginAttempt` (`internal/web/auth.go`) so per-IP login rate limits cannot be bypassed within a subnet.
- **Read-Only 50k-Track NFS Soak Verification**:
  - Run a `:ro` (`READ_ONLY_ROOTS`) soak test against a 50k–60k-track NFS library to verify scan throughput, `/library` / `/stats` / `/maintenance/health` latency, idle heap footprint, and MusicBrainz cache hit rates.
