# music-daemon TODO

## v0.1.0

Implementation items are ordered from lowest to highest difficulty and arranged so shared primitives (presets, settings, ffmpeg helpers, and scanner state) are built before features that depend on them, avoiding duplicate code. Release verification gates sit at the end once all features land.

### 1. Health Checking & Maintenance Simplification

- Add a built-in `music-daemon --healthcheck` CLI flag (exiting `0`/`1` via `/healthz`) so Docker/OCI `HEALTHCHECK` probes don't depend on `wget`/`curl` in minimal container images.
- Refactor `/maintenance/health` into a lightweight System Status strip + tabbed, paginated Library Hygiene queues (grouped by album/folder) loading one tab at a time, with direct bulk/per-item actions (re-match, fetch/embed covers, edit tags, quarantine/delete, retry/cancel jobs).

### 2. Low-Data Mode

- Add a Settings toggle for Low-Data Mode to disable cover art delivery and avoid offloading external web requests (remote covers, external artist photos) to the browser.

### 3. Expanded Built-In Theme Presets

- Add curated built-in light and dark theme presets (e.g., Nord, Catppuccin, Solarized, High-Contrast) alongside the default light/dark/system modes and custom token overrides.
- Define the canonical preset registry and token schema here before wiring multi-device preference sync.

### 4. Incremental Library Scan Folder-Mtime Caching

- Add folder-level `mtime` skip caching in `internal/scanner` so unchanged album directories can skip `os.Stat` fan-outs on large NFS mounts during routine incremental scans.

### 5. Per-User DB Preferences (Multi-Device Sync)

- Add a `preferences` JSONB column on `users` (new migration + `schema.sql`) to store UI preferences server-side when auth is enabled.
- Sync theme mode (`system` / `light` / `dark`), theme preset, custom theme tokens, library density, default sort/direction/view, and global search scope across devices.
- Fall back to cookies (`md_library_prefs`, `md_logs_prefs`, `md_artists_prefs`, `md_search_scope`, `md_tz`, `md_slskd_throttle_dismissed`) and `localStorage` theme keys when auth is disabled or no user session is active.

### 6. Post-Import slskd Download Cleanup

- Optionally remove completed download files/transfers from `slskd` (`/downloads` and via `slskd` API) after successful import/promotion—strictly scoped to transfers queued by `music-daemon` itself so manual `slskd` downloads are never touched.

### 7. Optional Post-Quarantine On-Disk Transcoding

- Optional post-validation transcoding/downsampling step before `promoteStagedTrack` (reusing shared `ffmpeg` transcoding helpers): downsample hi-res FLAC (`flac-hires`, e.g. 24-bit/96kHz+) to standard 16-bit/44.1kHz FLAC (`flac-standard`), or transcode FLAC -> Opus/MP3 for users who want smaller on-disk libraries rather than only on-the-fly browser transcoding.

### SQL & Database Performance Improvements (Ordered by Difficulty)

1. **Align Partial Index Predicates & Add Missing Zero-Duration Index** (`internal/store/track_repo.go`, `internal/store/migrations/`)
   - Rewrite `CountTracksMissingReleaseMBID` / `ListTracksMissingReleaseMBIDPage` to use `ignore_mb_matching = FALSE` (instead of `COALESCE(lt.ignore_mb_matching, FALSE) = FALSE`) so Postgres uses `idx_library_tracks_missing_mbid`.
   - Add a partial index on `library_tracks (id) WHERE duration_ms IS NULL OR duration_ms <= 0` and align `CountTracksWithZeroDuration` / `ListTracksWithZeroDurationPage` to match it.
2. **Use Existing Summary Tables in `GetLibraryStatsSummary`** (`internal/store/track_repo.go`)
   - Stop running a full `library_tracks LEFT JOIN library_track_meta` with two `COUNT(DISTINCT ...)` expressions plus `ListGenreCounts` on every `/library` load (`overview`, `albums`, `artists`, `genres`).
   - Read `AlbumCount`, `ArtistCount`, and `GenreCount` from `library_album_summaries`, `library_artist_summaries`, and `library_genre_summaries`, and count `TrackCount` / `ReadOnlyCnt` / `WritableCnt` from `library_tracks` alone.
