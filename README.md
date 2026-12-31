# music-daemon

A self-hosted music library manager and downloader built with Go, PostgreSQL, and HTMX.

It indexes your local library, matches metadata against MusicBrainz, grabs missing releases from Soulseek (`slskd`) or `yt-dlp`, tags and organizes files, and triggers scans in [Navidrome](https://www.navidrome.org/) (or any OpenSubsonic server) when new music lands.

## Features

- **Library & metadata**: Indexes existing collections (including read-only mounts you don't want touched), normalizes tags, fetches cover art and lyrics, and writes ReplayGain tags overnight.
- **Artist & list monitoring**: Follow MusicBrainz artists, labels, or ListenBrainz/Last.fm/M3U lists to automatically grab missing albums and EPs without re-downloading what you already have.
- **Quarantine & quality rules**: Checks audio integrity, duration, and transcodes before moving downloads into your library, with configurable quality tiers and upgrade limits.
- **Web UI & player**: Browse by artist, album, folder, or genre; edit tags or fix mismatches manually; organize files by path template; and play tracks directly in the browser.

## Quick Start

### Docker Compose

Run it out of the box with [compose.yml](compose.yml):

```bash
docker compose up -d
```

Open `http://127.0.0.1:8080` to finish first-time setup.

To point it at your own music folder instead of Docker volumes, copy `.env.example` to `.env` and set `MUSIC_ROOT_HOST` (and `HOST_UID`/`HOST_GID` to match your user—avoid running as `0:0`, since `yt-dlp` and `ffmpeg` handle untrusted downloads).

If you're using `slskd`, keep its `incomplete` and `downloads` directories on the same filesystem. Mounting `/downloads:ro` in `music-daemon` is fine—files are staged before tagging and promotion.

### From Source

Requires Go 1.24+, PostgreSQL 15+, `ffmpeg`/`ffprobe`, and optionally `fpcalc` (Chromaprint) and `yt-dlp`.

```bash
export DATABASE_URL="postgres://music:music@127.0.0.1:5432/music_daemon?sslmode=disable"
export MUSIC_ROOT="/path/to/music"
export STAGING_ROOT="/path/to/staging"
go run ./cmd/music-daemon
```

CLI subcommands: `status`, `scan`, `organize`, `backup`.

## Configuration

| Variable | Description |
| --- | --- |
| `DATABASE_URL` | PostgreSQL connection string |
| `HTTP_ADDR` | Listen address (default `:8080`) |
| `MUSIC_ROOT` | Writable primary music library path |
| `STAGING_ROOT` | Writable staging/quarantine path |
| `READ_ONLY_ROOTS` | Comma-separated read-only library paths (indexed only, never modified) |
| `TRUSTED_PROXY_CIDRS` | Comma-separated CIDRs allowed to forward client IP headers (`X-Forwarded-For` / `X-Real-IP`) |
| `SETTINGS_ENCRYPTION_KEY` | Optional AES-256-GCM master key (or `SETTINGS_ENCRYPTION_KEY_FILE`) for encrypting stored API keys/secrets at rest |
| `FANART_TV_API_KEY` | Optional Fanart.tv API key for cover art |
| `DEEZER_ARL` | Optional Deezer ARL token for cover art |
| `DB_STATEMENT_TIMEOUT` | PostgreSQL statement timeout ceiling (default `60s`, `0` disables) |
| `MIN_FREE_DISK_MB` | Minimum free disk space in MiB before downloads/staging (default `2048`, `0` disables) |
| `LOG_LEVEL` | Stderr log verbosity (`debug`, `info`, `warn`, `error`; default `info`) |
| `LOG_DEDUPE_WINDOW` | Suppression window for repeated identical `WARN`/`ERROR` log lines (default `60s`, `0` disables) |

## Database & Upgrades

The `pgdata` volume must stay backwards-compatible across releases. Startup migrations are additive and run inside transactions under a Postgres advisory lock, so upgrading the container image never requires manual database surgery. If a database was migrated by a newer version, an older binary refuses to start instead of mutating data. Back up `pgdata` (or download a backup from `/settings?tab=backup`) before major version bumps.

## Development

For fast local checks (no Docker required):

```bash
./scripts/check.sh
```

For the full stack (unit, lint, drift, compose, Postgres integration, and Playwright E2E — PG and E2E are on by default):

```bash
./scripts/test-stack.sh
./scripts/test-stack.sh --no-pg --no-e2e
./scripts/test-stack.sh --pg-only
./scripts/test-stack.sh --e2e-only
BROWSER=all ./scripts/test-stack.sh --all
./scripts/test-stack.sh --soak
```

Player keyboard shortcuts (when the audio bar is active and not typing in an input): `Space` (play/pause), `←` / `→` (seek ±5s), `N` / `P` (next/previous track).

See [ARCHITECTURE.md](ARCHITECTURE.md) for package layout and [STYLEGUIDE.md](STYLEGUIDE.md) for UI/code conventions.

## Commit & Ownership

Use conventional commit prefixes (`feat:`, `fix:`, `perf:`, `test:`, `docs:`, `chore:`), without `Phase N:` prefixes or `Co-authored-by:` / AI trailers. Contributors own and are responsible for every line of code they ship, regardless of what tools helped write it

## AI Disclosure

This codebase was made using AI tooling, I babysat it the whole way through and it gets tested on my own ~70k library before each full release, but I would still understand if you'd not be interested. 

## License

`AGPL-3.0-or-later` - see [LICENSE](LICENSE).
