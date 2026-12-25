package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func openTestPostgres(t *testing.T) *Store {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PG_TEST_DSN"))
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	}
	if dsn == "" {
		if strings.TrimSpace(os.Getenv("REQUIRE_PG_TESTS")) == "1" {
			t.Fatal("REQUIRE_PG_TESTS=1 but PG_TEST_DSN / TEST_DATABASE_URL is not set")
		}
		t.Skip("PG_TEST_DSN / TEST_DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset public schema: %v", err)
	}
	return New(db)
}

func TestPostgresMigrationsAdvisoryLockAndCoreQueries(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()

	migs, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	if len(migs) < 6 {
		t.Fatalf("expected at least 6 migrations, got %d", len(migs))
	}

	// 1. Concurrent Store.Migrate calls must serialize safely via pg_advisory_lock.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- st.Migrate(ctx)
		}()
	}
	wg.Wait()
	close(errs)
	for mErr := range errs {
		if mErr != nil {
			t.Fatalf("concurrent Migrate failed: %v", mErr)
		}
	}

	// Verify all migration versions recorded and Ping succeeds.
	if err := st.Ping(ctx); err != nil {
		t.Fatalf("Store.Ping failed: %v", err)
	}
	var migCount int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&migCount); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if migCount != len(migs) {
		t.Fatalf("schema_migrations count = %d, want %d", migCount, len(migs))
	}

	// Idempotent second migration pass.
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("idempotent Migrate failed: %v", err)
	}

	// 2. ON CONFLICT upserts + search_norm + SearchTracks.
	relMBID := "11111111-1111-4111-8111-111111111111"
	recMBID := "22222222-2222-4222-8222-222222222222"
	initial := []ScannedTrackInput{
		{
			Path:          "/tmp/music_root/Bjork/Homogenic/01 - Joga.flac",
			ReleaseMBID:   relMBID,
			RecordingMBID: recMBID,
			ArtistCredit:  "Björk",
			AlbumArtist:   "Björk",
			AlbumTitle:    "Homogenic",
			TrackTitle:    "Jóga",
			DiscNumber:    1,
			TrackNumber:   1,
			DurationMS:    305000,
			Format:        "flac",
			BitrateKbps:   900,
			BitDepth:      16,
			SampleRate:    44100,
			SizeBytes:     35000000,
			Genres:        "Electronic",
			Year:          1997,
		},
		{
			Path:         "/tmp/music_root/Misc/100% _underscore.flac",
			ArtistCredit: "Special Artist",
			AlbumArtist:  "Special Artist",
			AlbumTitle:   "Edge Cases",
			TrackTitle:   "Track 100% _underscore",
			DiscNumber:   1,
			TrackNumber:  2,
			DurationMS:   180000,
			Format:       "flac",
			BitrateKbps:  850,
			SizeBytes:    20000000,
		},
		{
			Path:         "/tmp/music_root/Stale/removed.flac",
			ArtistCredit: "Gone Artist",
			AlbumArtist:  "Gone Artist",
			AlbumTitle:   "Gone Album",
			TrackTitle:   "Removed",
			DiscNumber:   1,
			TrackNumber:  1,
			DurationMS:   120000,
			Format:       "flac",
		},
		{
			Path:         "/tmp/music_root_other/Keep/other.flac",
			ArtistCredit: "Other Artist",
			AlbumArtist:  "Other Artist",
			AlbumTitle:   "Other Album",
			TrackTitle:   "Kept",
			DiscNumber:   1,
			TrackNumber:  1,
			DurationMS:   200000,
			Format:       "flac",
			ReadOnly:     true,
		},
	}
	if err := st.Tracks().PersistScannedTracks(ctx, initial); err != nil {
		t.Fatalf("PersistScannedTracks initial: %v", err)
	}
	if err := st.Tracks().PersistScannedTrackMeta(ctx, initial); err != nil {
		t.Fatalf("PersistScannedTrackMeta initial: %v", err)
	}

	// Re-upsert same path with updated metadata via ON CONFLICT (path) DO UPDATE.
	updated := []ScannedTrackInput{
		{
			Path:          "/tmp/music_root/Bjork/Homogenic/01 - Joga.flac",
			ReleaseMBID:   relMBID,
			RecordingMBID: recMBID,
			ArtistCredit:  "Björk",
			AlbumArtist:   "Björk",
			AlbumTitle:    "Homogenic (Remaster)",
			TrackTitle:    "Jóga",
			DiscNumber:    1,
			TrackNumber:   1,
			DurationMS:    306000,
			Format:        "flac",
			BitrateKbps:   1050,
			BitDepth:      24,
			SampleRate:    48000,
			SizeBytes:     42000000,
			Genres:        "Art Pop",
			Year:          1997,
		},
	}
	if err := st.Tracks().PersistScannedTracks(ctx, updated); err != nil {
		t.Fatalf("PersistScannedTracks conflict update: %v", err)
	}
	if err := st.Tracks().PersistScannedTrackMeta(ctx, updated); err != nil {
		t.Fatalf("PersistScannedTrackMeta conflict update: %v", err)
	}

	cnt, err := st.Tracks().CountTracks(ctx)
	if err != nil {
		t.Fatalf("CountTracks: %v", err)
	}
	if cnt != 4 {
		t.Fatalf("CountTracks after upsert = %d, want 4", cnt)
	}

	// SearchTracks using folded ASCII queries against diacritic metadata via search_norm.
	for _, q := range []string{domain.FoldSearchText("Björk"), domain.FoldSearchText("Jóga")} {
		hits, err := st.Tracks().SearchTracks(ctx, q)
		if err != nil {
			t.Fatalf("SearchTracks(%q): %v", q, err)
		}
		if len(hits) != 1 || hits[0].AlbumTitle != "Homogenic (Remaster)" || hits[0].BitrateKbps != 1050 || hits[0].SampleRate != 48000 {
			t.Fatalf("unexpected SearchTracks hits for %q: %+v", q, hits)
		}
	}

	// SearchTracks with literal LIKE special chars (% and _).
	escHits, err := st.Tracks().SearchTracks(ctx, "100% _under")
	if err != nil {
		t.Fatalf("SearchTracks(escaped): %v", err)
	}
	if len(escHits) != 1 || escHits[0].Path != "/tmp/music_root/Misc/100% _underscore.flac" {
		t.Fatalf("unexpected SearchTracks escaped hits: %+v", escHits)
	}

	// StateRepo ON CONFLICT (key) DO UPDATE.
	if err := st.State().SetJSON(ctx, "test_key", map[string]int{"v": 1}); err != nil {
		t.Fatalf("SetJSON v1: %v", err)
	}
	if err := st.State().SetJSON(ctx, "test_key", map[string]int{"v": 2}); err != nil {
		t.Fatalf("SetJSON v2: %v", err)
	}
	var stateVal map[string]int
	if ok, err := st.State().GetJSON(ctx, "test_key", &stateVal); err != nil || !ok || stateVal["v"] != 2 {
		t.Fatalf("GetJSON after upsert = (%v, %v, %+v), want v=2", ok, err, stateVal)
	}

	// 3. PruneMissingTracksForRoot scoped to /tmp/music_root (must prune removed.flac, keep sibling root /tmp/music_root_other).
	pruned, err := st.Tracks().PruneMissingTracksForRoot(ctx, "/tmp/music_root", []string{
		"/tmp/music_root/Bjork/Homogenic/01 - Joga.flac",
		"/tmp/music_root/Misc/100% _underscore.flac",
	})
	if err != nil {
		t.Fatalf("PruneMissingTracksForRoot: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("PruneMissingTracksForRoot pruned = %d, want 1", pruned)
	}

	remaining, err := st.Tracks().ListTracks(ctx)
	if err != nil {
		t.Fatalf("ListTracks after prune: %v", err)
	}
	if len(remaining) != 3 {
		t.Fatalf("remaining tracks = %d, want 3", len(remaining))
	}
	for _, tr := range remaining {
		if tr.Path == "/tmp/music_root/Stale/removed.flac" {
			t.Fatal("stale track was not pruned")
		}
	}
	if _, ok, err := st.Tracks().GetTrackByPath(ctx, "/tmp/music_root_other/Keep/other.flac"); err != nil || !ok {
		t.Fatalf("sibling root track unexpectedly pruned: ok=%v err=%v", ok, err)
	}

	// 4. Batch 1 regression checks against real PostgreSQL schema.
	rgMBID := "55555555-5555-4555-8555-555555555555"
	artistMBID := "66666666-6666-4666-8666-666666666666"
	if created, err := st.Artists().UpsertNewMonitoredReleaseGroup(ctx, domain.ReleaseGroup{
		MBID:       rgMBID,
		ArtistMBID: artistMBID,
		Title:      "PG New RG",
	}); err != nil || !created {
		t.Fatalf("UpsertNewMonitoredReleaseGroup: created=%v err=%v", created, err)
	}
	if err := st.Artists().EnsureRelease(ctx, relMBID, rgMBID, "Homogenic", "Björk"); err != nil {
		t.Fatalf("EnsureRelease: %v", err)
	}
	if title, _, ok, err := st.Artists().GetReleaseWithTrackCount(ctx, relMBID); err != nil || !ok || title == "" {
		t.Fatalf("GetReleaseWithTrackCount: title=%q ok=%v err=%v", title, ok, err)
	}
	if rows, err := st.Tracks().ListTracksByPaths(ctx, []string{"/tmp/music_root/Bjork/Homogenic/01 - Joga.flac"}); err != nil || len(rows) != 1 {
		t.Fatalf("ListTracksByPaths: len=%d err=%v", len(rows), err)
	}
	if err := st.Tracks().UpsertTrackMetaBatchEdit(ctx, "/tmp/music_root/Bjork/Homogenic/01 - Joga.flac", "", "", 1998); err != nil {
		t.Fatalf("UpsertTrackMetaBatchEdit empty strings: %v", err)
	}
	if _, err := st.Wanted().InsertWanted(ctx, WantedInsert{
		Kind: "recording", RecordingMBID: recMBID, ArtistName: "Björk", Title: "Jóga", Status: "pending",
	}); err != nil {
		t.Fatalf("InsertWanted: %v", err)
	}
	if has, err := st.Wanted().HasActiveWantedForRecording(ctx, recMBID, "Björk", "Jóga"); err != nil || !has {
		t.Fatalf("HasActiveWantedForRecording = (%v, %v)", has, err)
	}
	jid, err := st.Jobs().Enqueue(ctx, "test_job", []byte(`{"k":"v"}`), time.Now().UTC())
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if _, ok, err := st.Jobs().ClaimNext(ctx, time.Now().UTC(), time.Minute); err != nil || !ok {
		t.Fatalf("ClaimNext: ok=%v err=%v", ok, err)
	}
	if err := st.Jobs().Fail(ctx, jid, "boom", time.Now().UTC()); err != nil {
		t.Fatalf("Jobs().Fail: %v", err)
	}

	// 5. TrackRepo stats fast-path queries.
	fmtCounts, err := st.Tracks().ListFormatCounts(ctx)
	if err != nil || fmtCounts["flac"] != 3 {
		t.Fatalf("ListFormatCounts = (%+v, %v), want flac=3", fmtCounts, err)
	}
	qCounts, err := st.Tracks().ListQualityCounts(ctx)
	if err != nil || len(qCounts) == 0 {
		t.Fatalf("ListQualityCounts = (%+v, %v)", qCounts, err)
	}
	rootCounts, err := st.Tracks().ListRootCounts(ctx, []string{"/tmp/music_root", "/tmp/music_root_other"})
	if err != nil || rootCounts["/tmp/music_root"] != 2 || rootCounts["/tmp/music_root_other"] != 1 {
		t.Fatalf("ListRootCounts = (%+v, %v)", rootCounts, err)
	}
	genreCounts, err := st.Tracks().ListGenreCounts(ctx)
	if err != nil || genreCounts["Art Pop"] != 1 {
		t.Fatalf("ListGenreCounts = (%+v, %v)", genreCounts, err)
	}

	// 6. WantedRepo retry/cooldown escalation + ArtistRepo pg_trgm search.
	wid2, err := st.Wanted().InsertWanted(ctx, WantedInsert{
		Kind: "release", ReleaseMBID: relMBID, ArtistName: "Björk", Title: "Homogenic", Status: "pending",
	})
	if err != nil {
		t.Fatalf("InsertWanted release: %v", err)
	}
	if err := st.Wanted().ScheduleWantedRetry(ctx, wid2, "transient 503", time.Now().UTC().Add(time.Minute), 3); err != nil {
		t.Fatalf("ScheduleWantedRetry: %v", err)
	}
	step1, err := st.Wanted().RecordPeerFailureStep(ctx, "peer_pg_test", false, "timeout")
	if err != nil || step1 < 1 {
		t.Fatalf("RecordPeerFailureStep 1 = (%d, %v)", step1, err)
	}
	step2, err := st.Wanted().RecordPeerFailureStep(ctx, "peer_pg_test", true, "corrupt")
	if err != nil || step2 <= step1 {
		t.Fatalf("RecordPeerFailureStep 2 = (%d, %v)", step2, err)
	}
	if err := st.Wanted().SetPeerCooldown(ctx, "peer_pg_test", time.Now().UTC().Add(5*time.Minute)); err != nil {
		t.Fatalf("SetPeerCooldown: %v", err)
	}
	cdPeers, err := st.Wanted().ListCooldownPeers(ctx)
	if err != nil || len(cdPeers) == 0 {
		t.Fatalf("ListCooldownPeers = (%+v, %v)", cdPeers, err)
	}
	if err := st.Artists().UpsertArtist(ctx, artistMBID, "Björk", true); err != nil {
		t.Fatalf("UpsertArtist: %v", err)
	}
	matchedArtists, err := st.Artists().ListArtists(ctx, "björk")
	if err != nil || len(matchedArtists) == 0 {
		t.Fatalf("ListArtists(Bjork) = (%+v, %v)", matchedArtists, err)
	}

	// 7. EntityCacheRepo roundtrip & transient empty-key safety.
	if err := st.EntityCache().Put(ctx, "artist", artistMBID, `{"name":"Björk"}`); err != nil {
		t.Fatalf("EntityCache.Put: %v", err)
	}
	if ent, ok, err := st.EntityCache().Get(ctx, "artist", artistMBID, time.Hour); err != nil || !ok || !strings.Contains(ent.PayloadJSON, "Björk") {
		t.Fatalf("EntityCache.Get = (%+v, %v, %v)", ent, ok, err)
	}
	if err := st.EntityCache().Put(ctx, "", artistMBID, `{}`); err != nil {
		t.Fatalf("EntityCache.Put empty kind should be no-op, got: %v", err)
	}

	// 8. Chunked PersistScannedTracks: >250 rows across multiple transactions + NULL stub release_group_mbid.
	const chunkRelMBID = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	var chunkTracks []ScannedTrackInput
	for i := 0; i < 520; i++ {
		chunkTracks = append(chunkTracks, ScannedTrackInput{
			Path:         filepath.Join("/tmp/music_root_chunk", fmt.Sprintf("track-%03d.flac", i)),
			ReleaseMBID:  chunkRelMBID,
			ArtistCredit: "Chunk Artist",
			AlbumTitle:   "Chunk Stub Album",
			TrackTitle:   fmt.Sprintf("Track %03d", i),
			DiscNumber:   1,
			TrackNumber:  i + 1,
		})
	}
	if err := st.Tracks().PersistScannedTracks(ctx, chunkTracks); err != nil {
		t.Fatalf("PersistScannedTracks chunked: %v", err)
	}
	var chunkCount int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM library_tracks WHERE release_mbid = $1::uuid`, chunkRelMBID).Scan(&chunkCount); err != nil {
		t.Fatalf("count chunk tracks: %v", err)
	}
	if chunkCount != 520 {
		t.Fatalf("chunk track count = %d, want 520", chunkCount)
	}
	var stubRG string
	if err := st.DB().QueryRowContext(ctx, `SELECT COALESCE(release_group_mbid::text, '') FROM releases WHERE mbid = $1::uuid`, chunkRelMBID).Scan(&stubRG); err != nil {
		t.Fatalf("query stub release rg: %v", err)
	}
	if stubRG != "" {
		t.Fatalf("unhydrated stub release should have NULL release_group_mbid, got %q", stubRG)
	}

	// 9. ListAlbumDirReps, ListTracksCandidateCutoff, AnalyzeLibraryTables, and migration 015 indexes.
	reps, repCounts, err := st.Tracks().ListAlbumDirReps(ctx)
	if err != nil || len(reps) < 2 {
		t.Fatalf("ListAlbumDirReps = (%d, %v), want >= 2 dirs", len(reps), err)
	}
	foundChunkDir := false
	for i, rp := range reps {
		if strings.HasPrefix(rp.Path, "/tmp/music_root_chunk/") && repCounts[i] == 520 {
			foundChunkDir = true
		}
	}
	if !foundChunkDir {
		t.Fatalf("expected /tmp/music_root_chunk dir with count=520 in ListAlbumDirReps")
	}
	if candRows, err := st.Tracks().ListTracksCandidateCutoff(ctx, "chunk", false); err != nil || len(candRows) != 520 {
		t.Fatalf("ListTracksCandidateCutoff = (%d, %v), want 520", len(candRows), err)
	}
	if err := st.Tracks().AnalyzeLibraryTables(ctx); err != nil {
		t.Fatalf("AnalyzeLibraryTables: %v", err)
	}
	var idxCnt int
	if err := st.DB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pg_indexes
		WHERE indexname IN (
			'idx_library_tracks_lower_artist_credit',
			'idx_library_tracks_lower_album_title',
			'idx_library_tracks_artist_credit_trgm',
			'idx_library_tracks_album_title_trgm',
			'idx_library_track_meta_lower_album_artist',
			'idx_library_track_meta_album_artist_trgm'
		)`).Scan(&idxCnt); err != nil || idxCnt != 6 {
		t.Fatalf("migration 015 index count = (%d, %v), want 6", idxCnt, err)
	}

	// 10. Verify indexed query plans (no accidental Seq Scan regressions on seeded tables).
	explainPlan := func(query string, args ...any) string {
		t.Helper()
		tx, err := st.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin explain tx: %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
			t.Fatalf("SET LOCAL enable_seqscan: %v", err)
		}
		rows, err := tx.QueryContext(ctx, "EXPLAIN "+query, args...)
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", query, err)
		}
		defer rows.Close()
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatalf("scan explain: %v", err)
			}
			lines = append(lines, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("explain rows.Err: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	for _, tc := range []struct {
		name  string
		query string
		args  []any
	}{
		{"release_mbid_lookup", `SELECT id, path FROM library_tracks WHERE release_mbid = $1::uuid`, []any{chunkRelMBID}},
		{"trgm_artist_search", `SELECT id, path FROM library_tracks WHERE LOWER(artist_credit) LIKE '%chunk%'`, nil},
		{"pkey_ordered_page", `SELECT id, path FROM library_tracks ORDER BY id DESC LIMIT 50`, nil},
	} {
		plan := explainPlan(tc.query, tc.args...)
		if !strings.Contains(plan, "Index") {
			t.Fatalf("%s expected Index Scan / Bitmap Index Scan, got:\n%s", tc.name, plan)
		}
	}
}