3. **Eliminate Full `artists` Table Load on `/library` Page Renders** (`internal/app/store_library.go`, `internal/store/artist_repo.go`)
   - `populateLibraryAlbumsSQL` and `populateLibraryArtistsSQL` currently call `loadDBArtistsAndRGs` (which loads all rows from `artists`) on every page load just to resolve MBIDs for 12–48 items.
   - Replace with a batch lookup for only the current page's artist names (or store `artist_mbid` directly in `library_artist_summaries` / `library_album_summaries`).
4. **Push `/activity` Filtering & Pagination into SQL** (`internal/store/artist_repo.go`, `internal/store/track_repo.go`, `internal/app/store_activity.go`)
   - Add SQL `WHERE` filtering and `LIMIT`/`OFFSET` to `ListMonitoredReleaseGroupsMissingOwned`, `ListMonitoredReleaseGroupsWithCounts`, and `ListTracksCandidateCutoff` instead of loading unbounded rows and filtering in Go (`loadActivityMissingItems`, `loadActivityCutoffUnmet`).
5. **Consolidate `buildTrackPageWhere` Search into `search_norm`** (`internal/store/track_repo.go`)
   - Replace the 5-branch `lt.id IN (SELECT ... UNION ...)` subquery (including the `library_track_meta` join) with a single indexed `search_norm` trigram/FTS query by ensuring `album_artist` is included in `search_norm`.
6. **Persist Cover Presence & Quality Rollups for `/maintenance/health` and Stats** (`internal/store/migrations/`, `internal/store/track_repo.go`, `internal/app/store_health_ops.go`)
   - Replace `ListAlbumDirReps` (which groups all `library_tracks` by directory via `strpos`/`reverse` and `os.Stat`s every album folder before paginating `missing_covers`) with a persisted `has_cover` flag on `library_album_summaries` updated during scans.
   - Roll up format/quality bucket counts in summary tables instead of scanning `library_tracks LEFT JOIN library_track_meta` with `LOWER(COALESCE(...))` in `ListFormatCounts`, `listQualityCounts`, and `GetStatsSummary`.
7. **Keyset/Cursor Pagination for Deep `/library` Pages** (`internal/store/track_repo.go`, `internal/app/store_library.go`)
   - Replace `OFFSET` + full `COUNT(*)` / `COUNT(*) OVER()` on large `ListTracksPage`, `ListAlbumsPage`, and `ListArtistsPage` queries with keyset pagination (and `LIMIT + 1` or cached summary totals for unfiltered views).

### Release Criteria & Pre-Release Soak

- **Automated Test Gates**: `./scripts/check.sh` (unit, race, vet, lint, drift checks, PG integration tests) and `BROWSER=all ./scripts/test-stack.sh --all` (Playwright E2E across Chromium & Firefox, media/stream, auth, and compose stack smoke) pass cleanly.
- **Structural Performance Budgets**:
  - SQL-direct `GetLibrary` (`overview`, `albums`, `artists`, `tracks`, `genres`) and `GetStats` without retaining a full-library in-memory track slice.
  - Pure-Go fast-path tag/artwork/streaminfo reading for FLAC (with `ffprobe` fallback for non-FLAC duration/stream metadata or custom tags).
  - Bounded DOM pagination (`<= 50` rows / `<= 48` cards per page), resized grid cover thumbnails (`?size=thumb`), capped SSE `/logs/stream` subscribers with non-blocking slow-consumer drop, and bounded daily DB/cache pruning.
  - Concurrency, goroutine-leak, `Range` (`206 Partial Content`) seeking, and fuzz smoke tests (`cue`, `PathGuard`, `splitter`/CJK) passing.
- **Read-Only Soak Verification**: Run a read-only (`:ro` / `READ_ONLY_ROOTS`) soak test against a 50k–60k-track NFS library to verify scan throughput, `GetStats()` / `GetLibrary()` / `ListGenreCounts` latency, idle heap footprint, and MusicBrainz cache hit rates.

### Release & Soak Fixes

#### Home Page Layout, Scroll & Title

