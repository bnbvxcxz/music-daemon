// Package store contains SQL regression tests for Postgres parameter casts and stats queries.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestUpsertNewMonitoredReleaseGroupUsesExplicitCasts(t *testing.T) {
	var mu sync.Mutex
	var execQueries []string

	drv := &fnDriver{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			execQueries = append(execQueries, q)
			mu.Unlock()
			return driver.RowsAffected(1), nil
		},
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "SELECT EXISTS") {
				return &fnRows{cols: []string{"exists"}, rows: [][]driver.Value{{false}}}, nil
			}
			return &fnRows{}, nil
		},
	}

	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	st := New(sqlDB)

	created, err := st.Artists().UpsertNewMonitoredReleaseGroup(context.Background(), domain.ReleaseGroup{
		MBID:             "11111111-1111-4111-8111-111111111111",
		ArtistMBID:       "22222222-2222-4222-8222-222222222222",
		Title:            "Test Album",
		PrimaryType:      "Album",
		FirstReleaseDate: "2025-01-01",
	})
	if err != nil {
		t.Fatalf("UpsertNewMonitoredReleaseGroup error: %v", err)
	}
	if !created {
		t.Fatal("expected created=true")
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(execQueries, "\n")
	if !strings.Contains(joined, "VALUES ($1::uuid, $1::text, FALSE)") {
		t.Fatalf("expected explicit ::uuid / ::text casts in seed artist query, got:\n%s", joined)
	}
}

func TestListQualityAndRootCountsSQL(t *testing.T) {
	var queries []string
	drv := &fnDriver{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			queries = append(queries, q)
			if strings.Contains(q, "GROUP BY 1, 2, 3, 4") {
				return &fnRows{
					cols: []string{"format", "bitrate", "depth", "sr", "count"},
					rows: [][]driver.Value{{"flac", int64(0), int64(16), int64(44100), int64(12)}},
				}, nil
			}
			if strings.Contains(q, "root_label") {
				return &fnRows{
					cols: []string{"root_label", "count"},
					rows: [][]driver.Value{{"/music", int64(10)}, {"/music-ro", int64(2)}},
				}, nil
			}
			return &fnRows{}, nil
		},
	}

	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	st := New(sqlDB)

	qRows, err := st.Tracks().ListQualityCounts(context.Background())
	if err != nil || len(qRows) != 1 || qRows[0].Format != "flac" || qRows[0].Count != 12 {
		t.Fatalf("ListQualityCounts = (%+v, %v)", qRows, err)
	}

	roots, err := st.Tracks().ListRootCounts(context.Background(), []string{"/music", "/music-ro"})
	if err != nil || roots["/music"] != 10 || roots["/music-ro"] != 2 {
		t.Fatalf("ListRootCounts = (%+v, %v)", roots, err)
	}
	if len(queries) < 2 || !strings.Contains(queries[1], `lt.path LIKE $2 ESCAPE '\'`) {
		t.Fatalf("expected escaped LIKE root grouping query, got: %v", queries)
	}
}

func TestUpsertTrackBatchStripsNULBytes(t *testing.T) {
	var capturedArgs []driver.NamedValue
	drv := &fnDriver{
		execFn: func(_ string, args []driver.NamedValue) (driver.Result, error) {
			capturedArgs = append(capturedArgs, args...)
			return driver.RowsAffected(1), nil
		},
	}
	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	st := New(sqlDB)

	batch := []ScannedTrackInput{{
		Path:         "/music/Art\x00ist/01.flac",
		ArtistCredit: "Art\x00ist",
		AlbumArtist:  "Album\x00Artist",
		AlbumTitle:   "Al\x00bum",
		TrackTitle:   "Ti\x00tle",
		Format:       "fl\x00ac",
		Genres:       "Ro\x00ck",
	}}
	if err := upsertTrackBatch(context.Background(), sqlDB, batch); err != nil {
		t.Fatalf("upsertTrackBatch: %v", err)
	}
	if err := st.Tracks().PersistScannedTrackMeta(context.Background(), batch); err != nil {
		t.Fatalf("PersistScannedTrackMeta: %v", err)
	}
	for i, arg := range capturedArgs {
		if s, ok := arg.Value.(string); ok && strings.Contains(s, "\x00") {
			t.Fatalf("arg[%d] still contains NUL byte: %q", i, s)
		}
	}
}

func TestUpdateWantedStatusGuardsAndNamedResultStructs(t *testing.T) {
	var queries []string
	drv := &fnDriver{
		execFn: func(query string, _ []driver.NamedValue) (driver.Result, error) {
			queries = append(queries, query)
			return driver.RowsAffected(1), nil
		},
	}
	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	st := New(sqlDB)

	if err := st.Wanted().UpdateWantedStatus(context.Background(), 42, domain.WantedStatus("bogus"), "err"); err == nil {
		t.Fatal("expected error for invalid target status")
	}
	if err := st.Wanted().UpdateWantedStatus(context.Background(), 42, domain.WantedStatusSearching, ""); err != nil {
		t.Fatalf("UpdateWantedStatus(searching): %v", err)
	}
	if len(queries) == 0 || !strings.Contains(queries[len(queries)-1], "status = ANY($4)") {
		t.Fatalf("expected UpdateWantedStatus SQL to guard prior status, got: %v", queries)
	}
}