func TestSequentialMigrationUpgradeNoDataLoss(t *testing.T) {
	st := openTestPostgres(t)
	ctx := t.Context()

	migs, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	if len(migs) < 2 {
		t.Fatalf("expected at least 2 migrations, got %d", len(migs))
	}

	conn, err := st.DB().Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`); err != nil {
		t.Fatalf("ensure schema_migrations: %v", err)
	}
	if err := applyOneConn(ctx, conn, migs[0]); err != nil {
		t.Fatalf("apply 001_init: %v", err)
	}

	// Seed sample rows under the 001_init schema before applying subsequent migrations.
	const (
		artistMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID     = "22222222-2222-4222-8222-222222222222"
		relMBID    = "33333333-3333-4333-8333-333333333333"
		recMBID    = "44444444-4444-4444-8444-444444444444"
		trackPath  = "/music/Upgrade Artist/Upgrade Album/01 - Track.flac"
	)
	seedStmts := []struct {
		q    string
		args []any
	}{
		{`INSERT INTO artists (mbid, name, monitored) VALUES ($1, $2, true)`, []any{artistMBID, "Upgrade Artist"}},
		{`INSERT INTO release_groups (mbid, artist_mbid, title, primary_type, monitored) VALUES ($1, $2, $3, 'Album', true)`, []any{rgMBID, artistMBID, "Upgrade Album"}},
		{`INSERT INTO releases (mbid, release_group_mbid, title, artist_credit, track_count) VALUES ($1, $2, $3, $4, 1)`, []any{relMBID, rgMBID, "Upgrade Album", "Upgrade Artist"}},
		{`INSERT INTO wanted_items (kind, release_mbid, artist_name, title, status) VALUES ('release', $1, $2, $3, 'pending')`, []any{relMBID, "Upgrade Artist", "Upgrade Album"}},
		{`INSERT INTO library_tracks (path, release_mbid, recording_mbid, artist_credit, album_title, track_title, disc_number, track_number, duration_ms) VALUES ($1, $2, $3, $4, $5, $6, 1, 1, 180000)`, []any{trackPath, relMBID, recMBID, "Upgrade Artist", "Upgrade Album", "Track"}},
		{`INSERT INTO library_track_meta (path, format, bitrate_kbps, bit_depth, sample_rate, size_bytes, album_artist, year) VALUES ($1, 'flac', 900, 16, 44100, 1234567, 'Upgrade Artist', 2024)`, []any{trackPath}},
		{`INSERT INTO daemon_state (key, value) VALUES ('upgrade_sentinel', '"ok"')`, nil},
	}
	for _, s := range seedStmts {
		if _, err := conn.ExecContext(ctx, s.q, s.args...); err != nil {
			t.Fatalf("seed 001_init (%s): %v", s.q, err)
		}
	}

	// Run Store.Migrate to apply migrations 2..N sequentially.
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("sequential Migrate: %v", err)
	}

	// Verify all seeded rows and foreign-key relationships survived intact.
	var artistName, albumTitle, trackTitle, stateVal, fmtVal string
	if err := st.DB().QueryRowContext(ctx, `SELECT name FROM artists WHERE mbid = $1`, artistMBID).Scan(&artistName); err != nil || artistName != "Upgrade Artist" {
		t.Fatalf("artist row after upgrade = (%q, %v)", artistName, err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT r.title FROM releases r JOIN release_groups rg ON rg.mbid = r.release_group_mbid WHERE r.mbid = $1`, relMBID).Scan(&albumTitle); err != nil || albumTitle != "Upgrade Album" {
		t.Fatalf("release row after upgrade = (%q, %v)", albumTitle, err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT t.track_title, m.format FROM library_tracks t JOIN library_track_meta m ON m.path = t.path WHERE t.path = $1`, trackPath).Scan(&trackTitle, &fmtVal); err != nil || trackTitle != "Track" || fmtVal != "flac" {
		t.Fatalf("track+meta row after upgrade = (%q, %q, %v)", trackTitle, fmtVal, err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT value FROM daemon_state WHERE key = 'upgrade_sentinel'`).Scan(&stateVal); err != nil || stateVal != `"ok"` {
		t.Fatalf("daemon_state row after upgrade = (%q, %v)", stateVal, err)
	}
	var wantedCnt int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wanted_items WHERE release_mbid = $1`, relMBID).Scan(&wantedCnt); err != nil || wantedCnt != 1 {
		t.Fatalf("wanted_items count after upgrade = (%d, %v), want 1", wantedCnt, err)
	}

	// Verify newer schema version check rejects downgrades.
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO schema_migrations (version, name) VALUES (99999, 'future_schema')`); err != nil {
		t.Fatalf("insert future schema_migrations: %v", err)
	}
	if err := st.Migrate(ctx); err == nil {
		t.Fatal("expected Migrate() to fail when DB has newer schema version 99999")
	}
}