* Rename `<h2>Launchpad</h2>` in `internal/web/templates/home.html:4` to `<h2>Home</h2>` and fix `internal/web/static/core.js:842` so the tab title uses `music-daemon — <Page>` instead of `Launchpad — Music Daemon`.
* Fix the **Recently Added** card on `/` (`home.html:51`) leaving a huge empty vertical gap below the 4 album cards (drop `flex-wrap: wrap` on stacked column cards).
* Fix bottom-of-page scroll clipping behind the fixed `.bottom-dock` (`#audio-preview-bar` + `.status-footer`) so the last rows of `Recent Errors & Warnings` aren't cut off on desktop or `<= 1024px`.

#### Audio Player

* Remove `hx-disinherit="hx-select hx-target hx-swap"` from `#release-detail-sync-wrap` in `internal/web/templates/release_detail.html:2` (scope it to the specific inline HTMX action that needs it) so clicking an artist link doesn't swap `<body>` and kill playback.
* Fix the clipped `Cove` alt text in the bottom player bar when no cover is loaded.

#### Queue, Activity & Add-by-MBID

* Block `Add by MusicBrainz ID` and `Grab Now` from re-queuing items that are already imported or in the library.
* In `Add by MusicBrainz ID`, list `Release`, `Release Group`, and `Recording (Loosie)` explicitly and make `Artist` and `Title` optional (auto-resolved from MusicBrainz).
* Add `Grab All Missing` to the `Missing` tab, scope `Retry Failed` / `Clear Completed` to `Queue` / `History`, and show a flash message when `Retry Failed` finds nothing to retry.

#### Health & Missing Covers

* Fix `Missing Covers` showing `0` on `/maintenance/health` until clicked for the first time (`internal/app/store_health_ops.go:382-388` only computes `missingCoversTotal` lazily when opening the tab and expires it after 5 minutes).
* Remove the `embedChecks < 50` cap in `collectMissingCovers` so albums #51+ with embedded art aren't falsely marked `Missing Both`, and clearly separate **Missing Local Cover** from **Missing Remote Cover**.
* Link the `/maintenance/health?tab=overview` KPI cards directly to their tabs (`jobs`, `corrupt`, `missing_tags`, `missing_covers`, `missing_mbids`).

### Additional DB & UI/UX Improvements

#### Database & Query Performance

