# Dev & Testing Stack

`dev/compose.yml` runs a local test stack with `AUTH_DISABLED=true`, named Docker volumes, and a bundled `slskd` container. Unlike the root [compose.yml](../compose.yml) (which is for real deployments with auth enabled and optional host bind-mounts via `.env`), this setup keeps everything inside Docker volumes so you can wipe it without touching your library.

## Quick Start

```bash
docker compose -f dev/compose.yml up -d --build
```

State lives in named volumes (`pgdata`, `music`, `staging`, `downloads`, `slskd_app`). To wipe everything and start fresh:

```bash
docker compose -f dev/compose.yml down -v
```

Postgres is exposed on `127.0.0.1:5432`, so you can also run `go run ./cmd/music-daemon` directly from the host against it.

## `slskd` Mounts

- `slskd` saves completed transfers into `<downloads>/<leaf_dir>/<filename>` by default.
- Keep `incomplete` and `downloads` on the same mount so completed transfers move atomically.
- Mounting `/downloads:ro` in `music-daemon` works; `music-daemon` copies files into `STAGING_ROOT/slskd-stage` and leaves `/downloads` untouched.

## Integration & Browser Tests

With the dev stack running (or against any test Postgres instance):

```bash
# PostgreSQL integration tests
PG_TEST_DSN="postgres://music:music@127.0.0.1:5432/music_daemon?sslmode=disable" go test -race -count=1 ./internal/store/...

# Playwright E2E smoke tests (defaults to Firefox; set BROWSER=chromium or BROWSER=all)
npm --prefix scripts/e2e install
npx --prefix scripts/e2e playwright install firefox
BASE_URL=[http://127.0.0.1:8080](http://127.0.0.1:8080) node scripts/e2e/e2e_smoke.mjs
```

Or run `./scripts/test-stack.sh --all` to spin up a temporary Postgres container, run the store tests, start `music-daemon`, and run the Playwright suite in one go.