func TestPostgres500kScaleAndIndexBudgets(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 500k scale test in -short mode")
	}
	st := openTestPostgres(t)
	ctx := t.Context()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// Seed 500,000 synthetic tracks + metadata via set-based generate_series.
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO library_tracks (
			path, artist_credit, album_title, track_title, disc_number, track_number, duration_ms, search_norm
		)
		SELECT
			'/music/artist-' || (g / 100) || '/album-' || (g / 10) || '/track-' || g || '.flac',
			'Artist ' || (g / 100),
			'Album ' || (g / 10),
			'Track ' || g,
			1,
			(g % 10) + 1,
			210000,
			'artist ' || (g / 100) || ' album ' || (g / 10) || ' track ' || g
		FROM generate_series(1, 500000) AS g
	`); err != nil {
		t.Fatalf("seed 500k library_tracks: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO library_track_meta (
			path, format, bitrate_kbps, bit_depth, sample_rate, size_bytes, genres, album_artist, year
		)
		SELECT
			'/music/artist-' || (g / 100) || '/album-' || (g / 10) || '/track-' || g || '.flac',
			'flac',
			950,
			16,
			44100,
			25000000,
			CASE WHEN g % 3 = 0 THEN 'Electronic; Ambient' ELSE 'Rock' END,
			'Artist ' || (g / 100),
			2020 + (g % 5)
		FROM generate_series(1, 500000) AS g
	`); err != nil {
		t.Fatalf("seed 500k library_track_meta: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO jobs (kind, status, payload, updated_at)
		SELECT
			CASE WHEN g % 2 = 0 THEN 'wanted_search' ELSE 'lyrics_backfill' END,
			CASE WHEN g % 10 = 0 THEN 'failed' WHEN g % 5 = 0 THEN 'pending' ELSE 'completed' END,
			jsonb_build_object('seq', g),
			NOW() - (g * interval '1 second')
		FROM generate_series(1, 50000) AS g
	`); err != nil {
		t.Fatalf("seed 50k jobs: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO wanted_items (kind, artist_name, title, status, updated_at)
		SELECT
			'release',
			'Artist ' || (g / 10),
			'Wanted ' || g,
			CASE WHEN g % 10 = 0 THEN 'failed' WHEN g % 5 = 0 THEN 'pending' ELSE 'imported' END,
			NOW() - (g * interval '1 second')
		FROM generate_series(1, 50000) AS g
	`); err != nil {
		t.Fatalf("seed 50k wanted_items: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO audit_log (action, target, detail, actor)
		SELECT
			CASE WHEN g % 3 = 0 THEN 'tag_edit' ELSE 'scan' END,
			'/music/track-' || g || '.flac',
			'detail',
			CASE WHEN g % 2 = 0 THEN 'admin' ELSE 'worker' END
		FROM generate_series(1, 50000) AS g
	`); err != nil {
		t.Fatalf("seed 50k audit_log: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO mb_entity_cache (kind, mbid, payload_json, cached_at, hit_count)
		SELECT
			'release',
			lpad(to_hex(g), 8, '0') || '-1111-4111-8111-111111111111',
			'{"id":"ok"}',
			NOW() - (g * interval '1 second'),
			(g % 5) + 1
		FROM generate_series(1, 50000) AS g
	`); err != nil {
		t.Fatalf("seed 50k mb_entity_cache: %v", err)
	}
	if err := st.Tracks().AnalyzeLibraryTables(ctx); err != nil {
		t.Fatalf("AnalyzeLibraryTables: %v", err)
	}
	for _, tbl := range []string{"jobs", "wanted_items", "audit_log", "mb_entity_cache"} {
		if _, err := st.DB().ExecContext(ctx, `ANALYZE `+tbl); err != nil {
			t.Fatalf("ANALYZE %s: %v", tbl, err)
		}
	}

	// Regression check: GetHome RecentAlbums must use idx_library_tracks_created_at_id
	// with a bounded LIMIT rather than a full-table GROUP BY scan.
	planRows, err := st.DB().QueryContext(ctx, `EXPLAIN (FORMAT TEXT) `+recentAlbumsQuerySQL, 4)
	if err != nil {
		t.Fatalf("EXPLAIN ListRecentAlbums: %v", err)
	}
	defer planRows.Close()
	var planLines []string
	for planRows.Next() {
		var line string
		if err := planRows.Scan(&line); err != nil {
			t.Fatalf("scan EXPLAIN: %v", err)
		}
		planLines = append(planLines, line)
	}
	if err := planRows.Err(); err != nil {
		t.Fatalf("EXPLAIN rows: %v", err)
	}
	planText := strings.Join(planLines, "\n")
	if !strings.Contains(planText, "idx_library_tracks_created_at_id") || strings.Contains(planText, "Seq Scan on library_tracks") {
		t.Fatalf("ListRecentAlbums plan must use idx_library_tracks_created_at_id without full-table Seq Scan:\n%s", planText)
	}

	checkTimed := func(name string, budget time.Duration, fn func() error) {
		t.Helper()
		start := time.Now()
		if err := fn(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if dur := time.Since(start); dur > budget {
			t.Fatalf("%s took %s > budget %s on 500k rows", name, dur, budget)
		}
	}

	indexedBudget := 75 * time.Millisecond
	aggBudget := 250 * time.Millisecond
	if os.Getenv("CI") != "" {
		indexedBudget = 150 * time.Millisecond
		aggBudget = 500 * time.Millisecond
	}

	// Home & Detail lookups
	checkTimed("ListRecentAlbums", indexedBudget, func() error {
		rows, err := st.Tracks().ListRecentAlbums(ctx, 4)
		if err != nil || len(rows) == 0 {
			return fmt.Errorf("rows=%d: %w", len(rows), err)
		}
		return nil
	})
	checkTimed("ListTracksByFolderPrefix", indexedBudget, func() error {
		rows, err := st.Tracks().ListTracksByFolderPrefix(ctx, "/music/artist-1/album-10/")
		if err != nil || len(rows) == 0 {
			return fmt.Errorf("rows=%d: %w", len(rows), err)
		}
		return nil
	})
	checkTimed("ListTracksByArtistNames", indexedBudget, func() error {
		rows, err := st.Tracks().ListTracksByArtistNames(ctx, []string{"Artist 4200"})
		if err != nil || len(rows) == 0 {
			return fmt.Errorf("rows=%d: %w", len(rows), err)
		}
		return nil
	})

	// ListTracksPage: unfiltered sorts + deep offset + filters
	checkTimed("ListTracksPage(title,offset=0)", indexedBudget, func() error {
		rows, total, err := st.Tracks().ListTracksPage(ctx, TrackPageQuery{Sort: "title", Dir: "asc", Limit: 50, Offset: 0})
		if err != nil || len(rows) != 50 || total != 500000 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	checkTimed("ListTracksPage(title,offset=50000)", indexedBudget, func() error {
		rows, total, err := st.Tracks().ListTracksPage(ctx, TrackPageQuery{Sort: "title", Dir: "asc", Limit: 50, Offset: 50000})
		if err != nil || len(rows) != 50 || total != 500000 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	checkTimed("ListTracksPage(last_added,offset=50000)", indexedBudget, func() error {
		rows, total, err := st.Tracks().ListTracksPage(ctx, TrackPageQuery{Sort: "last_added", Dir: "desc", Limit: 50, Offset: 50000})
		if err != nil || len(rows) != 50 || total != 500000 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	checkTimed("ListTracksPage(artist,offset=50000)", indexedBudget, func() error {
		rows, total, err := st.Tracks().ListTracksPage(ctx, TrackPageQuery{Sort: "artist", Dir: "asc", Limit: 50, Offset: 50000})
		if err != nil || len(rows) != 50 || total != 500000 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	checkTimed("ListTracksPage(q=trigram)", indexedBudget, func() error {
		rows, _, err := st.Tracks().ListTracksPage(ctx, TrackPageQuery{Query: "track 49999", Sort: "title", Dir: "asc", Limit: 50, Offset: 0})
		if err != nil || len(rows) == 0 {
			return fmt.Errorf("rows=%d: %w", len(rows), err)
		}
		return nil
	})
	checkTimed("ListTracksPage(genre=Ambient)", aggBudget, func() error {
		rows, total, err := st.Tracks().ListTracksPage(ctx, TrackPageQuery{Genre: "Ambient", Sort: "title", Dir: "asc", Limit: 50, Offset: 0})
		if err != nil || len(rows) != 50 || total == 0 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	checkTimed("ListTracksPage(mb_status=unmatched)", aggBudget, func() error {
		rows, total, err := st.Tracks().ListTracksPage(ctx, TrackPageQuery{MatchStatus: "unmatched", Sort: "title", Dir: "asc", Limit: 50, Offset: 0})
		if err != nil || len(rows) != 50 || total != 500000 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})

	// ListAlbumsPage, ListArtistsPage, ListGenresPage
	checkTimed("ListAlbumsPage(last_added)", aggBudget, func() error {
		rows, total, err := st.Tracks().ListAlbumsPage(ctx, AlbumPageQuery{Sort: "last_added", Dir: "desc", Limit: 48, Offset: 0})
		if err != nil || len(rows) != 48 || total == 0 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	var albumNextCur string
	checkTimed("ListAlbumsPage(q=trigram)", indexedBudget, func() error {
		rows, _, nextCur, err := st.Tracks().ListAlbumsPageWithCursor(ctx, AlbumPageQuery{Query: "album 499", Sort: "title", Dir: "asc", Limit: 5})
		if err != nil || len(rows) == 0 || nextCur == "" {
			return fmt.Errorf("rows=%d nextCur=%q: %w", len(rows), nextCur, err)
		}
		albumNextCur = nextCur
		return nil
	})
	checkTimed("ListAlbumsPage(q=trigram+cursor)", indexedBudget, func() error {
		page2, _, _, err := st.Tracks().ListAlbumsPageWithCursor(ctx, AlbumPageQuery{Query: "album 499", Sort: "title", Dir: "asc", Limit: 5, Cursor: albumNextCur})
		if err != nil || len(page2) == 0 {
			return fmt.Errorf("page2 rows=%d: %w", len(page2), err)
		}
		return nil
	})
	checkTimed("ListAlbumsPage(offset=50000)", aggBudget, func() error {
		_, total, err := st.Tracks().ListAlbumsPage(ctx, AlbumPageQuery{Sort: "title", Dir: "asc", Limit: 48, Offset: 50000})
		if err != nil || total == 0 {
			return fmt.Errorf("total=%d: %w", total, err)
		}
		return nil
	})
	checkTimed("ListArtistsPage(artist)", aggBudget, func() error {
		rows, total, err := st.Tracks().ListArtistsPage(ctx, ArtistPageQuery{Sort: "artist", Dir: "asc", Limit: 48, Offset: 0})
		if err != nil || len(rows) != 48 || total == 0 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	var artistNextCur string
	checkTimed("ListArtistsPage(q=trigram)", indexedBudget, func() error {
		rows, _, nextCur, err := st.Tracks().ListArtistsPageWithCursor(ctx, ArtistPageQuery{Query: "artist 49", Sort: "artist", Dir: "asc", Limit: 5})
		if err != nil || len(rows) == 0 || nextCur == "" {
			return fmt.Errorf("rows=%d nextCur=%q: %w", len(rows), nextCur, err)
		}
		artistNextCur = nextCur
		return nil
	})
	checkTimed("ListArtistsPage(q=trigram+cursor)", indexedBudget, func() error {
		page2, _, _, err := st.Tracks().ListArtistsPageWithCursor(ctx, ArtistPageQuery{Query: "artist 49", Sort: "artist", Dir: "asc", Limit: 5, Cursor: artistNextCur})
		if err != nil || len(page2) == 0 {
			return fmt.Errorf("page2 rows=%d: %w", len(page2), err)
		}
		return nil
	})
	var genreNextCur string
	// Filtered genre artist aggregation scans & groups across 500k rows without summary-table pre-aggregation;
	// allow 3*aggBudget (1.5s in CI) for shared-runner -race headroom.
	checkTimed("ListArtistsPage(genre=Ambient)", 3*aggBudget, func() error {
		rows, _, nextCur, err := st.Tracks().ListArtistsPageWithCursor(ctx, ArtistPageQuery{Genre: "Ambient", Sort: "artist", Dir: "asc", Limit: 10})
		if err != nil || len(rows) == 0 || nextCur == "" {
			return fmt.Errorf("rows=%d nextCur=%q: %w", len(rows), nextCur, err)
		}
		genreNextCur = nextCur
		return nil
	})
	checkTimed("ListArtistsPage(genre=Ambient+cursor)", 3*aggBudget, func() error {
		page2, _, _, err := st.Tracks().ListArtistsPageWithCursor(ctx, ArtistPageQuery{Genre: "Ambient", Sort: "artist", Dir: "asc", Limit: 10, Cursor: genreNextCur})
		if err != nil || len(page2) == 0 {
			return fmt.Errorf("page2 rows=%d: %w", len(page2), err)
		}
		return nil
	})
	var albGenreNextCur string
	// Filtered genre album aggregation scans & groups across 500k rows without summary-table pre-aggregation;
	// allow 3*aggBudget (1.5s in CI) for shared-runner -race headroom.
	checkTimed("ListAlbumsPage(genre=Ambient)", 3*aggBudget, func() error {
		rows, _, nextCur, err := st.Tracks().ListAlbumsPageWithCursor(ctx, AlbumPageQuery{Genre: "Ambient", Sort: "title", Dir: "asc", Limit: 10})
		if err != nil || len(rows) == 0 || nextCur == "" {
			return fmt.Errorf("rows=%d nextCur=%q: %w", len(rows), nextCur, err)
		}
		albGenreNextCur = nextCur
		return nil
	})
	checkTimed("ListAlbumsPage(genre=Ambient+cursor)", 3*aggBudget, func() error {
		page2, _, _, err := st.Tracks().ListAlbumsPageWithCursor(ctx, AlbumPageQuery{Genre: "Ambient", Sort: "title", Dir: "asc", Limit: 10, Cursor: albGenreNextCur})
		if err != nil || len(page2) == 0 {
			return fmt.Errorf("page2 rows=%d: %w", len(page2), err)
		}
		return nil
	})
	var gNextCur string
	checkTimed("ListGenresPage", aggBudget, func() error {
		rows, _, nextCur, err := st.Tracks().ListGenresPageWithCursor(ctx, GenrePageQuery{Limit: 2})
		if err != nil || len(rows) == 0 || nextCur == "" {
			return fmt.Errorf("rows=%d nextCur=%q: %w", len(rows), nextCur, err)
		}
		gNextCur = nextCur
		return nil
	})
	checkTimed("ListGenresPage(cursor)", aggBudget, func() error {
		page2, _, _, err := st.Tracks().ListGenresPageWithCursor(ctx, GenrePageQuery{Limit: 2, Cursor: gNextCur})
		if err != nil || len(page2) == 0 {
			return fmt.Errorf("page2 rows=%d: %w", len(page2), err)
		}
		return nil
	})

	// Stats & maintenance queries
	checkTimed("GetStatsSummary", aggBudget, func() error {
		sum, err := st.Tracks().GetStatsSummary(ctx)
		if err != nil || sum.TotalTracks != 500000 {
			return fmt.Errorf("total=%d: %w", sum.TotalTracks, err)
		}
		return nil
	})
	checkTimed("CountMissingMBID", indexedBudget, func() error {
		_, err := st.Tracks().CountMissingMBID(ctx)
		return err
	})
	checkTimed("ListTracksWithMissingTags", indexedBudget, func() error {
		_, err := st.Tracks().ListTracksWithMissingTags(ctx, 50)
		return err
	})
	checkTimed("MatchStarredTrackIDs", indexedBudget, func() error {
		ids, err := st.Tracks().MatchStarredTrackIDs(ctx, []string{"/music/artist-1/album-10/track-100.flac"}, nil, nil)
		if err != nil || len(ids) != 1 {
			return fmt.Errorf("ids=%v: %w", ids, err)
		}
		return nil
	})

	// Companion tables at scale
	checkTimed("Jobs.ListRecent", indexedBudget, func() error {
		rows, err := st.Jobs().ListRecent(ctx, 50)
		if err != nil || len(rows) != 50 {
			return fmt.Errorf("rows=%d: %w", len(rows), err)
		}
		return nil
	})
	checkTimed("Jobs.CountPending", indexedBudget, func() error {
		_, err := st.Jobs().CountPending(ctx)
		return err
	})
	checkTimed("Wanted.ListWanted(pending)", indexedBudget, func() error {
		rows, err := st.Wanted().ListWanted(ctx, "pending")
		if err != nil || len(rows) == 0 {
			return fmt.Errorf("rows=%d: %w", len(rows), err)
		}
		return nil
	})
	checkTimed("Wanted.ListActiveOrFailedWanted", indexedBudget, func() error {
		rows, err := st.Wanted().ListActiveOrFailedWanted(ctx, 6)
		if err != nil || len(rows) != 6 {
			return fmt.Errorf("rows=%d: %w", len(rows), err)
		}
		return nil
	})
	checkTimed("Audit.ListPage(filtered)", indexedBudget, func() error {
		rows, total, err := st.Audit().ListPage(ctx, "tag_edit", "admin", 50, 0)
		if err != nil || len(rows) != 50 || total == 0 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	checkTimed("Audit.ListPage(offset=5000)", indexedBudget, func() error {
		rows, total, err := st.Audit().ListPage(ctx, "", "", 50, 5000)
		if err != nil || len(rows) != 50 || total != 50000 {
			return fmt.Errorf("rows=%d total=%d: %w", len(rows), total, err)
		}
		return nil
	})
	checkTimed("Audit.ListPageWithCursor", indexedBudget, func() error {
		rows, total, nextCursor, err := st.Audit().ListPageWithCursor(ctx, "", "", 50, 45000)
		if err != nil || len(rows) != 50 || total != 50000 || nextCursor == 0 {
			return fmt.Errorf("rows=%d total=%d next=%d: %w", len(rows), total, nextCursor, err)
		}
		return nil
	})
	checkTimed("Wanted.CountWantedHealth", indexedBudget, func() error {
		_, _, _, err := st.Wanted().CountWantedHealth(ctx)
		return err
	})
	checkTimed("Jobs.CountJobHealth", indexedBudget, func() error {
		_, _, _, err := st.Jobs().CountJobHealth(ctx)
		return err
	})
	checkTimed("Wanted.ReconcileWantedWithLibrary", aggBudget, func() error {
		_, err := st.Wanted().ReconcileWantedWithLibrary(ctx)
		return err
	})
	checkTimed("EntityCache.Get", indexedBudget, func() error {
		_, ok, err := st.EntityCache().Get(ctx, "release", "0000002a-1111-4111-8111-111111111111", 24*time.Hour)
		if err != nil || !ok {
			return fmt.Errorf("ok=%v: %w", ok, err)
		}
		return nil
	})
	checkTimed("EntityCache.GetBatch", indexedBudget, func() error {
		got, err := st.EntityCache().GetBatch(ctx, "release", []string{"0000002a-1111-4111-8111-111111111111", "0000002b-1111-4111-8111-111111111111"}, 24*time.Hour)
		if err != nil || len(got) != 2 {
			return fmt.Errorf("len=%d: %w", len(got), err)
		}
		return nil
	})
	checkTimed("EntityCache.Prune", indexedBudget, func() error {
		_, err := st.EntityCache().Prune(ctx, map[string]time.Duration{"release": 7 * 24 * time.Hour}, 48*time.Hour)
		return err
	})
}

func TestPostgresLibrarySummarySyncOnMutations(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	assertEmpty := func(label string) {
		t.Helper()
		albs, aTot, err := st.Tracks().ListAlbumsPage(ctx, AlbumPageQuery{Limit: 20, Offset: 0})
		if err != nil || aTot != 0 || len(albs) != 0 {
			t.Fatalf("%s ListAlbumsPage = (%d, %d, %v), want empty", label, len(albs), aTot, err)
		}
		arts, arTot, err := st.Tracks().ListArtistsPage(ctx, ArtistPageQuery{Limit: 20, Offset: 0})
		if err != nil || arTot != 0 || len(arts) != 0 {
			t.Fatalf("%s ListArtistsPage = (%d, %d, %v), want empty", label, len(arts), arTot, err)
		}
		gens, gTot, err := st.Tracks().ListGenresPage(ctx, GenrePageQuery{Limit: 20, Offset: 0})
		if err != nil || gTot != 0 || len(gens) != 0 {
			t.Fatalf("%s ListGenresPage = (%d, %d, %v), want empty", label, len(gens), gTot, err)
		}
		counts, err := st.Tracks().ListGenreCounts(ctx)
		if err != nil || len(counts) != 0 {
			t.Fatalf("%s ListGenreCounts = (%v, %v), want empty", label, counts, err)
		}
	}
	assertEmpty("initial empty")

	const trackPath = "/music/Boardwalk/First/01.flac"
	const relMBID = "11111111-1111-4111-8111-111111111111"
	const recMBID = "22222222-2222-4222-8222-222222222222"
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO releases (mbid, title, artist_credit, track_count) VALUES ($1::uuid, 'First Album', 'Boardwalk', 1)`, relMBID); err != nil {
		t.Fatalf("seed release: %v", err)
	}
	if err := st.Tracks().UpsertReassignedTrack(ctx, trackPath, relMBID, recMBID, "Opening", 1, 1); err != nil {
		t.Fatalf("UpsertReassignedTrack: %v", err)
	}
	if err := st.Tracks().UpdateTrackAlbumTitleByPath(ctx, trackPath, "First Album"); err != nil {
		t.Fatalf("UpdateTrackAlbumTitleByPath: %v", err)
	}
	if err := st.Tracks().UpsertTrackMeta(ctx, TrackMetaRow{
		Path:        trackPath,
		Format:      "flac",
		AlbumArtist: "Boardwalk",
		Genres:      "Electronic, Ambient",
		Year:        2020,
	}); err != nil {
		t.Fatalf("UpsertTrackMeta: %v", err)
	}

	albs, aTot, err := st.Tracks().ListAlbumsPage(ctx, AlbumPageQuery{Limit: 20, Offset: 0})
	if err != nil || aTot != 1 || len(albs) != 1 || albs[0].Title != "First Album" || albs[0].ReleaseMBID != relMBID {
		t.Fatalf("after add ListAlbumsPage = (%+v, %d, %v)", albs, aTot, err)
	}
	arts, arTot, err := st.Tracks().ListArtistsPage(ctx, ArtistPageQuery{Limit: 20, Offset: 0})
	if err != nil || arTot != 1 || len(arts) != 1 || arts[0].Name != "Boardwalk" {
		t.Fatalf("after add ListArtistsPage = (%+v, %d, %v)", arts, arTot, err)
	}
	gens, gTot, err := st.Tracks().ListGenresPage(ctx, GenrePageQuery{Limit: 20, Offset: 0})
	if err != nil || gTot != 2 || len(gens) != 2 {
		t.Fatalf("after add ListGenresPage = (%+v, %d, %v)", gens, gTot, err)
	}
	counts, err := st.Tracks().ListGenreCounts(ctx)
	if err != nil || counts["Electronic"] != 1 || counts["Ambient"] != 1 {
		t.Fatalf("after add ListGenreCounts = (%v, %v)", counts, err)
	}

	// Edit tags & batch meta
	tracks, err := st.Tracks().ListTracksByPaths(ctx, []string{trackPath})
	if err != nil || len(tracks) != 1 {
		t.Fatalf("ListTracksByPaths = (%d, %v)", len(tracks), err)
	}
	trackID := tracks[0].ID
	if err := st.Tracks().UpdateTrackBatchEdit(ctx, trackID, "Updated Title", "New Artist", "Updated Album", relMBID); err != nil {
		t.Fatalf("UpdateTrackBatchEdit: %v", err)
	}
	if err := st.Tracks().UpsertTrackMetaBatchEdit(ctx, trackPath, "New Artist", "Synthpop", 2022); err != nil {
		t.Fatalf("UpsertTrackMetaBatchEdit: %v", err)
	}
	albs, _, err = st.Tracks().ListAlbumsPage(ctx, AlbumPageQuery{Limit: 20, Offset: 0})
	if err != nil || len(albs) != 1 || albs[0].Title != "Updated Album" || albs[0].AlbumArtist != "New Artist" || albs[0].Year != 2022 {
		t.Fatalf("after edit ListAlbumsPage = (%+v, %v)", albs, err)
	}
	arts, _, err = st.Tracks().ListArtistsPage(ctx, ArtistPageQuery{Limit: 20, Offset: 0})
	if err != nil || len(arts) != 1 || arts[0].Name != "New Artist" {
		t.Fatalf("after edit ListArtistsPage = (%+v, %v)", arts, err)
	}
	counts, err = st.Tracks().ListGenreCounts(ctx)
	if err != nil || counts["Synthpop"] != 1 || counts["Electronic"] != 0 {
		t.Fatalf("after edit ListGenreCounts = (%v, %v)", counts, err)
	}

	// Clear release MBID
	if err := st.Tracks().ClearTrackReleaseMBID(ctx, trackID); err != nil {
		t.Fatalf("ClearTrackReleaseMBID: %v", err)
	}
	albs, _, err = st.Tracks().ListAlbumsPage(ctx, AlbumPageQuery{Limit: 20, Offset: 0})
	if err != nil || len(albs) != 1 || albs[0].ReleaseMBID != "" {
		t.Fatalf("after ClearTrackReleaseMBID ListAlbumsPage = (%+v, %v)", albs, err)
	}

	// Delete track
	if err := st.Tracks().DeleteTrackByID(ctx, trackID); err != nil {
		t.Fatalf("DeleteTrackByID: %v", err)
	}
	assertEmpty("after delete")
}

func TestPostgresWorkerRetryAndCrashRecovery(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	t0 := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	// 1. FailWithBackoff: exponential requeue until max_attempts, then terminal 'failed'.
	jobID, err := st.Jobs().Enqueue(ctx, "acquire_wanted", []byte(`{"wanted_id":1}`), t0)
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	job, ok, err := st.Jobs().ClaimNext(ctx, t0, 30*time.Second)
	if err != nil || !ok || job.ID != jobID || job.Attempts != 1 {
		t.Fatalf("ClaimNext #1 = (%+v, %v, %v)", job, ok, err)
	}

	if err := st.Jobs().FailWithBackoff(ctx, jobID, "transient timeout", func(attempts int) time.Time {
		return t0.Add(time.Duration(attempts) * time.Minute)
	}); err != nil {
		t.Fatalf("FailWithBackoff #1: %v", err)
	}
	// Should not be claimable before backoff run_at (t0 + 1m).
	if _, early, err := st.Jobs().ClaimNext(ctx, t0.Add(30*time.Second), 30*time.Second); err != nil || early {
		t.Fatalf("expected job not claimable before backoff, got (%v, %v)", early, err)
	}

	// Exhaust remaining attempts until terminal 'failed'.
	cur := t0.Add(61 * time.Second)
	for attempt := 2; attempt <= job.MaxAttempts; attempt++ {
		claimed, ok, err := st.Jobs().ClaimNext(ctx, cur, 30*time.Second)
		if err != nil || !ok || claimed.Attempts != attempt {
			t.Fatalf("ClaimNext #%d = (%+v, %v, %v)", attempt, claimed, ok, err)
		}
		if err := st.Jobs().FailWithBackoff(ctx, jobID, fmt.Sprintf("err-%d", attempt), func(a int) time.Time {
			return cur.Add(time.Duration(a) * time.Minute)
		}); err != nil {
			t.Fatalf("FailWithBackoff #%d: %v", attempt, err)
		}
		cur = cur.Add(time.Duration(attempt)*time.Minute + time.Second)
	}
	var status, lastErr string
	var lease sql.NullTime
	if err := st.DB().QueryRowContext(ctx, `SELECT status, last_error, lease_expires_at FROM jobs WHERE id = $1`, jobID).Scan(&status, &lastErr, &lease); err != nil {
		t.Fatalf("query failed job: %v", err)
	}
	if status != "failed" || lease.Valid || lastErr == "" {
		t.Fatalf("expected terminal failed job with null lease, got status=%q lease=%v lastErr=%q", status, lease, lastErr)
	}

	// 2. Lease-heartbeat extension + SweepExpiredLeasesWithDelay crash recovery.
	crashJobID, err := st.Jobs().Enqueue(ctx, "library_scan", []byte(`{"path":"/music"}`), t0)
	if err != nil {
		t.Fatalf("Enqueue crash job: %v", err)
	}
	cJob, ok, err := st.Jobs().ClaimNext(ctx, t0, 30*time.Second)
	if err != nil || !ok || cJob.ID != crashJobID || cJob.Attempts != 1 {
		t.Fatalf("ClaimNext crash job = (%+v, %v, %v)", cJob, ok, err)
	}
	// Heartbeat at t0+20s extends lease to t0+50s.
	if err := st.Jobs().ExtendLease(ctx, crashJobID, t0.Add(20*time.Second), 30*time.Second); err != nil {
		t.Fatalf("ExtendLease: %v", err)
	}
	// Sweep at t0+40s must NOT expire the active heartbeated lease.
	swept, err := st.Jobs().SweepExpiredLeasesWithDelay(ctx, t0.Add(40*time.Second), 15*time.Second)
	if err != nil || swept != 0 {
		t.Fatalf("expected 0 swept while lease active, got (%d, %v)", swept, err)
	}
	// Worker crashes (no more heartbeats); sweep at t0+51s requeues with 15s delay.
	swept, err = st.Jobs().SweepExpiredLeasesWithDelay(ctx, t0.Add(51*time.Second), 15*time.Second)
	if err != nil || swept != 1 {
		t.Fatalf("expected 1 swept after lease expiry, got (%d, %v)", swept, err)
	}
	// Not claimable before retryDelay (t0+51s+15s = t0+66s).
	if _, early, err := st.Jobs().ClaimNext(ctx, t0.Add(60*time.Second), 30*time.Second); err != nil || early {
		t.Fatalf("expected swept job delayed until run_at, got (%v, %v)", early, err)
	}

	// 3. Partial-failure retry without duplicate track imports.
	reclaimed, ok, err := st.Jobs().ClaimNext(ctx, t0.Add(67*time.Second), 30*time.Second)
	if err != nil || !ok || reclaimed.ID != crashJobID || reclaimed.Attempts != 2 {
		t.Fatalf("ClaimNext reclaimed = (%+v, %v, %v)", reclaimed, ok, err)
	}
	track1 := ScannedTrackInput{
		Path:         "/tmp/music/Artist/Album/01 - One.flac",
		ArtistCredit: "Artist",
		AlbumArtist:  "Artist",
		AlbumTitle:   "Album",
		TrackTitle:   "One",
		DiscNumber:   1,
		TrackNumber:  1,
		DurationMS:   180000,
		Format:       "flac",
		BitrateKbps:  900,
	}
	track2 := ScannedTrackInput{
		Path:         "/tmp/music/Artist/Album/02 - Two.flac",
		ArtistCredit: "Artist",
		AlbumArtist:  "Artist",
		AlbumTitle:   "Album",
		TrackTitle:   "Two",
		DiscNumber:   1,
		TrackNumber:  2,
		DurationMS:   200000,
		Format:       "flac",
		BitrateKbps:  900,
	}
	// First attempt imported track1 before crashing on track2.
	if err := st.Tracks().PersistScannedTracks(ctx, []ScannedTrackInput{track1}); err != nil {
		t.Fatalf("partial PersistScannedTracks: %v", err)
	}
	if err := st.Tracks().PersistScannedTrackMeta(ctx, []ScannedTrackInput{track1}); err != nil {
		t.Fatalf("partial PersistScannedTrackMeta: %v", err)
	}
	// Retry attempt re-imports both track1 and track2.
	if err := st.Tracks().PersistScannedTracks(ctx, []ScannedTrackInput{track1, track2}); err != nil {
		t.Fatalf("retry PersistScannedTracks: %v", err)
	}
	if err := st.Tracks().PersistScannedTrackMeta(ctx, []ScannedTrackInput{track1, track2}); err != nil {
		t.Fatalf("retry PersistScannedTrackMeta: %v", err)
	}
	if err := st.Jobs().Complete(ctx, crashJobID); err != nil {
		t.Fatalf("Complete reclaimed job: %v", err)
	}

	var trackCount int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM library_tracks`).Scan(&trackCount); err != nil {
		t.Fatalf("count tracks: %v", err)
	}
	if trackCount != 2 {
		t.Fatalf("expected exactly 2 tracks after partial-failure retry (no duplicates), got %d", trackCount)
	}

	// 4. SweepExpiredLeasesWithDelay transitions to 'failed' when attempts >= max_attempts.
	var maxAtt int
	if err := st.DB().QueryRowContext(ctx, `SELECT max_attempts FROM jobs WHERE id = $1`, crashJobID).Scan(&maxAtt); err != nil {
		t.Fatalf("read max_attempts: %v", err)
	}
	exhaustID, err := st.Jobs().Enqueue(ctx, "lyrics_backfill", []byte(`{}`), t0)
	if err != nil {
		t.Fatalf("Enqueue exhaust job: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE jobs SET attempts = $2, status = 'running', lease_expires_at = $3 WHERE id = $1`, exhaustID, maxAtt, t0.Add(-time.Second)); err != nil {
		t.Fatalf("force max attempts running: %v", err)
	}
	sweptMax, err := st.Jobs().SweepExpiredLeasesWithDelay(ctx, t0, 15*time.Second)
	if err != nil || sweptMax != 1 {
		t.Fatalf("expected 1 swept at max_attempts, got (%d, %v)", sweptMax, err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT status, last_error FROM jobs WHERE id = $1`, exhaustID).Scan(&status, &lastErr); err != nil {
		t.Fatalf("query exhausted job: %v", err)
	}
	if status != "failed" || lastErr != "lease expired after max attempts" {
		t.Fatalf("expected failed/'lease expired after max attempts', got %q/%q", status, lastErr)
	}
}

func TestPostgresUpdateTrackReleaseAndGroupMBIDByPath(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	const (
		artistMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID     = "22222222-2222-4222-8222-222222222222"
		relMBID1   = "33333333-3333-4333-8333-333333333333"
		relMBID2   = "44444444-4444-4444-8444-444444444444"
		trackPath  = "/tmp/music/Match Artist/Unmatched Album/01 - Track.flac"
	)

	if err := st.Artists().UpsertArtist(ctx, artistMBID, "Match Artist", false); err != nil {
		t.Fatalf("UpsertArtist: %v", err)
	}
	if err := st.Artists().UpsertReleaseGroup(ctx, domain.ReleaseGroup{MBID: rgMBID, Title: "Matched Album", PrimaryType: "Album"}, artistMBID, false); err != nil {
		t.Fatalf("UpsertReleaseGroup: %v", err)
	}
	if err := st.Artists().UpsertRelease(ctx, domain.Release{MBID: relMBID1, Title: "Matched Album", ArtistCredit: "Match Artist"}, rgMBID); err != nil {
		t.Fatalf("UpsertRelease 1: %v", err)
	}
	if err := st.Artists().UpsertRelease(ctx, domain.Release{MBID: relMBID2, Title: "Matched Album (Alt)", ArtistCredit: "Match Artist"}, rgMBID); err != nil {
		t.Fatalf("UpsertRelease 2: %v", err)
	}

	if err := st.Tracks().PersistScannedTracks(ctx, []ScannedTrackInput{{
		Path:         trackPath,
		ArtistCredit: "Match Artist",
		AlbumArtist:  "Match Artist",
		AlbumTitle:   "Unmatched Album",
		TrackTitle:   "Track",
		DiscNumber:   1,
		TrackNumber:  1,
		DurationMS:   180000,
		Format:       "flac",
	}}); err != nil {
		t.Fatalf("PersistScannedTracks: %v", err)
	}

	if err := st.Tracks().UpdateTrackReleaseAndGroupMBIDByPath(ctx, trackPath, relMBID1, rgMBID); err != nil {
		t.Fatalf("UpdateTrackReleaseAndGroupMBIDByPath: %v", err)
	}
	var gotRel, gotRG string
	if err := st.DB().QueryRowContext(ctx, `SELECT COALESCE(release_mbid::text, '') FROM library_tracks WHERE path = $1`, trackPath).Scan(&gotRel); err != nil {
		t.Fatalf("query release_mbid: %v", err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT COALESCE(release_group_mbid, '') FROM library_track_meta WHERE path = $1`, trackPath).Scan(&gotRG); err != nil {
		t.Fatalf("query release_group_mbid: %v", err)
	}
	if gotRel != relMBID1 || gotRG != rgMBID {
		t.Fatalf("expected (%s, %s), got (%s, %s)", relMBID1, rgMBID, gotRel, gotRG)
	}

	if err := st.Tracks().UpdateTrackReleaseMBIDByPath(ctx, trackPath, relMBID2); err != nil {
		t.Fatalf("UpdateTrackReleaseMBIDByPath: %v", err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT COALESCE(release_mbid::text, '') FROM library_tracks WHERE path = $1`, trackPath).Scan(&gotRel); err != nil {
		t.Fatalf("query updated release_mbid: %v", err)
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT COALESCE(release_group_mbid, '') FROM library_track_meta WHERE path = $1`, trackPath).Scan(&gotRG); err != nil {
		t.Fatalf("query preserved release_group_mbid: %v", err)
	}
	if gotRel != relMBID2 || gotRG != rgMBID {
		t.Fatalf("expected (%s, %s), got (%s, %s)", relMBID2, rgMBID, gotRel, gotRG)
	}
}

func TestPostgresWantedTerminalStatusesAndAtomicEnqueue(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// 1. Skipped wanted items are terminal (not counted active) and pruned by PruneCompletedHistory.
	idSkipped, err := st.Wanted().InsertWanted(ctx, WantedInsert{
		Kind:       "release",
		ArtistName: "Artist",
		Title:      "Skipped Single",
		Status:     "skipped",
	})
	if err != nil {
		t.Fatalf("InsertWanted skipped: %v", err)
	}
	if _, err := st.Wanted().InsertWanted(ctx, WantedInsert{
		Kind:       "release",
		ArtistName: "Artist",
		Title:      "Pending Album",
		Status:     "pending",
	}); err != nil {
		t.Fatalf("InsertWanted pending: %v", err)
	}
	activeCnt, err := st.Wanted().CountActiveWanted(ctx)
	if err != nil || activeCnt != 1 {
		t.Fatalf("CountActiveWanted = (%d, %v), want (1, nil)", activeCnt, err)
	}
	qCnt, hCnt, err := st.Wanted().CountWantedActivity(ctx, "")
	if err != nil || qCnt != 1 || hCnt != 1 {
		t.Fatalf("CountWantedActivity = (%d, %d, %v), want (1, 1, nil)", qCnt, hCnt, err)
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE wanted_items SET updated_at = NOW() - INTERVAL '40 days' WHERE id = $1`, idSkipped); err != nil {
		t.Fatalf("age skipped item: %v", err)
	}
	pruned, err := st.Wanted().PruneCompletedHistory(ctx, 7*24*time.Hour, 0)
	if err != nil || pruned != 1 {
		t.Fatalf("PruneCompletedHistory = (%d, %v), want (1, nil)", pruned, err)
	}

	// 2. Concurrent EnqueueIdempotent returns the exact same job ID with 1 row inserted.
	const workers = 6
	ids := make(chan int64, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, e := st.Jobs().EnqueueIdempotent(ctx, "release_acquire", []byte(`{"release_group_mbid":"55555555-5555-4555-8555-555555555555"}`), "release_group_mbid", "55555555-5555-4555-8555-555555555555", time.Now().UTC())
			ids <- id
			errs <- e
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("concurrent EnqueueIdempotent err: %v", e)
		}
	}
	var firstID int64
	for id := range ids {
		if firstID == 0 {
			firstID = id
		} else if id != firstID {
			t.Fatalf("concurrent EnqueueIdempotent returned different IDs: %d vs %d", firstID, id)
		}
	}
}

func TestPostgresPruneCompletedHistoryAllStatuses(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	idsByStatus := make(map[domain.WantedStatus]int64, len(domain.AllWantedStatuses))
	for _, status := range domain.AllWantedStatuses {
		id, err := st.Wanted().InsertWanted(ctx, WantedInsert{
			Kind:       string(domain.WantedKindRelease),
			ArtistName: "Prune Artist",
			Title:      "Album " + string(status),
			Status:     string(status),
		})
		if err != nil {
			t.Fatalf("InsertWanted(%s): %v", status, err)
		}
		idsByStatus[status] = id
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE wanted_items SET updated_at = NOW() - INTERVAL '40 days'`); err != nil {
		t.Fatalf("age wanted_items: %v", err)
	}

	pruned, err := st.Wanted().PruneCompletedHistory(ctx, 7*24*time.Hour, 0)
	if err != nil {
		t.Fatalf("PruneCompletedHistory: %v", err)
	}
	if pruned != int64(len(domain.WantedPrunableStatuses)) {
		t.Fatalf("PruneCompletedHistory pruned = %d, want %d", pruned, len(domain.WantedPrunableStatuses))
	}

	prunableSet := make(map[domain.WantedStatus]bool, len(domain.WantedPrunableStatuses))
	for _, s := range domain.WantedPrunableStatuses {
		prunableSet[s] = true
	}
	for _, status := range domain.AllWantedStatuses {
		var count int
		if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wanted_items WHERE id = $1`, idsByStatus[status]).Scan(&count); err != nil {
			t.Fatalf("query status %s: %v", status, err)
		}
		if prunableSet[status] && count != 0 {
			t.Errorf("status %s should have been pruned, but still exists", status)
		}
		if !prunableSet[status] && count != 1 {
			t.Errorf("status %s should have been kept, got count=%d", status, count)
		}
	}
}

func TestPostgresEnqueueIdempotentTwoConnectionsRace(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	dsn := strings.TrimSpace(os.Getenv("PG_TEST_DSN"))
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	}
	db1, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open db1: %v", err)
	}
	defer func() { _ = db1.Close() }()
	db2, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open db2: %v", err)
	}
	defer func() { _ = db2.Close() }()

	stores := []*Store{New(db1), New(db2)}
	start := make(chan struct{})
	var wg sync.WaitGroup
	ids := make([]int64, 2)
	errs := make([]error, 2)
	const entityMBID = "66666666-6666-4666-8666-666666666666"
	payload := []byte(`{"release_group_mbid":"` + entityMBID + `"}`)

	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			ids[idx], errs[idx] = stores[idx].Jobs().EnqueueIdempotent(ctx, "release_acquire", payload, "release_group_mbid", entityMBID, time.Now().UTC())
		}(i)
	}
	close(start)
	wg.Wait()

	for i, e := range errs {
		if e != nil {
			t.Fatalf("goroutine %d EnqueueIdempotent failed: %v", i, e)
		}
	}
	if ids[0] == 0 || ids[0] != ids[1] {
		t.Fatalf("expected identical non-zero job IDs from 2 connections, got %v", ids)
	}

	var activeCount int
	if err := st.DB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM jobs
		WHERE kind = 'release_acquire'
		  AND status IN ('pending', 'running')
		  AND payload->>'release_group_mbid' = $1`, entityMBID).Scan(&activeCount); err != nil {
		t.Fatalf("count active jobs: %v", err)
	}
	if activeCount != 1 {
		t.Fatalf("active jobs count = %d, want 1", activeCount)
	}
}

func TestPostgresEnumContractMatchesDomain(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	readCheckValues := func(table, constraintName string) map[string]bool {
		var def string
		err := st.DB().QueryRowContext(ctx, `
			SELECT pg_get_constraintdef(c.oid)
			FROM pg_constraint c
			JOIN pg_class t ON t.oid = c.conrelid
			WHERE t.relname = $1 AND c.conname = $2`, table, constraintName).Scan(&def)
		if err != nil {
			t.Fatalf("query pg_constraint %s.%s: %v", table, constraintName, err)
		}
		re := regexp.MustCompile(`'([^']+)'`)
		matches := re.FindAllStringSubmatch(def, -1)
		if len(matches) == 0 {
			t.Fatalf("no enum literals found in constraint %s.%s: %q", table, constraintName, def)
		}
		out := make(map[string]bool, len(matches))
		for _, m := range matches {
			out[m[1]] = true
		}
		return out
	}

	cases := []struct {
		name           string
		table          string
		constraintName string
		goValues       []string
		verifyInsert   func(t *testing.T, val string)
	}{
		{
			name:           "wanted_items.status",
			table:          "wanted_items",
			constraintName: "wanted_items_status_check",
			goValues:       domain.WantedStatusStrings(domain.AllWantedStatuses),
			verifyInsert: func(t *testing.T, val string) {
				if _, err := st.Wanted().InsertWanted(ctx, WantedInsert{
					Kind:       string(domain.WantedKindRelease),
					ArtistName: "Contract Artist",
					Title:      "Contract " + val,
					Status:     val,
				}); err != nil {
					t.Errorf("DB rejected Go WantedStatus %q: %v", val, err)
				}
			},
		},
		{
			name:           "jobs.status",
			table:          "jobs",
			constraintName: "jobs_status_check",
			goValues: func() []string {
				out := make([]string, len(domain.AllJobStatuses))
				for i, s := range domain.AllJobStatuses {
					out[i] = string(s)
				}
				return out
			}(),
			verifyInsert: func(t *testing.T, val string) {
				if _, err := st.DB().ExecContext(ctx, `INSERT INTO jobs (kind, payload, status) VALUES ('contract_test', '{}'::jsonb, $1)`, val); err != nil {
					t.Errorf("DB rejected Go JobStatus %q: %v", val, err)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbAllowed := readCheckValues(tc.table, tc.constraintName)
			goSet := make(map[string]bool, len(tc.goValues))
			for _, gv := range tc.goValues {
				goSet[gv] = true
				if !dbAllowed[gv] {
					t.Errorf("Go constant %q missing from DB constraint %s.%s", gv, tc.table, tc.constraintName)
				}
				tc.verifyInsert(t, gv)
			}
			for dv := range dbAllowed {
				if !goSet[dv] {
					t.Errorf("DB constraint %s.%s allows %q which is missing from Go domain slice", tc.table, tc.constraintName, dv)
				}
			}
		})
	}
}