* **Add `LOWER(name)` B-tree index on `artists`** (`schema.sql`, `internal/store/migrations/`): `artists` only has `idx_artists_name_trgm` (`gin (name gin_trgm_ops)`); add `CREATE INDEX IF NOT EXISTS idx_artists_lower_name ON artists (LOWER(name))` so `ListArtistsByNames` (`WHERE LOWER(name) = ANY($1)`) and `ListArtists` (`ORDER BY LOWER(name) ASC`) use a direct B-tree index scan.
* **Include tiebreaker `id` in `library_tracks` sort indexes** (`schema.sql`, `internal/store/migrations/`): Extend `(LOWER(track_title), id)`, `(LOWER(artist_credit), id)`, and `(LOWER(album_title), id)` indexes so `trackPageOrderBy` and `trackKeysetInfo` avoid extra `Sort` nodes on deep `/library?tab=tracks` pages.
* **Remove `COALESCE(...)` wrappers on `NOT NULL` boolean columns** (`internal/store/track_repo.go`): Rewrite `smartViewWhereClause` and `ListTracksCandidateCutoffPage` to use `lt.ignore_cutoff = FALSE` / `lt.ignore_mb_matching = FALSE` (with a partial index `WHERE ignore_cutoff = FALSE`) instead of `COALESCE(...)`.
* **Consolidate `ListTracksCandidateCutoffPage` search into `search_norm`** (`internal/store/track_repo.go`): Replace the 4-branch `OR LOWER(...)` predicate with `lt.search_norm LIKE $1 ESCAPE '\'` backed by `idx_library_tracks_search_norm_trgm`.
* **Update `has_cover` on small incremental scans** (`internal/worker/pipeline_library.go`): Run `updateScannedAlbumCoverPresence` after `PersistTrackMeta` regardless of batch size (not only when `len(res.Tracks) > 500`) so `has_cover` stays current on small scans.
* **Extend keyset pagination to filtered `/library`, `/logs?tab=audit`, and `ListGenresPage`** (`internal/store/track_repo.go`, `internal/store/audit_repo.go`): Replace `OFFSET` + `COUNT(*)` / `COUNT(*) OVER()` on filtered `ListAlbumsPageWithCursor`, `ListArtistsPageWithCursor`, `ListGenresPage`, and `ListAuditPage` (`WHERE id < $cursor`).
* **Combine `jobs` count queries in diagnostics** (`internal/store/job_repo.go`): Merge `CountActive`, `CountFailed`, and `CountStale` into a single `COUNT(*) FILTER (...)` query when building footer and health diagnostics.
* **Index `mb_entity_cache (last_accessed_at DESC)`** (`internal/store/cache_repo.go`, `internal/store/migrations/`): Support `PruneOldEntries` (`ORDER BY last_accessed_at DESC OFFSET $1`) without a full-table sort.
* **Split `OR` across joined tables in `ReconcileWantedWithLibrary`** (`internal/store/wanted_repo.go:1040-1046`): Replace `LEFT JOIN library_track_meta ... LEFT JOIN releases ... WHERE m.release_group_mbid = ... OR r.release_group_mbid = ...` with two separate `EXISTS (...)` subqueries so Postgres uses `idx_library_track_meta_rg_mbid` and `idx_releases_release_group_mbid` instead of scanning.
* **Coalesce `FooterStatus` count queries & reuse `statsCached` on `/stats?smart=...`** (`internal/app/store_backend.go:584-591`, `internal/app/store_settings.go:383`): Combine `CountActiveWanted` + `CountWantedFailed` into one `wanted_items` query, combine `CountFailed` + `CountStale` into one `jobs` query, and reuse `statsCached` when warm on `/stats?smart=...` pagination so smart-view pages skip `CountCatalogEntities` and summary rollups.
* **Rate-limit `pruneThumbDir` & use O(1) LRU eviction in `coverThumbMap`** (`internal/web/stream_handlers.go:277,467-485`): `tryWriteThumbToDisk` currently runs `pruneThumbDir` synchronously on every thumbnail cache miss, and `coverThumbMap` does an O(N) linear scan under `coverThumbMu.Lock()` to evict the oldest entry. Throttle `pruneThumbDir` to at most once per 30 minutes (or daily maintenance) and replace the linear scan with an O(1) LRU.
* **Apply `store.WithStatementTimeout` consistently on read paths** (`internal/app/store_settings.go`, `internal/app/store_backend.go`, `internal/app/catalog_search.go`): `GetStatsPaged`, `FooterStatus`, `GetAudit`, and local `Search` lack `store.WithStatementTimeout`, unlike `GetLibrary` and `GetLibraryHealthTab`. Guarding all read-only page queries prevents slow queries from piling up DB connections (`SetMaxOpenConns(25)`).
* **Use an active-stream refcount for `SetNowPlaying`** (`internal/web/stream_handlers.go:734-735`): `handleStreamTrack` calls `SetNowPlaying(true)` and `defer SetNowPlaying(false)` per HTTP request; overlapping `Range` requests or two active tabs can prematurely clear `NowPlaying` when one request finishes. Track active streams with an atomic counter instead of a boolean.
* **Avoid full 5-table `RefreshLibrarySummaries` on single-track mutations** (`internal/store/track_repo_write.go`): `refreshSummariesIfStandalone` currently truncates and recomputes all 5 summary tables on every single-track edit (`ToggleTrackStarred`, `UpdateTrackMetadata`, `UpdateTrackBatchEdit`, `ClearTrackReleaseMBID`, etc.). Use targeted incremental updates (e.g., `starred_tracks ± 1` on `library_stats_rollup`) or a debounced background refresh instead of blocking single-track requests on a full-library rollup.
* **Cache `GetSettings` / `CoverArtConfig` in `StoreBackend`** (`internal/app/store_settings.go`, `internal/web/server.go`, `internal/web/stream_handlers.go`): `renderPage` (`isLowDataMode`) and `handleServeCover` (`thumbsDir` + `isLowDataMode`) call `GetSettings(ctx)` on every HTML render and cover request. Cache the parsed settings snapshot in memory and invalidate on `Save*` mutations to avoid repeated `daemon_state` DB reads.
* **Batch `ListEditionsByReleaseGroup` in `catalog_artists.go`** (`internal/app/catalog_artists.go:332,675`): Replace per-release-group loops calling `ListEditionsByReleaseGroup` / `GetRelease` with a single batched SQL lookup.

