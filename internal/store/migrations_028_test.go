package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestMigration028LoadedAndReposUsePromotedTables(t *testing.T) {
	migs, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	if len(migs) == 0 || migs[len(migs)-1].Version < 28 {
		t.Fatalf("expected latest migration version >= 28, got %d migrations", len(migs))
	}
	var m28 string
	for _, m := range migs {
		if m.Version == 28 {
			m28 = m.SQL
			break
		}
	}
	if m28 == "" {
		t.Fatal("migration 028 not found")
	}
	for _, want := range []string{
		"DROP TABLE IF EXISTS users",
		"CREATE TABLE IF NOT EXISTS artist_monitoring_rules",
		"INSERT INTO artist_monitoring_rules",
		"CREATE TABLE IF NOT EXISTS track_lyrics_meta",
		"has_cover",
		"probe_status",
	} {
		if !strings.Contains(m28, want) {
			t.Fatalf("migration 028 missing %q", want)
		}
	}

	var mu sync.Mutex
	var queries []string
	var execs []string
	drv := &fnDriver{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			mu.Lock()
			queries = append(queries, q)
			mu.Unlock()
			if strings.Contains(q, "FROM artist_monitoring_rules") && strings.Contains(q, "WHERE artist_mbid") {
				return &fnRows{
					cols: []string{"scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"},
					rows: [][]driver.Value{{"selected", "{Album,EP}", "{}", "flac_only", "flac-standard", "", ""}},
				}, nil
			}
			if strings.Contains(q, "SELECT COUNT(*)") {
				return &fnRows{cols: []string{"count"}, rows: [][]driver.Value{{int64(3)}}}, nil
			}
			return &fnRows{}, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			execs = append(execs, q)
			mu.Unlock()
			return driver.RowsAffected(1), nil
		},
	}
	db := sql.OpenDB(&fnConnector{d: drv})
	defer db.Close()
	st := New(db)
	ctx := context.Background()

	rule, ok, err := st.Artists().GetArtistRule(ctx, "11111111-1111-4111-8111-111111111111")
	if err != nil || !ok || rule.QualityProfile != "flac_only" {
		t.Fatalf("GetArtistRule = (%+v, %v, %v)", rule, ok, err)
	}
	if err := st.Artists().UpsertArtistRule(ctx, "11111111-1111-4111-8111-111111111111", domain.DefaultMonitoringRule()); err != nil {
		t.Fatalf("UpsertArtistRule: %v", err)
	}
	if _, err := st.Tracks().ListTracksForLyricsUpgrade(ctx, 7*24*time.Hour, 25); err != nil {
		t.Fatalf("ListTracksForLyricsUpgrade: %v", err)
	}
	now := time.Now().UTC()
	if err := st.Tracks().UpsertTrackLyricsMeta(ctx, "/music/a.flac", "synced", "lrclib", &now); err != nil {
		t.Fatalf("UpsertTrackLyricsMeta: %v", err)
	}
	hasCov := false
	if err := st.Tracks().UpdateTrackHealthMeta(ctx, "/music/a.flac", &hasCov, &now, "corrupt", &now); err != nil {
		t.Fatalf("UpdateTrackHealthMeta: %v", err)
	}
	if cnt, err := st.Tracks().CountTracksWithZeroDuration(ctx); err != nil || cnt != 3 {
		t.Fatalf("CountTracksWithZeroDuration = (%d, %v)", cnt, err)
	}

	mu.Lock()
	defer mu.Unlock()
	allQ := strings.Join(queries, "\n")
	allE := strings.Join(execs, "\n")
	if !strings.Contains(allQ, "track_lyrics_meta") || !strings.Contains(allQ, "probe_status IN ('corrupt', 'unreadable')") {
		t.Fatalf("expected lyrics_meta and probe_status queries, got:\n%s", allQ)
	}
	if !strings.Contains(allE, "INSERT INTO artist_monitoring_rules") ||
		!strings.Contains(allE, "INSERT INTO track_lyrics_meta") ||
		!strings.Contains(allE, "probe_status") {
		t.Fatalf("expected promoted table writes, got:\n%s", allE)
	}
}
