package store

import (
	"context"
	"testing"
)

func TestGetLibraryStatsSummaryUsesRollupAndTruncateRebuild(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// Insert 1 writable and 1 read-only track.
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO library_tracks (path, artist_credit, album_title, track_title, read_only)
		VALUES
			('/music/w1.flac', 'A', 'Alb1', 'T1', FALSE),
			('/ro/r1.flac', 'B', 'Alb2', 'T2', TRUE)`); err != nil {
		t.Fatalf("insert test tracks: %v", err)
	}

	if err := st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
		t.Fatalf("RefreshLibrarySummaries (first): %v", err)
	}
	// Run a second rebuild to confirm TRUNCATE path is idempotent and clean.
	if err := st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
		t.Fatalf("RefreshLibrarySummaries (second): %v", err)
	}

	got, err := st.Tracks().GetLibraryStatsSummary(ctx)
	if err != nil {
		t.Fatalf("GetLibraryStatsSummary: %v", err)
	}
	if got.TrackCount != 2 || got.ReadOnlyCnt != 1 || got.WritableCnt != 1 {
		t.Fatalf("unexpected stats summary: %+v (want total=2 ro=1 writable=1)", got)
	}

	// Verify rollup row itself has read_only_tracks populated.
	var total, ro int
	if err := st.DB().QueryRowContext(ctx, `SELECT total_tracks, read_only_tracks FROM library_stats_rollup WHERE id = 1`).Scan(&total, &ro); err != nil {
		t.Fatalf("query library_stats_rollup: %v", err)
	}
	if total != 2 || ro != 1 {
		t.Fatalf("unexpected rollup row: total=%d read_only=%d", total, ro)
	}

	// Verify fallback when rollup row is missing still returns live counts.
	if _, err := st.DB().ExecContext(ctx, `DELETE FROM library_stats_rollup`); err != nil {
		t.Fatalf("delete rollup row: %v", err)
	}
	fallback, err := st.Tracks().GetLibraryStatsSummary(ctx)
	if err != nil {
		t.Fatalf("GetLibraryStatsSummary fallback: %v", err)
	}
	if fallback.TrackCount != 2 || fallback.ReadOnlyCnt != 1 || fallback.WritableCnt != 1 {
		t.Fatalf("unexpected fallback stats summary: %+v", fallback)
	}
}