#### UI & UX Polish

* **Keyset `← Prev` navigation in `/library`** (`internal/web/templates/library.html`): Preserve backward cursor navigation (via `prev_cursor` stack or browser history) so `← Prev` doesn't fall back to `OFFSET` on deep pages.
* **Migrate remaining inline `onclick` and `onsubmit="return confirm(...)"` handlers** (`internal/web/templates/logs.html`, `release_detail.html`, `duplicates.html`, `health.html`, `artist_detail.html`, `queue.html`): Replace inline `onclick` calls (`toggleLogsPause`, `toggleReleasePseudoTitles`, `openReplaceAlbumModal`, `openInspectInline`) with `data-*` delegated listeners, and convert inline `onsubmit="return confirm(...)"` to `data-confirm="..."` handled by `core.js`.
* **Standardize `/health` links to `/maintenance/health`** (`internal/web/templates/layout.html`, `internal/web/templates/home.html`): Point the footer `slskd: not sharing` badge and Home banner button directly to `/maintenance/health`.
* **Preserve card geometry in Low-Data Mode** (`internal/web/static/app.css`): Use a lightweight styled placeholder box (`visibility: hidden` or `.cover-placeholder`) instead of `display: none !important` on `img.thumb` / `.cover-art-img` so album grids stay aligned without fetching image bytes.
* **Clarify Color Mode vs. fixed Theme Presets** (`internal/web/templates/settings_appearance.html`): Show an explicit note or active-mode indicator when a fixed-mode preset (e.g., `Nord (Dark)`, `Catppuccin Latte`) is selected so switching Color Mode back to `Default` is expected.
* **Active filter summary chip on `/library`** (`internal/web/templates/library.html`): Display an active-filter pill with a one-click `× Clear` link whenever `q`, `genre`, `starred`, or `starred_cutoff` is narrowing the view.
* **Audio player keyboard shortcuts & buffering state** (`internal/web/static/player.js`): Add `Space` (play/pause when not typing in an input), `←`/`→` (seek ±5s), and `N`/`P` (next/previous track) shortcuts, plus a visible buffering/transcode-starting indicator when loading a track.
* **Double-submit protection & loading feedback on mutating actions** (`internal/web/static/core.js`): Disable submit/trigger buttons (`hx-disabled-elt` / `submit` guard) with a brief busy state during `Scan Library`, `Sync MB`, `Grab All Missing`, and `Queue All Upgrades` requests.
* **Overflow scroll indicator on `.table-wrap` for narrow screens** (`internal/web/static/app.css`): Add a subtle right-edge scroll shadow/gradient on horizontally scrollable tables at `<= 1024px` so off-screen `Actions` columns are discoverable.
* **Support seeking (`-ss`) on on-the-fly transcoded streams** (`internal/web/stream_handlers.go:955-958`, `internal/web/static/player.js`): `ffmpeg` pipes `-f ogg pipe:1` without `Accept-Ranges: none` or `?ss=` offset support, so seeking in transcoded ALAC/APE/WV/AIFF tracks stalls or resets to `0:00`. Pass `Accept-Ranges: none` and optional `?ss=` start offset (`-ss` before `-i`).

#### Remote Fetching & Async UX Logic Fixes

