# Architecture

`music-daemon` is structured as a one-way dependency DAG around a MusicBrainz-backed acquisition and library-maintenance pipeline.

## Core Pipeline

1. **Discovery & Wanted Queue**: Users follow MusicBrainz artists individually or by importing `.txt`/`.csv`/`.json` artist lists, track release groups/releases/tracks via the HTMX UI or import lists (ListenBrainz, Last.fm, M3U, Spotify, YouTube Music, Deezer), and offload interactive modal match searches to the browser via MusicBrainz CORS APIs with server cache fallback.
2. **Acquisition & Anti-Leech Upgrades (`internal/worker`, `internal/slskd`, `internal/ytdlp`, `internal/judge`)**: Background workers query priority-ordered downloaders (`slskd`, `yt-dlp`, plus optional `Source` adapters for qBittorrent/Tidarr/deemix) with capped/gated broad fallback searches, optionally reuse or copy already-owned recordings across releases (`PerReleaseDedupe` / `CrossReleaseCopy`), score candidates with `internal/judge`, and stage downloads into `STAGING_ROOT`. Automated quality upgrades verify existing on-disk recording/title copies, respect per-release cooldowns/caps, and abort when `slskd` reports zero shared files.
3. **Quarantine & Identity Gate (`internal/worker`)**: `QuarantineValidator` probes container/stream integrity (with frame CRC checks, `-map 0:a:0?`, progress-based I/O vs. corruption separation, bounded verdict caching, and single-pass lossless spectral checks), duration sanity, and bitrate floors (exempting `[silence]`). `VerifyStagedIdentity` checks embedded tags, ISRCs, YouTube metadata, and optional AcoustID fingerprints before promotion.
4. **Tagging, Hygiene & Promotion (`internal/tagger`, `internal/lyrics`, `internal/coverart`)**: `promoteStagedTrack` acquires a per-album publish lock, applies normalized tags, ReplayGain, embedded (`SYLT`/eLRC) and remote lyrics sidecars, and cover art, and moves files atomically into `MUSIC_ROOT` through `PathGuard`.
5. **Indexing & Rescan (`internal/scanner`, `internal/subsonic`)**: `scanner` indexes `MUSIC_ROOT` and any `READ_ONLY_ROOTS` into PostgreSQL, and `DebouncedScanner` notifies OpenSubsonic/Navidrome after `MUSIC_ROOT` mutations.

## Package Boundaries

| Package | Responsibility |
| --- | --- |
| `compose.yml` | Local Compose stack (named Docker volumes) |
| `cmd/music-daemon` | Process entrypoint, env/flag loading, dependency wiring, CLI subcommands |
| `internal/domain` | Pure domain types, `TypedMBID` validation, `MonitoringRule` evaluation, search normalization, health registry, panic recovery, actor context (zero `database/sql`, `net/http`, or `os` imports) |
| `internal/httpclient` | Shared pooled HTTP client, `DefaultUserAgent`, interactive priority context, SSRF `ValidateExternalURL` / `NewSafeClient`, and `ProviderBudget` interface |
| `internal/store` | PostgreSQL pool (`statement_timeout` ceiling), advisory-locked transactional SQL migrations (`001_init.sql`..`040_clear_invalid_failed_wanted.sql`), `pg_trgm` & scale indexes, and domain repositories (`TrackRepo`, `ArtistRepo`, `WantedRepo`, `StateRepo`, `AuditRepo`, `JobRepo`, `EntityCacheRepo`, `UploadRepo`) |
| `internal/mb` | MusicBrainz API client, `singleflight` deduplication, and release/label/artist lookup |
| `internal/slskd` | `slskd` search, download queue, and error classification |
| `internal/ytdlp` | `yt-dlp` fallback search and download wrapper |
| `internal/judge` | Candidate release/file scoring and CUE sheet evaluation |
| `internal/matcher` | Local-to-MusicBrainz track and release matching (`ReleaseTrackMBID`, track/disc position tie-breaking, and colliding-title disambiguation) |
| `internal/tagger` | `PathGuard` writable/read-only enforcement, path template formatting, `AlbumGroupDir`, atomic moves, and tag/cover models |
| `internal/scanner` | Library filesystem scanner, `fsnotify` watcher with hygiene write suppression, and within-release vs. cross-release duplicate detection |
| `internal/lyrics` | LRCLIB client and `.lrc`/embedded lyrics persistence |
| `internal/coverart` | Cover Art Archive, iTunes, Fanart.tv, Deezer, and Local Sidecar cover providers |
| `internal/subsonic` | OpenSubsonic/Navidrome client and lifecycle-bound `DebouncedScanner` |
| `internal/app` | Application service layer (`StoreBackend`), split domain interfaces (`HealthQueueBackend`, `CatalogBackend`, `LibraryBackend`, `SettingsBackend`, composed by `Backend` in `internal/app/interfaces.go`), catalog/search/release/artist orchestration, library aggregation, track/album mutations, cover management, upload session & archive import pipeline, and runtime settings/config persistence |
| `internal/worker` | Background scheduler, acquisition/upgrade/lyrics/sweep pipelines, `FFmpegTagBackend`, and AcoustID client |
| `internal/web` | HTTP/HTMX presentation layer with gzip compression & 2 MiB body caps, auth/CSRF/proxy-actor middleware, request parsing, universal MBID/URL search handlers, chunked upload handlers, disk-cached spectrograms & `?size=thumb` 300px cover thumbnails, and HTMX-boosted templates/partials (`settings_*.html`) with `OverlayManager`, split modal scripts (`modals_tags.js`, `modals_match.js`, `modals_context.js`), and continuous docked player; verified by `smoke_test.go`, `ui_contract_test.go`, `ux_cookies_test.go`, and `perf_budget_test.go` |