func TestTrackRepoPagesAlbArtistAndStarredCutoff(t *testing.T) {
	if got := trackPageOrderBy("alb_artist", "asc"); !strings.Contains(got, "lt.artist_credit") {
		t.Fatalf("trackPageOrderBy(alb_artist) = %q, want lt.artist_credit", got)
	}
	cur := encodeKeysetCursor("artist a", "42")
	if expr, _, _, idVal, ok := trackKeysetInfo("alb_artist", "asc", cur); !ok || expr != "LOWER(lt.artist_credit)" || idVal != 42 {
		t.Fatalf("trackKeysetInfo(alb_artist) = (%q, %d, %v)", expr, idVal, ok)
	}
	if next := nextTrackCursor("alb_artist", LibraryTrackRow{ID: 7, ArtistCredit: "Artist B"}); next == "" {
		t.Fatal("nextTrackCursor(alb_artist) returned empty cursor")
	}
	whereSQL, _ := buildTrackPageWhere(TrackPageQuery{StarredCutoff: true})
	if !strings.Contains(whereSQL, "ignore_cutoff = FALSE") || !strings.Contains(whereSQL, "NOT (LOWER(COALESCE(m.format, '')) IN") {
		t.Fatalf("buildTrackWhereSQL(StarredCutoff) missing quality cutoff predicate: %q", whereSQL)
	}
	if !strings.Contains(whereSQL, "COALESCE(lt.ignore_mb_matching, FALSE) = FALSE") {
		t.Fatalf("buildTrackPageWhere default should hide dismissed ignore_mb_matching items: %q", whereSQL)
	}
	dismissedSQL, _ := buildTrackPageWhere(TrackPageQuery{ShowDismissed: true})
	if !strings.Contains(dismissedSQL, "COALESCE(lt.ignore_mb_matching, FALSE) = TRUE") {
		t.Fatalf("buildTrackPageWhere(ShowDismissed=true) should filter to dismissed items: %q", dismissedSQL)
	}
}

func TestJobRepoDeferFinalAttemptAndRowsAffected(t *testing.T) {
	var queries []string
	var affected int64 = 1
	drv := &fnDriver{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			queries = append(queries, q)
			return driver.RowsAffected(affected), nil
		},
	}
	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	st := New(sqlDB)

	if err := st.Jobs().Defer(context.Background(), 7, time.Now().Add(time.Minute), "rate limited"); err != nil {
		t.Fatalf("Defer with 1 row affected failed: %v", err)
	}
	if len(queries) == 0 || strings.Contains(queries[0], "attempts < max_attempts") {
		t.Fatalf("Defer SQL must not restrict attempts < max_attempts, got: %v", queries)
	}

	affected = 0
	err := st.Jobs().Defer(context.Background(), 7, time.Now().Add(time.Minute), "rate limited")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Defer with 0 rows affected = %v, want ErrNotFound", err)
	}
	if err := st.Jobs().ExtendLease(context.Background(), 7, time.Now(), time.Minute); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ExtendLease with 0 rows affected = %v, want ErrNotFound", err)
	}
}

func TestReconcileStaleActiveWantedGuards(t *testing.T) {
	var queries []string
	drv := &fnDriver{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			queries = append(queries, q)
			return driver.RowsAffected(1), nil
		},
	}
	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	st := New(sqlDB)

	n, err := st.Wanted().ReconcileStaleActiveWanted(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("ReconcileStaleActiveWanted = (%d, %v), want (2, nil)", n, err)
	}
	if len(queries) != 2 {
		t.Fatalf("expected 2 SQL updates (failed + pending), got %d", len(queries))
	}
	for i, q := range queries {
		if !strings.Contains(q, "INTERVAL '2 minutes'") {
			t.Fatalf("query %d missing updated_at grace window: %s", i, q)
		}
		if !strings.Contains(q, "~ '^[0-9]+$'") {
			t.Fatalf("query %d missing safe integer cast regex: %s", i, q)
		}
	}
	if !strings.Contains(queries[0], "SET status = 'failed'") {
		t.Fatalf("expected first query to mark permanently failed jobs as failed: %s", queries[0])
	}
}

func TestSummarySchedulerMaxDelayCeiling(t *testing.T) {
	sc := &summaryScheduler{
		debounceDelay: 40 * time.Millisecond,
		maxDelay:      90 * time.Millisecond,
	}
	defer sc.stop()

	fired := make(chan struct{}, 1)
	start := time.Now()
	for i := 0; i < 6; i++ {
		sc.schedule(func() {
			select {
			case fired <- struct{}{}:
			default:
			}
		})
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case <-fired:
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("summaryScheduler took too long: %v", elapsed)
		}
	case <-time.After(time.Second):
		t.Fatal("expected summaryScheduler to fire despite continuous reschedules")
	}
}

func TestRefreshLibrarySummariesSerializedUpsert(t *testing.T) {
	var mu sync.Mutex
	var execQueries []string
	drv := &fnDriver{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			execQueries = append(execQueries, q)
			mu.Unlock()
			return driver.RowsAffected(1), nil
		},
	}
	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	st := New(sqlDB)

	if err := st.Tracks().RefreshLibrarySummaries(context.Background()); err != nil {
		t.Fatalf("RefreshLibrarySummaries: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(execQueries) == 0 || !strings.Contains(execQueries[0], "pg_advisory_xact_lock") {
		t.Fatalf("expected first statement to acquire pg_advisory_xact_lock, got %v", execQueries)
	}
	var sawUpsert bool
	for _, q := range execQueries {
		if strings.Contains(q, "INSERT INTO library_album_summaries") && strings.Contains(q, "ON CONFLICT (album_key) DO UPDATE") {
			sawUpsert = true
		}
	}
	if !sawUpsert {
		t.Fatalf("expected library_album_summaries insert to use ON CONFLICT (album_key) DO UPDATE")
	}
}