* **Cancel retry sleeps on abort in `mdSearchMusicBrainz` and don't block global `mdMBChain` on stale searches** (`internal/web/static/search.js`): `mdSearchMusicBrainz` aborts `fetch` via `AbortController`, but `setTimeout` sleeps in `fetchWithRetry` (`1150ms` rate-limit wait and `1500ms–6000ms` backoff) are not abort-aware, keeping the global `mdMBChain` Promise queue blocked for up to ~10s after the user closes the modal or types a new query. Reject/resolve sleep promises immediately on `ctrl.signal` abort and skip `mdMBChain` queuing when `isStale()` is already true.
* **Strip placeholder `"Unknown Artist"` / `"Unknown Album"` before querying MusicBrainz** (`internal/web/static/search.js`, `internal/web/static/modals_match.js`): `mdBuildMBQuery` currently sends `artist:"Unknown Artist"` / `album:"Unknown Album"` to MusicBrainz for untagged local files, producing garbage or empty results. Treat `"Unknown Artist"` / `"Unknown Album"` as empty so the query falls back cleanly to the non-empty field or user input.
* **Bound & recover HTMX `every 1s` polling on async remote pages** (`internal/web/templates/search.html`, `artist_detail.html`, `label_detail.html`, `release_detail.html`): Add a client-side max-poll cap/backoff and error recovery banner if `Status == "loading"` persists past a reasonable timeout (e.g., 30s) or if the polling endpoint returns an HTTP error, instead of polling `every 1s` indefinitely with a frozen spinner.
* **Prevent stuck `Status == "loading"` and stale error caching in async catalog state** (`internal/app/catalog_artists.go`, `catalog_search.go`, `catalog_labels.go`): Expire stale `loading` entries in `artistState` / `searchState` / `labelState` if their background fetch fails or times out so revisiting the page re-triggers a fresh fetch instead of returning `Status: "loading"` forever, and never cache failed/error responses in `artistCache`.
* **Surface actual server error messages in `modals_match.js` / `modals_tags.js`** (`internal/web/static/modals_match.js`): Parse error responses (`r.text()` / `r.json()`) instead of `Promise.reject()` with no message so users see why a preview or match request failed (e.g., `409 Conflict` read-only root vs. `503` upstream rate limit).
* **Release `b.mu` before Postgres I/O in async catalog fetchers** (`internal/app/catalog_artists.go:939-976`, `internal/app/catalog_search.go:296-312`): `StartArtistFetch` and `StartSearch` hold `b.mu.Lock()` across `store.GetEntityCacheJSON`, `setStateJSON`, `PutEntityCacheJSON`, and `maybePruneEntityCache`, stalling all concurrent HTTP handlers (`GetLibrary`, `GetSettings`, `GetArtistDetail`) during DB writes/prunes. Copy state, drop `b.mu`, then perform DB I/O.
* **Prune `b.labelState` and scope `loadLabelReleaseStatusSets` to the label's releases** (`internal/app/catalog_labels.go:93,99-115`): `b.labelState` grows without bound (unlike `searchState` / `artistState` which use `pruneStateMap`), and `loadLabelReleaseStatusSets` loads every owned release MBID and wanted item in the entire library on every label view instead of querying only the label's release MBIDs.

#### Library Handling & Scan Consistency Fixes

* **Always refresh library summaries when a scan changes or prunes tracks** (`internal/app/store_config.go:313`): `persistScanBatch` runs inside a transaction (skipping `refreshSummariesIfStandalone`), and `finalizeLibraryScan` only calls `AnalyzeLibraryTables` when `dirtyCount > 100`. Scans that add `1–100` tracks or only prune deleted tracks leave `library_album_summaries`, `library_artist_summaries`, `library_genre_summaries`, `library_quality_summaries`, and `library_stats_rollup` stale until 101+ dirty tracks or daily maintenance.
* **Don't skip `PruneMissingTracksForRoots` when a single file has a scan error** (`internal/app/store_config.go:307`): `if len(res.Errors) == 0` skips pruning across the entire library if even one unrelated file fails tag parsing. Only skip pruning for a root if that root's directory walk itself failed, so deleted tracks don't linger as ghost rows.
* **Serialize UI `TriggerLibraryScan` with worker `JobKindLibraryScan`** (`internal/app/store_config.go:228`, `internal/worker/pipeline_library.go`): `TriggerLibraryScan` uses `b.scanMu` / `b.scanRunning` while the worker runs `JobKindLibraryScan` independently, allowing two scans to run concurrently and overwrite `b.scanner.WithExistingTracks(...)` mid-scan. Share one scan lock or route UI scans through the same coordinator.
* **Update `has_cover` in `finalizeLibraryScan`** (`internal/app/store_config.go:304`): UI-triggered `TriggerLibraryScan` does not call `updateScannedAlbumCoverPresence`, unlike the worker scan path. Run cover presence updates on both scan paths.

