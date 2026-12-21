music-daemon TODO

v0.1.0

Implementation items are ordered from lowest to highest difficulty and arranged so shared primitives (presets, settings, ffmpeg helpers, and scanner state) are built before features that depend on them, avoiding duplicate code. Release verification gates sit at the end once all features land.

1. Health Checking & Maintenance Simplification

Add a built-in music-daemon --healthcheck CLI flag (exiting 0/1 via /healthz) so Docker/OCI HEALTHCHECK probes don't depend on wget/curl in minimal container images.

Refactor /maintenance/health into a lightweight System Status strip + tabbed, paginated Library Hygiene queues (grouped by album/folder) loading one tab at a time, with direct bulk/per-item actions (re-match, fetch/embed covers, edit tags, quarantine/delete, retry/cancel jobs).

2. Low-Data Mode

Add a Settings toggle for Low-Data Mode to disable cover art delivery and avoid offloading external web requests (remote covers, external artist photos) to the browser.

3. Expanded Built-In Theme Presets

Add curated built-in light and dark theme presets (e.g., Nord, Catppuccin, Solarized, High-Contrast) alongside the default light/dark/system modes and custom token overrides.

Define the canonical preset registry and token schema here before wiring multi-device preference sync.

4. Incremental Library Scan Folder-Mtime Caching

Add folder-level mtime skip caching in internal/scanner so unchanged album directories can skip os.Stat fan-outs on large NFS mounts during routine incremental scans.

5. Per-User DB Preferences (Multi-Device Sync)

Add a preferences JSONB column on users (new migration + schema.sql) to store UI preferences server-side when auth is enabled.

Sync theme mode (system / light / dark), theme preset, custom theme tokens, library density, default sort/direction/view, and global search scope across devices.

Fall back to cookies (md_library_prefs, md_logs_prefs, md_artists_prefs, md_search_scope, md_tz, md_slskd_throttle_dismissed) and localStorage theme keys when auth is disabled or no user session is active.

6. Post-Import slskd Download Cleanup

Optionally remove completed download files/transfers from slskd (/downloads and via slskd API) after successful import/promotion—strictly scoped to transfers queued by music-daemon itself so manual slskd downloads are never touched.

7. Optional Post-Quarantine On-Disk Transcoding

Optional post-validation transcoding/downsampling step before promoteStagedTrack (reusing shared ffmpeg transcoding helpers): downsample hi-res FLAC (flac-hires, e.g. 24-bit/96kHz+) to standard 16-bit/44.1kHz FLAC (flac-standard), or transcode FLAC -> Opus/MP3 for users who want smaller on-disk libraries rather than only on-the-fly browser transcoding.

8. Post-Download Audio Verification & Quarantine Hardening

Enable frame CRC checking (internal/worker/quarantine.go — FFmpegStreamChecker.VerifyStream): add -err_detect crccheck to catch damaged FLAC/Soulseek frames that decode without a hard container error.

Exclude non-audio streams (internal/worker/quarantine.go): add -map 0:a:0? so corrupt embedded cover art does not emit stderr and quarantine an otherwise clean, playable track.

Distinguish I/O errors from corrupt audio (internal/worker/quarantine.go): add -progress pipe:1 and parse out_time_us=; only return ErrCorruptAudio when the decoder actually decoded audio time before failing, treating missing/timed-out ffmpeg or unreadable/slow mounts as unchecked.

Cache integrity verdicts & reduce ffmpeg passes (internal/worker/quarantine.go): cache verdicts by (path, size, mtime) in a bounded LRU so multi-track album validations don't re-decode the same files; consider parallel split-decoding on tracks >= 90s with overlap, and consolidate the 4 separate ffmpeg spawns per lossless file (1 full decode + 3 measureAudioBandRMS passes) into fewer passes.

ISRC-to-recording resolution (internal/worker/identity_gate.go): when a staged file carries an ISRC but no MusicBrainz Recording MBID, resolve it against the release manifest (guarding against off-release, repeated, or double-claimed ISRCs) before falling back to title/duration matching.

9. YouTube (yt-dlp) Identity Verification

Parse titles and uploader channels before promotion (internal/worker/acquire_ytdlp.go): add pre-promotion metadata checks instead of relying solely on optional verifyYtdlpAcoustID (which currently skips verification when no AcoustID API key is configured).

Recognize Artist - Title, Title - Artist, Artist「Title」, and | Album patterns, plus artist channels (- Topic, VEVO, Official).

