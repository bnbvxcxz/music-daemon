# music-daemon TODO

## v0.1.0 (Release & Soak Fixes)

### Home Page Layout, Scroll & Title

* Rename `<h2>Launchpad</h2>` in `internal/web/templates/home.html:4` to `<h2>Home</h2>` and fix `internal/web/static/core.js:842` so the tab title uses `music-daemon — <Page>` instead of `Launchpad — Music Daemon`.

* Fix the **Recently Added** card on `/` (`home.html:51`) leaving a huge empty vertical gap below the 4 album cards (drop `flex-wrap: wrap` on stacked column cards).

* Fix bottom-of-page scroll clipping behind the fixed `.bottom-dock` (`#audio-preview-bar` + `.status-footer`) so the last rows of `Recent Errors & Warnings` aren't cut off on desktop or `<= 1024px`.

### Audio Player

* Remove `hx-disinherit="hx-select hx-target hx-swap"` from `#release-detail-sync-wrap` in `internal/web/templates/release_detail.html:2` (scope it to the specific inline HTMX action that needs it) so clicking an artist link doesn't swap `<body>` and kill playback.

* Fix the clipped `Cove` alt text in the bottom player bar when no cover is loaded.

### Queue, Activity & Add-by-MBID

* Block `Add by MusicBrainz ID` and `Grab Now` from re-queuing items that are already imported or in the library.

* In `Add by MusicBrainz ID`, list `Release`, `Release Group`, and `Recording (Loosie)` explicitly and make `Artist` and `Title` optional (auto-resolved from MusicBrainz).

* Add `Grab All Missing` to the `Missing` tab, scope `Retry Failed` / `Clear Completed` to `Queue` / `History`, and show a flash message when `Retry Failed` finds nothing to retry.

### Health & Missing Covers

* Fix `Missing Covers` showing `0` on `/maintenance/health` until clicked for the first time (`internal/app/store_health_ops.go:382-388` only computes `missingCoversTotal` lazily when opening the tab and expires it after 5 minutes).

* Remove the `embedChecks < 50` cap in `collectMissingCovers` so albums #51+ with embedded art aren't falsely marked `Missing Both`, and clearly separate **Missing Local Cover** from **Missing Remote Cover**.

* Link the `/maintenance/health?tab=overview` KPI cards directly to their tabs (`jobs`, `corrupt`, `missing_tags`, `missing_covers`, `missing_mbids`).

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

### Health Page Redesign & Precomputed Counts

* Precompute/index `/maintenance/health` counts (`jobs`, `corrupt`, `missing_tags`, `missing_covers`, `missing_mbids`) during `library_scan` so the overview loads instantly with zero lag.

* Redesign the health issue tabs with proper pagination, filtering/sorting, album/folder grouping, and direct bulk/per-item actions (re-match, fetch/embed covers, edit tags, quarantine/delete, retry/cancel jobs).

* Add a `music-daemon --healthcheck` CLI flag (exiting `0`/`1` against `/healthz`) so container healthchecks don't need `wget` or `curl`.

### Performance & Sync

* Precompute/cache `GetStatsSummary` and `/stats?smart=...` filter counts so `/stats` stays under 50ms on 50k–500k+ tracks.

* Add folder-level `mtime` skip caching in `internal/scanner` to avoid redundant `os.Stat` fan-outs on unchanged NFS directories.

* Store per-user UI preferences (theme mode/preset/custom tokens, density, default sort, search scope) in a `preferences` JSONB column on `users`, falling back to cookies/`localStorage` when auth is off.

### Themes, Downloads & Misc

* Add built-in light/dark theme presets (Nord, Catppuccin, Solarized, High-Contrast).

* Optional post-quarantine transcoding/downsampling before promoting tracks to the library: downsample hi-res FLAC (`flac-hires`, e.g. 24-bit/96kHz+) to standard 16-bit/44.1kHz FLAC (`flac-standard`), or transcode FLAC → Opus/MP3.

* Optional post-import `slskd` cleanup (remove completed files/transfers from `/downloads` and `slskd`, strictly scoped to transfers queued by `music-daemon`).

* Low-Data Mode toggle in Settings to disable cover delivery and external browser requests.
