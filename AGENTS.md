# AGENTS.md — Engineering & Verification Guide

## Module Boundaries & Invariants

1. **`internal/domain` Purity**: Zero `database/sql`, `net/http`, or `os` imports. Keep core domain types (`Artist`, `ReleaseGroup`, `Release`, `TrackManifest`, `WantedItem`) and helpers (`FirstNonEmpty`, `ServiceHealthRegistry`, `NormalizeSearch`) dependency-free.
2. **`PathGuard` Read-Only Invariant (`internal/tagger/pathguard.go`)**:
   - Every write, move, tag edit, cover write, or `.lrc` sidecar write **must** go through `PathGuard.AssertWritablePath` / `PathGuard.IsReadOnlyPath`.
   - Read-only mounts (`READ_ONLY_ROOTS`) are indexed by `scanner` but never mutated, tagged, or deleted.
3. **Quarantine & Tag Gate (`internal/worker/`)**:
   - All downloaded or uploaded audio files pass `QuarantineValidator` and `VerifyStagedIdentity` before `promoteStagedTrack`, serialized by a per-album directory publish lock.
   - `promoteStagedTrack` applies `ApplyTrackHygiene` (respecting `PathGuard`) and triggers debounced OpenSubsonic scans on `MUSIC_ROOT` mutations.
4. **Search-Only Guardrail & Directory Validation (`internal/web/fs_browse.go`)**:
   - `music_root` and `staging_root` must exist and pass write probes before saving in `/settings` or `/setup`.
   - When either root is missing or non-writable, mutating acquisition, scan, upload, organize, and quarantine-promotion endpoints return `409 Conflict`, worker pipelines pause, and the UI shows a setup banner.
5. **PostgreSQL Isolation & Migrations (`internal/store/`)**:
   - All SQL and Postgres-specific syntax lives inside `internal/store/` repositories (`TrackRepo`, `ArtistRepo`, `WantedRepo`, `StateRepo`, `AuditRepo`, `JobRepo`, `UserRepo`, `EntityCacheRepo`). Never import `database/sql` or call `.DB().Query...` / `.DB().Exec...` from `internal/app`, `internal/web`, `internal/worker`, `internal/scanner`, or `internal/lyrics`.
   - Use strictly additive numbered SQL migrations (`internal/store/migrations/`) executed inside explicit transactions under a Postgres advisory lock, and keep `schema.sql` in sync.
6. **HTTP Client & SSRF Invariant (`internal/httpclient/`)**:
   - Never instantiate raw `http.Client`, `http.Get`, `http.Post`, or `http.DefaultClient` outside `internal/httpclient/`. Use `httpclient.NewClient` or `httpclient.NewSafeClient` (SSRF-guarded) for all outbound requests.
   - Read environment variables (`os.Getenv` / `os.LookupEnv`) only in `cmd/music-daemon/` config loading.
7. **HTMX & Security Conventions (`internal/web/`)**:
   - Never block SSR page renders on external HTTP calls; render local DB data immediately and hydrate remote data asynchronously.
   - Do not use inline JS `onclick` handlers with interpolated strings in templates; use `data-*` attributes with delegated event listeners.
   - Any partial container using `hx-select="unset"` inside `#main-content` (`hx-boost="true"`) **must** set `hx-disinherit="hx-select hx-target hx-swap"` so nested `hx-delete`/`hx-post` controls don't inherit outer targets or swap the sidebar.
   - Multi-user PBKDF2-SHA256 session cookies carry `(username, role)`; admin routes require `admin` role or `TRUSTED_PROXY_CIDRS`-verified proxy headers; CSRF middleware blocks cross-site `Sec-Fetch-Site` and `Origin: null`.
8. **Typed MBID Contract**:
   - Keep MusicBrainz IDs strictly typed by role — never pass a `release_group_mbid` to `/ws/2/release/{id}` or mix fields:
     - `artist_mbid` -> `/artists/mbz/{artist_mbid}` (artist profile + Release Group discography).
     - `release_group_mbid` -> `/release-groups/mbz/{rg_mbid}` (canonical album page with edition/pressing switcher).
     - `release_mbid` -> `/releases/mbz/{release_mbid}` or `?release={release_mbid}` on the release-group page (specific pressing).
     - `recording_mbid` / `release_track_mbid` -> track-level identity for per-track grab, AcoustID, and tagging.