Distinguish YouTube Music song results (structured artist/album metadata) from regular video uploads, reject music videos (video, mv, clip) while allowing lyric videos/visualizers, and require exact title matching on non-song uploads to block unlisted edits (e.g., "Concept", "Reworked").

10. Matching & Variant Detection Hardening

Expand explicit variant markers (internal/matcher/variants.go): detect tribute, re-recorded/rerecorded, rehearsal, radio_edit vs. single_edit vs. extended vs. alternate_mix, plus mono vs. stereo and clean/edited/censored vs. explicit mismatches.

Add YouTube noise-title filters (internal/matcher/variants.go / internal/ytdlp/): filter out reaction, tutorial/lesson/how to play, full album, discography, fan-made, and 1 hour/10 hour loop uploads.

Loosen MixCredit comparison to token overlap (internal/matcher/variants.go): strip filler words (mix, remix, rework, vip, edit, by, and, x, vs) and match on shared credit tokens instead of exact normalized string equality (e.g., "Avalon Remix" vs. "DJ Avalon Remix").

11. Security & Secrets at Rest

Encrypt sensitive settings at rest (internal/app/store_settings.go, internal/store/): encrypt stored secrets (slskd API key/password, AcoustID API key, Deezer ARL, yt-dlp cookies, Subsonic password) using AES-256-GCM with an env/key-file master key before writing JSON state to Postgres.

Upgrade password hashing & minimum length (internal/app/store_auth.go, internal/web/auth.go): migrate from PBKDF2-HMAC-SHA256 (100,000 iterations) to a memory-hard KDF (argon2id or scrypt) with transparent rehash on login, and raise the minimum password length above 4 characters in CompleteSetup and CreateUser.

Group IPv6 addresses in login rate limiting (internal/web/auth.go — AllowLoginAttempt): bucket IPv6 addresses by /56 prefix instead of exact IP string so attackers cannot bypass per-IP limits within a subnet.

12. Embedded Lyrics & Additional Sources / Import Lists

Read embedded lyrics before hitting remote providers (internal/lyrics/service.go — Service.ProcessTrack): fall back to embedded synchronized (SYLT) and unsynchronized lyrics tags after checking the .lrc sidecar and before querying LRCLIB / remote providers (preserving existing eLRC <mm:ss.xx> word-level timestamps).

Expand import list providers (internal/worker/import_lists.go): add Spotify, YouTube Music, and Deezer playlist import support alongside listenbrainz, lastfm, and m3u.

Optional non-Usenet download sources (internal/worker/source.go): add adapters for qBittorrent, Tidarr, or deemix if additional lossless fallbacks beyond slskd and yt-dlp are needed.

13. Release Groups, Editions & Smart Auto-Matching

Auto-match untagged / :ro albums: When an album has Recording MBIDs or matching tracklists/durations (or gets mapped via Remote MBZ View), match it to the best-fitting Release under that Release Group and persist the Release + Release Group MBIDs in Postgres so it opens at /release-groups/mbz/{rg_mbid} instead of staying at /albums/local/{id} as Local Album (Untagged MBID).

Edition switcher: Add a release/edition switcher on /release-groups/mbz/{rg_mbid} so you can switch specific MusicBrainz releases without hunting for UUIDs.

Multiple versions & primary edition: Allow multiple installed versions of a Release Group at once, deduplicate cleanly if one is switched to match another, and use a designated primary version for initial auto-matching/acquisition (remembered across re-scans and Sync MB).

14. Artist & Album View Consistency

Remove the duplicate Search MusicBrainz button on the local artist profile card (artist_detail.html), and align the second hero box layout with the album view (artwork + metadata/badges on the left, action buttons on the right, moving artist photo upload into an action/modal like Change Artwork).

Drop clickable / Alt-clickable artist links when they're redundant: on an artist's own page, don't link album cards back to the same artist (keep links for Various Artists or differing credits), and on single-artist album pages, don't repeat clickable artist links on every track row.

15. Artist Discography Grouping (Local View)

Group the local artist page into separate sections instead of one flat Local Albums grid: Albums, EPs, Singles, Compilations, and Appears On (releases/soundtracks where the artist only has a few tracks on a Various Artists or multi-artist release).

16. Local Artists, URLs & Homonym Handling

