package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type memEntityRow struct {
	payloadJSON    string
	cachedAt       time.Time
	lastAccessedAt time.Time
	hitCount       int
}

type memEntityCacheDriver struct {
	mu      sync.Mutex
	rows    map[string]memEntityRow
	puts    int
	queries int
}

func newMemEntityCacheStore(t *testing.T) (*store.Store, *memEntityCacheDriver) {
	t.Helper()
	drv := &memEntityCacheDriver{rows: make(map[string]memEntityRow)}
	db := sql.OpenDB(&memEntityCacheConnector{drv: drv})
	t.Cleanup(func() { _ = db.Close() })
	return store.New(db), drv
}

func (d *memEntityCacheDriver) seed(kind, mbid, payload string, cachedAt time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rows[kind+":"+mbid] = memEntityRow{
		payloadJSON:    payload,
		cachedAt:       cachedAt,
		lastAccessedAt: cachedAt,
		hitCount:       1,
	}
}

func (d *memEntityCacheDriver) putCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.puts
}

func (d *memEntityCacheDriver) getPayload(kind, mbid string) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r, ok := d.rows[kind+":"+mbid]
	return r.payloadJSON, ok
}

type memEntityCacheConnector struct{ drv *memEntityCacheDriver }

func (c *memEntityCacheConnector) Connect(context.Context) (driver.Conn, error) {
	return &memEntityCacheConn{drv: c.drv}, nil
}

func (c *memEntityCacheConnector) Driver() driver.Driver { return nil }

type memEntityCacheConn struct{ drv *memEntityCacheDriver }

func (c *memEntityCacheConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *memEntityCacheConn) Close() error              { return nil }
func (c *memEntityCacheConn) Begin() (driver.Tx, error) { return nil, errors.New("not implemented") }

func (c *memEntityCacheConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.drv.mu.Lock()
	defer c.drv.mu.Unlock()
	c.drv.queries++
	if strings.Contains(query, "FROM mb_entity_cache") && len(args) >= 2 {
		kind, _ := args[0].Value.(string)
		mbid, _ := args[1].Value.(string)
		row, ok := c.drv.rows[kind+":"+mbid]
		if !ok {
			return &memEntityRows{cols: []string{"payload_json", "cached_at", "last_accessed_at", "hit_count"}}, nil
		}
		return &memEntityRows{
			cols: []string{"payload_json", "cached_at", "last_accessed_at", "hit_count"},
			data: [][]driver.Value{{row.payloadJSON, row.cachedAt, row.lastAccessedAt, int64(row.hitCount)}},
		}, nil
	}
	return &memEntityRows{cols: []string{"ok"}}, nil
}

func (c *memEntityCacheConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.drv.mu.Lock()
	defer c.drv.mu.Unlock()
	if strings.Contains(query, "INSERT INTO mb_entity_cache") && len(args) >= 3 {
		kind, _ := args[0].Value.(string)
		mbid, _ := args[1].Value.(string)
		payload, _ := args[2].Value.(string)
		now := time.Now().UTC()
		prev := c.drv.rows[kind+":"+mbid]
		c.drv.rows[kind+":"+mbid] = memEntityRow{
			payloadJSON:    payload,
			cachedAt:       now,
			lastAccessedAt: now,
			hitCount:       prev.hitCount + 1,
		}
		c.drv.puts++
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(1), nil
}

type memEntityRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *memEntityRows) Columns() []string { return r.cols }
func (r *memEntityRows) Close() error      { return nil }
func (r *memEntityRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

type countingCacheMBClient struct {
	artistCalls int
	rgCalls     int
	relCalls    int

	artistRGs []domain.ReleaseGroup
	rgRels    []domain.Release
	rel       domain.Release

	artistErr error
	rgErr     error
	relErr    error
}

func (m *countingCacheMBClient) ListArtistReleaseGroups(context.Context, string) ([]domain.ReleaseGroup, error) {
	m.artistCalls++
	return m.artistRGs, m.artistErr
}

func (m *countingCacheMBClient) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	m.rgCalls++
	return m.rgRels, m.rgErr
}

func (m *countingCacheMBClient) GetRelease(context.Context, string) (domain.Release, error) {
	m.relCalls++
	return m.rel, m.relErr
}

func (m *countingCacheMBClient) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return m.rel, m.relErr
}

