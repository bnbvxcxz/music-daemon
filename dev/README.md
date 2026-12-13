# Ephemeral Dev & Testing Stack

`dev/` contains the one-command ephemeral testing stack (`dev/compose.yml`). Unlike the root [compose.yml](../compose.yml) (which is the canonical production/deployment template with authentication enabled and optional host bind-mount overrides via `.env`), this stack uses Docker named volumes, enables `AUTH_DISABLED=true`, and bundles a pre-seeded `slskd` container for isolated testing.

## Quick Start

```bash
docker compose -f dev/compose.yml up -d --build
```

All state lives in named Docker volumes (`pgdata`, `music`, `staging`, `downloads`, `slskd_app`)—reset cleanly at any time with `docker compose -f dev/compose.yml down -v`.
Postgres is exposed on `127.0.0.1:5432` so you can also run `go run ./cmd/music-daemon serve` directly from the host.

## `slskd` Mounts & Download Layout
- `slskd` saves completed transfers into the leaf folder (`<downloads>/<leaf_dir>/<filename>`) by default.
- Keep `incomplete` and `downloads` on the same mount for atomic moves.
- Mounting `/downloads:ro` into `music-daemon` is supported; `music-daemon` stages copies into `STAGING_ROOT/slskd-stage` without mutating `/downloads`.

## Running Integration & Browser Smoke Tests

With the dev stack running (or against any test Postgres instance):

```bash
# Real PostgreSQL integration tests
PG_TEST_DSN="postgres://music:music@127.0.0.1:5432/music_daemon?sslmode=disable" go test -race -count=1 ./internal/store/...

# Playwright E2E smoke tests against the running dev stack (Firefox default, or BROWSER=chromium|all)
npm --prefix scripts/e2e install
npx --prefix scripts/e2e playwright install firefox
BASE_URL=http://127.0.0.1:8080 node scripts/e2e/e2e_smoke.mjs
```

You can also run `./scripts/test-stack.sh --all` to spin up an ephemeral Postgres container, run the store integration suite, boot `music-daemon`, and execute the Playwright smoke suite automatically.
