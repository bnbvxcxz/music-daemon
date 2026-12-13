package web

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type countingStubDriver struct {
	queries *atomic.Int64
}

func (d *countingStubDriver) Open(string) (driver.Conn, error) {
	return &countingStubConn{queries: d.queries}, nil
}

type countingStubConn struct{ queries *atomic.Int64 }

func (c *countingStubConn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("unused") }
func (c *countingStubConn) Close() error                        { return nil }
func (c *countingStubConn) Begin() (driver.Tx, error)           { return &countingStubTx{}, nil }
func (c *countingStubConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	c.queries.Add(1)
	return &countingEmptyRows{}, nil
}

func (c *countingStubConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	c.queries.Add(1)
	return driver.RowsAffected(0), nil
}

type countingStubTx struct{}

func (t *countingStubTx) Commit() error   { return nil }
func (t *countingStubTx) Rollback() error { return nil }

type countingEmptyRows struct{}

func (r *countingEmptyRows) Columns() []string           { return []string{"c"} }
func (r *countingEmptyRows) Close() error                { return nil }
func (r *countingEmptyRows) Next(_ []driver.Value) error { return io.EOF }

func TestETagAnd304NotModifiedStaticAndCover(t *testing.T) {
	mbid := "11111111-1111-4111-8111-111111111111"
	fb := &fakeWebBackend{}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Static asset ETag -> 304 Not Modified.
	req1 := httptest.NewRequest(http.MethodGet, "/static/core.js", nil)
	rec1 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Header().Get("ETag") == "" {
		t.Fatalf("static core.js = %d, etag=%q", rec1.Code, rec1.Header().Get("ETag"))
	}
	req2 := httptest.NewRequest(http.MethodGet, "/static/core.js", nil)
	req2.Header.Set("If-None-Match", rec1.Header().Get("ETag"))
	rec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("static conditional GET = %d, want 304", rec2.Code)
	}

	// 2. Local cover ETag -> 304 Not Modified.
	covPath := filepath.Join(t.TempDir(), "cover.jpg")
	if err := os.WriteFile(covPath, []byte("fake-jpeg-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	req3 := httptest.NewRequest(http.MethodGet, "/covers/"+mbid, nil)
	rec3 := httptest.NewRecorder()
	serveCoverFileWithCache(rec3, req3, covPath)
	if rec3.Code != http.StatusOK || rec3.Header().Get("ETag") == "" {
		t.Fatalf("cover GET = %d, etag=%q", rec3.Code, rec3.Header().Get("ETag"))
	}
	req4 := httptest.NewRequest(http.MethodGet, "/covers/"+mbid, nil)
	req4.Header.Set("If-None-Match", rec3.Header().Get("ETag"))
	rec4 := httptest.NewRecorder()
	serveCoverFileWithCache(rec4, req4, covPath)
	if rec4.Code != http.StatusNotModified {
		t.Fatalf("cover conditional GET = %d, want 304", rec4.Code)
	}
}

func TestLibraryAndHealthNonNPlusOneQueryBudget(t *testing.T) {
	var qCount atomic.Int64
	drvName := fmt.Sprintf("counting_stub_%d", qCount.Load())
	sql.Register(drvName, &countingStubDriver{queries: &qCount})
	db, err := sql.Open(drvName, "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sb := NewStoreBackend(store.New(db), nil, nil, nil)
	qCount.Store(0)
	_, _ = sb.GetLibrary(context.Background(), LibraryQuery{Tab: "albums"})
	if got := qCount.Load(); got > 10 {
		t.Fatalf("GetLibrary query count = %d, want <= 10 (non-N+1)", got)
	}
	qCount.Store(0)
	_, _ = sb.GetLibraryHealth(context.Background())
	if got := qCount.Load(); got > 10 {
		t.Fatalf("GetLibraryHealth query count = %d, want <= 10 (non-N+1)", got)
	}
}

func BenchmarkLibraryAggregator250k(b *testing.B) {
	const n = 250000
	tracks := make([]LibraryTrackRow, n)
	for i := 0; i < n; i++ {
		albIdx := i / 12
		artIdx := albIdx / 8
		tracks[i] = LibraryTrackRow{
			TrackRow: TrackRow{
				ID:           int64(i + 1),
				Path:         fmt.Sprintf("/synthetic/artist-%d/album-%d/%02d.flac", artIdx, albIdx, (i%12)+1),
				DiscNumber:   1,
				TrackNumber:  (i % 12) + 1,
				Title:        fmt.Sprintf("Track %d", i),
				ArtistCredit: fmt.Sprintf("Artist %d", artIdx),
				QualityLabel: "FLAC",
				Owned:        true,
			},
			AlbumArtist: fmt.Sprintf("Artist %d", artIdx),
			AlbumTitle:  fmt.Sprintf("Album %d", albIdx),
			Year:        2020 + (albIdx % 5),
			Genres:      "Electronic; Ambient",
			LastAdded:   "2026-12-13 00:00",
			CTime:       "2026-12-13 00:00",
		}
	}
	ctx := context.Background()
	q := LibraryQuery{Tab: "albums", Sort: "album", Dir: "asc", Page: 1, Limit: 48}
	b.ResetTimer()
	for b.Loop() {
		agg := app.NewLibraryAggregator()
		for i := range tracks {
			ak := app.ComputeLibraryAlbumKey(tracks[i], false, nil)
			agg.AddTrack(ctx, tracks[i], ak, "album_artists", nil)
		}
		albums, _, _ := agg.BuildSorted(q)
		_, _ = PaginateSlice(albums, q.Page, q.Limit, 48)
	}
}
