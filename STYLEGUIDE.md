# STYLEGUIDE.md — UI, Crash-Safety & Modularity Contract

This document defines the UI, motion, responsiveness, and crash-safety standards for `music-daemon`. Every new view, component, and mutation path must follow these rules.

## 1. Layout & Page Headers

Every top-level page (`/`, `/library`, `/import`, `/maintenance/health` / `/health`, `/review`, `/search`, `/artists`, `/settings`, `/audit`, `/logs`, `/stats`, `/duplicates`, `/quarantine`, `/discover`, `/activity`, `/queue`) **must** render the canonical boxed page header component:

```html
<div class="page-header page-header-card">
  <div class="page-header-text">
    <h2>Page Title</h2>
    <p class="page-subtitle">Concise 1-line description of what this view controls.</p>
  </div>
  <div class="actions page-header-actions">
    <!-- Primary & secondary page actions -->
  </div>
</div>
```

- Headers sit directly inside `#main-content` so titles, subtitles, and action buttons align at the exact same vertical height across navigation.
- Detail pages (`/artists/mbz/{mbid}`, `/releases/mbz/{mbid}`, `/albums/local/{id}`) keep their hero/summary cards cleanly below or integrated with the same spacing rhythm.

## 2. Box Geometry, Overflow & Motion

- **Zero positional/scale wobble**: Never use `transform: translateY(...)`, `transform: scale(...)`, or bounce/spring animations on cards, modals, menus, or content containers.
- **Opacity-only transitions**: View swaps, modals, menus, and hover states may use **opacity/color/border** transitions of at most **`90ms`** (`--ease-snappy`), strictly honoring `@media (prefers-reduced-motion: reduce)`.
- **Locked box sizes**:
  - Apply `min-width: 0` on flex/grid children that hold paths, titles, or metadata.
  - Enforce fixed `aspect-ratio: 1` on album/artist/track artwork thumbnails.
  - Truncate long single-line strings cleanly (`white-space: nowrap; overflow: hidden; text-overflow: ellipsis`) or allow safe wrapping (`overflow-wrap: anywhere`) for paths so cards/tables never resize on hover, selection, or live updates.
  - Use `font-variant-numeric: tabular-nums` on durations, counts, years, sizes, bitrates, and timestamps.

## 3. Action & Button Restraint

- Cap visible per-row and per-card action buttons at **at most 2 buttons** (for example: primary action + `⋯` overflow menu, or Play + More).
- Move secondary/destructive actions (edit tags, change cover, backfill lyrics, organize, replace file, delete) into the `⋯` overflow popover or the unified right-click context menu.
- **Always render artist names, album cards, and track rows via shared `_partials.html` templates** (`artist_link`, `album_card`, `track_row`), never linking artist names to filtered `/library?tab=albums&q=` pages.
- Every artist, album, and track card/row must carry `data-ctx-type` (`artist` | `album` | `track`) plus typed `data-ctx-*` / `data-*` metadata for delegated menus.
- Never render inline JS `onclick="..."` handlers with server-interpolated strings; bind behavior via `data-*` attributes and delegated event listeners in the modular frontend scripts (`internal/web/static/core.js`, `search.js`, `upload.js`, `player.js`, `modals_tags.js`, `modals_match.js`, `modals_context.js`).

## 4. Mobile Responsiveness (`<= 1024px` and `<= 640px`)

- **Sidebar drawer (`<= 1024px`)**: Opens as a fixed slide-over drawer above `#main-content` with a dimmed `.sidebar-backdrop`. Collapsed state keeps `transform: translateX(-105%)` off-canvas with zero layout shift or clipping on page content.
- **Tables**: Wrap every wide data table inside `<div class="table-wrap">` (`overflow-x: auto`) so narrow viewports scroll horizontally inside the table container instead of expanding page width.
- **Filter bars & toolbars**: Allow clean `flex-wrap: wrap` stacking without crushed inputs or clipped submit controls.
- **Bottom audio dock**: Reflow cleanly onto compact two-row transport controls (`<= 920px` / `<= 640px`) without hiding seek, play/pause, or close controls.

## 5. Crash & Power-Loss Safety (Mandatory for All Mutations)

1. **Atomic File Writes (never truncate or overwrite in place)**:
   - Use `tagger.AtomicWriteFile` / `tagger.AtomicWriteFileExclusive` / `tagger.AtomicReplaceFile` for audio files, covers, `.lrc` sidecars, config/session JSON, and exported assets.
   - Sequence: create sibling temp file in the same directory -> write -> `Chmod` -> `f.Sync()` -> `f.Close()` -> atomic `os.Rename` -> `tagger.SyncDir(parentDir)`.
   - `tagger.SyncDir` treats `EINVAL`, `ENOTSUP`, `EOPNOTSUPP`, `EBADF`, and `EROFS` gracefully so SMB/FUSE/NTFS mounts work cleanly without masking real I/O failures.
2. **Crash-Safe Two-Step Renames & Orphan Cleanup**:
   - Case-changing or normalized renames use `tagger.TwoStepRename` (`old -> .__mdtmp_mv_<id> -> new`) with an adjacent `.intent` record and parent `SyncDir`, plus startup/scan recovery in `tagger.CleanupOrphanedTempFiles` and upload `.part` cleanup via `app.CleanupOrphanPartFiles`.
3. **Database Transactions**:
   - Wrap multi-row state transitions (multi-artist indexing, audit record creation alongside mutations, batch job updates, batch track/album edits) in explicit PostgreSQL transactions via `Store.withTx`.