## v0.2.0

### Release Groups, Editions & Smart Auto-Matching

* **Auto-match untagged / `:ro` albums**: When an album has Recording MBIDs or matching tracklists/durations (or gets mapped via `Remote MBZ View`), match it to the best-fitting Release under that Release Group and persist the Release + Release Group MBIDs in Postgres so it opens at `/release-groups/mbz/{rg_mbid}` instead of staying at `/albums/local/{id}` as `Local Album (Untagged MBID)`.
* **Edition switcher**: Add a release/edition switcher on `/release-groups/mbz/{rg_mbid}` so you can switch specific MusicBrainz releases without hunting for UUIDs.
* **Multiple versions & primary edition**: Allow multiple installed versions of a Release Group at once, deduplicate cleanly if one is switched to match another, and use a designated primary version for initial auto-matching/acquisition (remembered across re-scans and `Sync MB`).

### Artist & Album View Consistency

* Remove the duplicate `Search MusicBrainz` button on the local artist profile card (`artist_detail.html`), and align the second hero box layout with the album view (artwork + metadata/badges on the left, action buttons on the right, moving artist photo upload into an action/modal like `Change Artwork`).
* Drop clickable / Alt-clickable artist links when they're redundant: on an artist's own page, don't link album cards back to the same artist (keep links for `Various Artists` or differing credits), and on single-artist album pages, don't repeat clickable artist links on every track row.

### Artist Discography Grouping (Local View)

* Group the local artist page into separate sections instead of one flat `Local Albums` grid: **Albums**, **EPs**, **Singles**, **Compilations**, and **Appears On** (releases/soundtracks where the artist only has a few tracks on a `Various Artists` or multi-artist release).

### Local Artists, URLs & Homonym Handling

* **Persist artist matches in DB**: `MatchLocalArtist` (`internal/app/catalog_artists.go:382-392`) currently skips saving `artist_mbid` / `album_artist_mbid` to `library_tracks` in Postgres (and `:ro` files can't be tagged on disk). Persist matched Artist MBIDs in the DB so local views reflect matched, monitored, or cached artists right away.
* **Artist URL structure**:
  * `/artists/{id}` (numeric): unmatched local artist (replaces `?name=...`; keep `/artists/local?name=...` as a redirect for old links).
  * `/artists/{mbid}` (UUID): matched artist's local library view (DB-only, fast).
  * `/artists/mbz/{mbid}` (UUID): remote MusicBrainz view (full discography, missing releases, monitoring rules), with a clean 1-to-1 toggle between `/artists/{mbid}` and `/artists/mbz/{mbid}`.
* **Homonyms**: Give artists with identical names separate `/artists/{id}` entries and disambiguate them by comparing their local albums against MusicBrainz discographies.

### Search, Normalization & Match Artist Modal

* Return **Artists** and **Albums** alongside **Tracks** in `/search?scope=local`, with fuzzy matching, alias indexing, and case/script normalization so CJK, romanized, translated, and slightly misspelled names resolve together (e.g. `전자양` ↔ `Electron Sheep` ↔ `Jeonjayang`, `장필순` ↔ `Jang Pil Soon` ↔ `Jang Pill Soon`, `Haisuinonasa` ↔ `ハイスイノナサ`).
* Redesign the **Match Artist** modal (Aurral-style, with more MBZ context): focused search, artist photo, type/disambiguation, release group count, and known aliases, plus `Remove match` / `Cancel` / `Save`.

### Health & Stats Performance

* Precompute/index `/maintenance/health` counts (`jobs`, `corrupt`, `missing_tags`, `missing_covers`, `missing_mbids`) during `library_scan` so the overview loads instantly with zero lag.
* Precompute/cache `GetStatsSummary` and `/stats?smart=...` filter counts so `/stats` stays under 50ms on 50k–500k+ tracks.