## MusicBrainz Client & Caching

- **Rate limiting & resilience (`internal/mb`)**: Default spacing is `1100ms` (burst `1`) with `singleflight` request coalescing, a persistent `ProviderBudget`, an interactive priority gate, and a circuit breaker (`ErrUpstreamPaused`). `APIError.Error()` formats HTTP 503/429 concisely without dumping raw JSON bodies.
- **Browse pagination**: `ListArtistReleaseGroups`, `GetReleaseGroupReleases`, and `GetLabelProfile` advance `offset` by the actual number of returned items (MusicBrainz caps `/release` browse pages by track count, so a `limit=100` response can return fewer than 100 releases even when more pages remain).
- **Artist lookups**: `GetArtistProfile` retains `inc=release-groups` (capped by MusicBrainz at 25 entries ordered alphabetically by `gid`) for callers that display the preview directly. Non-discography callers (`catalog_search.go`, `artist_import.go`) use `GetArtistBasic` to omit `release-groups`.
- **Search & ISRC matching**: `SearchReleases` and `SearchRecordings` fall back to `dismax=true` only for non-fielded queries containing Lucene special characters when the primary query returns empty or HTTP 400 (never on 429/5xx). In `metadata_match`, embedded `ISRC` tags trigger `/ws/2/isrc/<ISRC>?inc=artist-credits` before text search, with duration-tolerance and title-similarity checks rejecting bad tags.
- **Stale-cache fallback (`internal/worker/mb_cache.go`)**: Expired `mb_entity_cache` entries are served as stale fallbacks only on HTTP 503, HTTP 429, or `ErrUpstreamPaused`. HTTP 404, invalid MBIDs, and uncached misses always propagate errors.
- **Background auto-match visibility**: `metadata_match` logs a heartbeat summary when a batch processes zero eligible albums (`eligible=0 cooldown=N dismissed=N`) and logs cadence interval skips at `DEBUG`.
- **Durable upload pipeline (`internal/store/upload_repo.go`, `internal/app/upload_*.go`, `internal/worker`)**: Upload extraction (`upload_extract`) and import (`upload_import`) run on the `maintenance` lane (`honorsMBBreaker: false`), while multi-disc AcoustID/MusicBrainz matching (`upload_match`) runs on the `metadata` lane (`honorsMBBreaker: true`) with persisted partial match state and short `match_deferred` 503 retries. Archive budgets and probe concurrency are configured via `UPLOAD_MAX_EXTRACT_BYTES`, `UPLOAD_MAX_EXTRACT_ENTRIES`, `UPLOAD_MIN_FREE_MIB`, and `UPLOAD_PROBE_WORKERS`.