4. **Reversible Staged Backups / Audit Undo**:
   - Mutations recording undo state capture pre-change metadata or stage file backups atomically before deletion/overwrite, verifying hashes and newer non-reverted audit entries before executing rollbacks.

## 6. Modularity & Package Boundaries

- Follow `AGENTS.md` package DAG strictly (`domain` pure, `store` owns all SQL, `tagger` enforces `PathGuard`, `httpclient` owns all outbound HTTP, `app` owns service orchestration, `web` stays thin over typed interfaces).
- Keep files cohesive (`< 600` lines preferred) and split large template (`settings_*.html`), JS (`core.js`, `player.js`, `modals_tags.js`, `modals_match.js`, `modals_context.js`, `upload.js`, `search.js`), or handler concerns cleanly by domain rather than letting single files accumulate unrelated behaviors.

## 7. Global OverlayManager, Z-Index Ladder & Search Race Guards

- **`OverlayManager` & Z-Index Ladder**: All floating layers follow one strict z-index ladder (`bottom-dock`: `40` < `floating-bulk-bar`: `45` < `player-queue-pop`: `48` < `upload-float-pill`: `52` < `.menu-pop`: `60` < `#album-ctx-menu`: `70` < `.modal-backdrop`: `80` < `.flash-toast`: `90`). Open `<details class="menu">` `.menu-pop` panels are positioned via `position: fixed` using `getBoundingClientRect()` (auto-flipping upward near viewport bottom) so `.table-wrap` never clips them.
- **Topmost `Esc` & Click-Outside Dismissal**: Opening any overlay pushes onto `OverlayManager`'s stack. Clicking outside closes menus/popovers (and backdrop clicks close modals), while pressing `Esc` closes **only the topmost open overlay**. Non-modal standing alerts (such as `#slskd-leech-banner` on `/`) remain visible until cleared by server state.
- **Search & Fingerprint Race Guard**: Interactive lookups (`search.js:mdSearchMusicBrainz`, `modals_tags.js:fingerprintEditTrack`) stamp a per-container monotonic request sequence (`dataset.mdSearchSeq`) and cancel superseded fetches via `AbortController`. Async response and retry handlers must check staleness before mutating the DOM so delayed MusicBrainz results can never overwrite newer searches or AcoustID matches (`dataset.mdMatchLock === "acoustid"`).

## 8. UX Structure Guide

1. **Unified View, Discography Taxonomy & Edition Switcher**:
   - Local vs. Remote MusicBrainz views on detail pages (`/artists/*`, `/releases/*`, `/albums/local/*`) use a single-button toggle inside `<div class="btn-group view-toggle" role="group" aria-label="View mode">` (`Remote MBZ View` when viewing local state, `Local View` when viewing remote MBZ state) instead of split/divergent dual-button groups.
   - Artist pages use the same ordered release-group taxonomy (`Albums`, `EPs`, `Singles`, `Compilations`, `Live`, `Remixes`, `Soundtracks`, `Appears On`, hiding empty sections) and specific type badges (`Live`, `Remix`, `Soundtrack`, `Compilation`) on both `?tab=discography` and In Library tabs.
   - Release detail pages render compact external `MB ↗` and `LB ↗` links beside the MBID badge (falling back to `release-group/<rgid>`) and group the edition dropdown into two tiers by `(disc_count, track_count)` with nested collapsed `Pressings (N)` disclosures.
2. **Upload & Import Ergonomics (`/import`)**:
   - Present a single clear dropzone and action bar without orphaned step numbers.
   - Validate dropped/selected files inline (`#import-validation-error`) before creating an upload session (flagging unsupported `.rar`/`.7z` archives or empty selections immediately).
   - Provide live byte/track progress (`#upload-progress-wrap`) backed by durable Postgres state (`upload_sessions`, `upload_album_groups`, `upload_session_tracks`), returning HTTP `202 Accepted` when queueing `upload_extract`/`upload_import` jobs (with zero MusicBrainz calls on the critical path to `ready_for_review` and CUE pre-split during extraction), surfacing `match_deferred` (`can_retry` / `can_import_unmatched`) on upstream 503s and `partial_failed` for isolated track failures, and disabling upload controls cleanly with a reason when `RootsReadOnlyMode` is active.
3. **Popup, Modal & Toast Placement**:
   - `#flash-toast-stack` renders at `top: 4rem; right: 1.25rem; z-index: 90` on desktop and `top: 5.5rem; left: 0.65rem; right: 0.65rem` on mobile (`<= 640px`) so it never overlaps the wrapped mobile topbar or bottom dock.
   - `.floating-bulk-bar` (`z-index: 45`) and `.upload-float-pill` (`z-index: 52`) shift upward when `body.has-audio-preview` is active (desktop and `<= 920px` two-row dock) so floating controls never overlap `.bottom-dock`, sidebars, or action bars.
4. **Button & Action Semantics**:
   - Navigation and filters use `<a>` / `GET` (or `hx-get` for live search/polling); state-changing mutations **never** use `GET` or `hx-get` and must use `<form method="post">`, `hx-post`, or `hx-delete`.
   - Destructive actions (delete, purge, revert-actor, unmatch/remove) require confirmation (`hx-confirm` on HTMX controls, `data-confirm` on `<form>` submissions) and `.btn-danger` styling.
   - Disk-mutating buttons disable cleanly with a descriptive `title` when `RootsReadOnlyMode` or `ScanDisabled` is active.
   - Mutating HTMX controls must reference a valid `hx-target` (an existing template ID, `this`, or `closest ...`, or `hx-swap="none"`), rely on `core.js:setInflightDisabled` double-submit guards, and report outcomes via `#flash-toast-stack` (`showFlashToast`) or inline status containers.