func TestWorkerMetadataCacheHitMissAnd503NoPoison(t *testing.T) {
	const (
		artistMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID     = "22222222-2222-4222-8222-222222222222"
		relMBID    = "33333333-3333-4333-8333-333333333333"
	)
	ctx := context.Background()
	st, drv := newMemEntityCacheStore(t)
	mbCli := &countingCacheMBClient{
		artistRGs: []domain.ReleaseGroup{{MBID: rgMBID, ArtistMBID: artistMBID, Title: "Cached Album", PrimaryType: "Album"}},
		rgRels:    []domain.Release{{MBID: relMBID, ReleaseGroupMBID: rgMBID, Title: "Cached Album", Status: "Official"}},
		rel: domain.Release{
			MBID:             relMBID,
			ReleaseGroupMBID: rgMBID,
			Title:            "Cached Album",
			Status:           "Official",
			Tracks:           []domain.TrackManifest{{Title: "Track 1", DurationMS: 180000}},
		},
	}
	w := &Worker{st: st, mb: mbCli}

	// 1. Cold miss populates cache; second call hits cache with 0 extra MB calls.
	rgs, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL)
	if err != nil || len(rgs) != 1 || mbCli.artistCalls != 1 {
		t.Fatalf("artist cold miss = (%v, %v, calls=%d)", rgs, err, mbCli.artistCalls)
	}
	rgs, err = w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL)
	if err != nil || len(rgs) != 1 || mbCli.artistCalls != 1 {
		t.Fatalf("artist warm hit should skip MB call: (%v, %v, calls=%d)", rgs, err, mbCli.artistCalls)
	}

	rels, err := w.cachedGetReleaseGroupReleases(ctx, mbCli, rgMBID, releaseGroupCacheTTL)
	if err != nil || len(rels) != 1 || mbCli.rgCalls != 1 {
		t.Fatalf("rg cold miss = (%v, %v, calls=%d)", rels, err, mbCli.rgCalls)
	}
	rels, err = w.cachedGetReleaseGroupReleases(ctx, mbCli, rgMBID, releaseGroupCacheTTL)
	if err != nil || len(rels) != 1 || mbCli.rgCalls != 1 {
		t.Fatalf("rg warm hit should skip MB call: (%v, %v, calls=%d)", rels, err, mbCli.rgCalls)
	}

	rel, err := w.cachedGetRelease(ctx, relMBID, releaseCacheTTL)
	if err != nil || len(rel.Tracks) != 1 || mbCli.relCalls != 1 {
		t.Fatalf("release cold miss = (%+v, %v, calls=%d)", rel, err, mbCli.relCalls)
	}
	rel, err = w.cachedGetRelease(ctx, relMBID, releaseCacheTTL)
	if err != nil || len(rel.Tracks) != 1 || mbCli.relCalls != 1 {
		t.Fatalf("release warm hit should skip MB call: (%+v, %v, calls=%d)", rel, err, mbCli.relCalls)
	}

	// 2. Stale entry falls back on MB 503 without overwriting cache.
	staleAt := time.Now().UTC().Add(-10 * 24 * time.Hour)
	artistPayload, _ := drv.getPayload("artist_rgs", artistMBID)
	rgPayload, _ := drv.getPayload("release_group", rgMBID)
	relPayload, _ := drv.getPayload("release", relMBID)
	drv.seed("artist_rgs", artistMBID, artistPayload, staleAt)
	drv.seed("release_group", rgMBID, rgPayload, staleAt)
	drv.seed("release", relMBID, relPayload, time.Now().UTC().Add(-40*24*time.Hour))

	err503 := &httpclient.HTTPStatusError{StatusCode: http.StatusServiceUnavailable}
	mbCli.artistErr = err503
	mbCli.rgErr = err503
	mbCli.relErr = err503
	putsBefore := drv.putCount()

	if got, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL); err != nil || len(got) != 1 {
		t.Fatalf("artist stale 503 fallback failed: (%v, %v)", got, err)
	}
	if got, err := w.cachedGetReleaseGroupReleases(ctx, mbCli, rgMBID, releaseGroupCacheTTL); err != nil || len(got) != 1 {
		t.Fatalf("rg stale 503 fallback failed: (%v, %v)", got, err)
	}
	if got, err := w.cachedGetRelease(ctx, relMBID, releaseCacheTTL); err != nil || len(got.Tracks) != 1 {
		t.Fatalf("release stale 503 fallback failed: (%+v, %v)", got, err)
	}
	if drv.putCount() != putsBefore {
		t.Fatalf("MB 503 must not overwrite valid cached entries: puts %d -> %d", putsBefore, drv.putCount())
	}

	// 3. Uncached 503 returns error and does not poison cache.
	const missingArtist = "44444444-4444-4444-8444-444444444444"
	if _, err := w.cachedListArtistReleaseGroups(ctx, missingArtist, artistReleaseGroupsCacheTTL); err == nil {
		t.Fatal("expected error for uncached artist on MB 503")
	}
	if _, ok := drv.getPayload("artist_rgs", missingArtist); ok {
		t.Fatal("uncached MB 503 must not write to cache")
	}
}

func TestWorkerArtistRGsCacheDoesNotCollideWithArtistDetailView(t *testing.T) {
	const (
		artistMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID     = "22222222-2222-4222-8222-222222222222"
	)
	ctx := context.Background()
	st, drv := newMemEntityCacheStore(t)

	// Simulate web app writing an ArtistDetailView payload under kind="artist".
	artistDetailJSON := `{"status":"ready","profile":{"mbid":"` + artistMBID + `","name":"Perfume"}}`
	if err := st.EntityCache().Put(ctx, "artist", artistMBID, artistDetailJSON); err != nil {
		t.Fatalf("seed artist detail: %v", err)
	}

	mbCli := &countingCacheMBClient{
		artistRGs: []domain.ReleaseGroup{{MBID: rgMBID, ArtistMBID: artistMBID, Title: "GAME", PrimaryType: "Album"}},
	}
	w := &Worker{st: st, mb: mbCli}

	rgs, err := w.cachedListArtistReleaseGroups(ctx, artistMBID, artistReleaseGroupsCacheTTL)
	if err != nil || len(rgs) != 1 || mbCli.artistCalls != 1 {
		t.Fatalf("cachedListArtistReleaseGroups = (%v, %v, calls=%d)", rgs, err, mbCli.artistCalls)
	}

	// "artist" entry must remain untouched, and "artist_rgs" must hold the release groups.
	gotDetail, ok := drv.getPayload("artist", artistMBID)
	if !ok || gotDetail != artistDetailJSON {
		t.Fatalf("artist detail cache entry was overwritten: ok=%v payload=%q", ok, gotDetail)
	}
	if _, ok := drv.getPayload("artist_rgs", artistMBID); !ok {
		t.Fatal("expected artist_rgs cache entry to be populated")
	}
}
