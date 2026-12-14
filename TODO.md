# music-daemon TODO

## v0.1.0 (Pre-release Soak)

- Run a read-only (`:ro` / `READ_ONLY_ROOTS`) soak test against a ~60k-track NFS library to verify scan throughput, `GetStats()` / `ListGenreCounts` latency, and MusicBrainz cache hit rates.

## v0.2.0

### Health Checking & Maintenance Simplification

- Add a built-in `music-daemon --healthcheck` CLI flag (exiting `0`/`1` via `/healthz`) so Docker/OCI `HEALTHCHECK` probes don't depend on `wget`/`curl` in minimal container images.
- Refactor `/maintenance/health` into a lightweight System Status strip + tabbed, paginated Library Hygiene queues (grouped by album/folder) loading one tab at a time.

### Incremental Library Scan Folder-Mtime Caching

- Add folder-level `mtime` skip caching in `internal/scanner` so unchanged album directories can skip `os.Stat` fan-outs on large NFS mounts during routine incremental scans.

### Per-User DB Preferences (Multi-Device Sync)

- Add a `preferences` JSONB column on `users` (new migration + `schema.sql`) to store UI preferences server-side when auth is enabled.
- Sync theme mode (`system` / `light` / `dark`), theme preset, custom theme tokens, library density, default sort/direction/view, and global search scope across devices.
- Fall back to cookies (`md_library_prefs`, `md_logs_prefs`, `md_artists_prefs`, `md_search_scope`, `md_tz`, `md_slskd_throttle_dismissed`) and `localStorage` theme keys when auth is disabled or no user session is active.

### Optional Post-Quarantine On-Disk Transcoding

- Optional post-validation FLAC -> Opus/MP3 transcoding step before `promoteStagedTrack`, for users who want smaller on-disk libraries rather than only on-the-fly browser transcoding.

### Post-Import slskd Download Cleanup

- Optionally remove completed download files/transfers from `slskd` (`/downloads` and via `slskd` API) after successful import/promotion—strictly scoped to transfers queued by `music-daemon` itself so manual `slskd` downloads are never touched.