Persist artist matches in DB: MatchLocalArtist (internal/app/catalog_artists.go:382-392) currently skips saving artist_mbid / album_artist_mbid to library_tracks in Postgres (and :ro files can't be tagged on disk). Persist matched Artist MBIDs in the DB so local views reflect matched, monitored, or cached artists right away.

Artist URL structure:

/artists/{id} (numeric): unmatched local artist (replaces ?name=...; keep /artists/local?name=... as a redirect for old links).

/artists/{mbid} (UUID): matched artist's local library view (DB-only, fast).

/artists/mbz/{mbid} (UUID): remote MusicBrainz view (full discography, missing releases, monitoring rules), with a clean 1-to-1 toggle between /artists/{mbid} and /artists/mbz/{mbid}.

Homonyms: Give artists with identical names separate /artists/{id} entries and disambiguate them by comparing their local albums against MusicBrainz discographies.

17. Search, Normalization & Match Artist Modal

Return Artists and Albums alongside Tracks in /search?scope=local, with fuzzy matching, alias indexing, and case/script normalization so CJK, romanized, translated, and slightly misspelled names resolve together (e.g. 전자양 ↔ Electron Sheep ↔ Jeonjayang, 장필순 ↔ Jang Pil Soon ↔ Jang Pill Soon, Haisuinonasa ↔ ハイスイノナサ).

Redesign the Match Artist modal (Aurral-style, with more MBZ context): focused search, artist photo, type/disambiguation, release group count, and known aliases, plus Remove match / Cancel / Save.

18. Health & Stats Performance

Precompute/index /maintenance/health counts (jobs, corrupt, missing_tags, missing_covers, missing_mbids) during library_scan so the overview loads instantly with zero lag.

Precompute/cache GetStatsSummary and /stats?smart=... filter counts so /stats stays under 50ms on 50k–500k+ tracks.

SQL & Database Performance Improvements (Ordered by Difficulty)

Align Partial Index Predicates & Add Missing Zero-Duration Index (internal/store/track_repo.go, internal/store/migrations/)

Rewrite CountTracksMissingReleaseMBID / ListTracksMissingReleaseMBIDPage to use ignore_mb_matching = FALSE (instead of COALESCE(lt.ignore_mb_matching, FALSE) = FALSE) so Postgres uses idx_library_tracks_missing_mbid.

Add a partial index on library_tracks (id) WHERE duration_ms IS NULL OR duration_ms <= 0 and align CountTracksWithZeroDuration / ListTracksWithZeroDurationPage to match it.

Use Existing Summary Tables in GetLibraryStatsSummary (internal/store/track_repo.go)

Stop running a full library_tracks LEFT JOIN library_track_meta with two COUNT(DISTINCT ...) expressions plus ListGenreCounts on every /library load (overview, albums, artists, genres).

Read AlbumCount, ArtistCount, and GenreCount from library_album_summaries, library_artist_summaries, and library_genre_summaries, and count TrackCount / ReadOnlyCnt / WritableCnt from library_tracks alone.

Eliminate Full artists Table Load on /library Page Renders (internal/app/store_library.go, internal/store/artist_repo.go)

populateLibraryAlbumsSQL and populateLibraryArtistsSQL currently call loadDBArtistsAndRGs (which loads all rows from artists) on every page load just to resolve MBIDs for 12–48 items.

Replace with a batch lookup for only the current page's artist names (or store artist_mbid directly in library_artist_summaries / library_album_summaries).

Push /activity Filtering & Pagination into SQL (internal/store/artist_repo.go, internal/store/track_repo.go, internal/app/store_activity.go)

Add SQL WHERE filtering and LIMIT/OFFSET to ListMonitoredReleaseGroupsMissingOwned, ListMonitoredReleaseGroupsWithCounts, and ListTracksCandidateCutoff instead of loading unbounded rows and filtering in Go (loadActivityMissingItems, loadActivityCutoffUnmet).

Consolidate buildTrackPageWhere Search into search_norm (internal/store/track_repo.go)

Replace the 5-branch lt.id IN (SELECT ... UNION ...) subquery (including the library_track_meta join) with a single indexed search_norm trigram/FTS query by ensuring album_artist is included in search_norm.

Persist Cover Presence & Quality Rollups for /maintenance/health and Stats (internal/store/migrations/, internal/store/track_repo.go, internal/app/store_health_ops.go)

Replace ListAlbumDirReps (which groups all library_tracks by directory via strpos/reverse and os.Stats every album folder before paginating missing_covers) with a persisted has_cover flag on library_album_summaries updated during scans.

Roll up format/quality bucket counts in summary tables instead of scanning library_tracks LEFT JOIN library_track_meta with LOWER(COALESCE(...)) in ListFormatCounts, listQualityCounts, and GetStatsSummary.

Keyset/Cursor Pagination for Deep /library Pages (internal/store/track_repo.go, internal/app/store_library.go)

Replace OFFSET + full COUNT(*) / COUNT(*) OVER() on large ListTracksPage, ListAlbumsPage, and ListArtistsPage queries with keyset pagination (and LIMIT + 1 or cached summary totals for unfiltered views).

Release Criteria & Pre-Release Soak

Automated Test Gates: ./scripts/check.sh (unit, race, vet, lint, drift checks, PG integration tests) and BROWSER=all ./scripts/test-stack.sh --all (Playwright E2E across Chromium & Firefox, media/stream, auth, and compose stack smoke) pass cleanly.

Structural Performance Budgets:

SQL-direct GetLibrary (overview, albums, artists, tracks, genres) and GetStats without retaining a full-library in-memory track slice.

Pure-Go fast-path tag/artwork/streaminfo reading for FLAC (with ffprobe fallback for non-FLAC duration/stream metadata or custom tags).

Bounded DOM pagination (<= 50 rows / <= 48 cards per page), resized grid cover thumbnails (?size=thumb), capped SSE /logs/stream subscribers with non-blocking slow-consumer drop, and bounded daily DB/cache pruning.

Concurrency, goroutine-leak, Range (206 Partial Content) seeking, and fuzz smoke tests (cue, PathGuard, splitter/CJK) passing.

Read-Only Soak Verification: Run a read-only (:ro / READ_ONLY_ROOTS) soak test against a 50k–60k-track NFS library to verify scan throughput, GetStats() / GetLibrary() / ListGenreCounts latency, idle heap footprint, and MusicBrainz cache hit rates.

Release & Soak Fixes

Home Page Layout, Scroll & Title

Rename <h2>Launchpad</h2> in internal/web/templates/home.html:4 to <h2>Home</h2> and fix internal/web/static/core.js:842 so the tab title uses music-daemon — <Page> instead of Launchpad — Music Daemon.

Fix the Recently Added card on / (home.html:51) leaving a huge empty vertical gap below the 4 album cards (drop flex-wrap: wrap on stacked column cards).

Fix bottom-of-page scroll clipping behind the fixed .bottom-dock (#audio-preview-bar + .status-footer) so the last rows of Recent Errors & Warnings aren't cut off on desktop or <= 1024px.

Audio Player

Remove hx-disinherit="hx-select hx-target hx-swap" from #release-detail-sync-wrap in internal/web/templates/release_detail.html:2 (scope it to the specific inline HTMX action that needs it) so clicking an artist link doesn't swap <body> and kill playback.

Fix the clipped Cove alt text in the bottom player bar when no cover is loaded.

Queue, Activity & Add-by-MBID

Block Add by MusicBrainz ID and Grab Now from re-queuing items that are already imported or in the library.

In Add by MusicBrainz ID, list Release, Release Group, and Recording (Loosie) explicitly and make Artist and Title optional (auto-resolved from MusicBrainz).

Add Grab All Missing to the Missing tab, scope Retry Failed / Clear Completed to Queue / History, and show a flash message when Retry Failed finds nothing to retry.

Health & Missing Covers

Fix Missing Covers showing 0 on /maintenance/health until clicked for the first time (internal/app/store_health_ops.go:382-388 only computes missingCoversTotal lazily when opening the tab and expires it after 5 minutes).

Remove the embedChecks < 50 cap in collectMissingCovers so albums #51+ with embedded art aren't falsely marked Missing Both, and clearly separate Missing Local Cover from Missing Remote Cover.

Link the /maintenance/health?tab=overview KPI cards directly to their tabs (jobs, corrupt, missing_tags, missing_covers, missing_mbids).

Additional DB & UI/UX Improvements

Completed for v0.1.0 (022 perf indexes, COALESCE removal, search_norm consolidation, ReconcileWantedWithLibrary split, debounced summary refreshes, coalesced health/catalog/wanted counts, read timeouts, settings/cover/health/stats caching, O(1) thumb LRU + prunedir throttle, SetNowPlaying refcount + ?ss= seek, scan serialization/cover/summary consistency, abort-aware MB retries, bounded HTMX polling, Low-Data geometry, mobile scroll indicator, delegated data-*/data-confirm handlers, and keyset ← Prev + audit/artist cursor paging).