9. **UI Partial, `OverlayManager` & Mutation Contracts**:
   - Render shared artist links, album cards, and track rows via `_partials.html` with `data-ctx-type` (`artist` | `album` | `track`) and `data-ctx-*` metadata for delegated right-click / `⋯` menus.
   - Manage all popovers, context menus, `.menu-pop` dropdowns (positioned `fixed` via `getBoundingClientRect()` so `.table-wrap` never clips them), and modals through `OverlayManager` (`Esc` closes only the topmost overlay).
   - Every mutating endpoint follows: `requireWritable` -> atomic FS write (`AtomicWriteFile` / `TwoStepRename`) + DB `withTx` -> `Audit.Record(actor, undoPayload)` -> `redirectTarget`/`writeJSON`.
10. **Smart Caching Contract (`mb_entity_cache` + `singleflight` + Disk Cover Cache)**:
    - Cache MB artist/release-group/release JSON in `mb_entity_cache` with TTLs and hit-count pruning; coalesce concurrent upstream MB/cover/AcoustID requests with `singleflight`; serve disk-cached covers/artist photos with `ETag` + long cache headers.
11. **License (`AGPL-3.0-or-later`)**:
    - Keep all Go code clean-room under `AGPL-3.0-or-later` (see `LICENSE`).

## Canonical Shared Helpers

Do not reimplement common utilities in leaf packages; reuse the canonical homes:

- **`internal/domain`**: Pure dependency-free domain helpers — string/slice helpers (`FirstNonEmpty`, `ContainsFold`, `NormalizeSearch`, `FoldSearchText`), MBID validation/normalization (`IsValidMBID`, `NormalizeMBID`), actor context (`WithActor`, `ActorFromContext`), and `ServiceHealthRegistry`.
- **`internal/matcher`**: Audio extension allowlist and track matching (`IsAudioFile`, `FilterAudioFiles`, `NormalizeText`, `MatchEquivalent`). Never define local `isAudioExt` helpers.
- **`internal/httpclient`**: Outbound HTTP clients, SSRF validation (`NewClient`, `NewSafeClient`, `ValidateExternalURL`), URL/query builders (`BuildURL`, `WithQuery`), and bounded JSON/byte request helpers (`DoJSON`, `DoBytes`, `HTTPStatusError`).
- **`internal/web/respond.go` & `internal/web/server.go`**: Standardized HTTP response plumbing (`writeJSON`, `writeJSONError`, `wantsJSON`, `redirectWithFlash`, `redirectTarget`) and route-level writable-root guards (`requireWritable(...)` / `requireWritableRoots`).
- **`internal/store`**: Transaction wrapper (`withTx` in `store.go`) and shared track query scanner (`queryTracks` in `track_repo.go`).

## Design Discipline

Keep the codebase lean, obvious, and free of bloat:

- **No 1-to-1 pass-through wrappers**: Call canonical package functions directly rather than wrapping a single helper to save characters or rename arguments.
- **No speculative abstractions or unused config knobs**: Only introduce interfaces, options, or environment variables with concrete callers and active behavior today.
- **Keep files cohesive (prefer `< 600–800` lines)**: Split large handlers/repositories cleanly by domain responsibility rather than letting single files accumulate unrelated concerns.
- **Single clear responsibility per directory/package**:
  - `dev/`: ephemeral local testing Compose stack (`dev/compose.yml`, named volumes, `AUTH_DISABLED=true`), separate from root `compose.yml`.
  - `domain/`: dependency-free core models, validation, string normalization, and health snapshots.
  - `httpclient/`: shared HTTP clients, SSRF validation, URL builders, status classification, and request logging.
  - `matcher/`: audio file extension allowlist and MusicBrainz track/release matching.
  - `store/`: all PostgreSQL migrations, queries, transactions, and repositories.
  - `app/`: `StoreBackend`, split service interfaces (`interfaces.go`), catalog/library/settings orchestration, and import/upload session pipelines.
  - `worker/`: background scheduling, acquisition/quarantine/hygiene pipelines, and metadata probing/tagging.
  - `web/`: HTTP routes, auth/CSRF/writable guards, request parsing, and HTML/HTMX templates and static assets (`modals_tags.js`, `modals_match.js`, `modals_context.js`).

## Mandatory Verification Gate

- Use `rg -n` to locate symbols and read only the relevant functions/files rather than scanning unrelated files.
- Before finishing any change, run `./scripts/check.sh` (plus `./scripts/drift_check.sh` when touching docs, schema, or routes):

```bash
./scripts/check.sh
```

## Commit & Ownership

- Use conventional commit prefixes (`feat:`, `fix:`, `perf:`, `test:`, `docs:`, `chore:`).
- Never use `Phase N:` prefixes in commit messages, and never add `Co-authored-by:` or AI trailers.
- Contributors own and are responsible for every line of code they ship, regardless of what tools helped write it.
