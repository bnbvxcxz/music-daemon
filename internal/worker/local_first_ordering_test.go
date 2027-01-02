package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type emptyPathsConnector struct{}

func (emptyPathsConnector) Connect(context.Context) (driver.Conn, error) {
	return emptyPathsConnector{}, nil
}
func (emptyPathsConnector) Driver() driver.Driver                        { return nil }
func (emptyPathsConnector) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (emptyPathsConnector) Close() error                                 { return nil }
func (emptyPathsConnector) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (emptyPathsConnector) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	return &auditRetentionRows{cols: []string{"path"}}, nil
}

type failOnResolveMB struct {
	fakeMBClient
	resolveCalls atomic.Int32
	rgListCalls  atomic.Int32
	rgReleases   []domain.Release
}

func (f *failOnResolveMB) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	f.resolveCalls.Add(1)
	return domain.Release{}, errors.New("unexpected ResolveBestRelease call")
}

func (f *failOnResolveMB) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	f.rgListCalls.Add(1)
	return f.rgReleases, nil
}

func TestIsReleaseGroupCompleteInLibrarySkipsMBWhenNoLocalPaths(t *testing.T) {
	db := sql.OpenDB(emptyPathsConnector{})
	t.Cleanup(func() { _ = db.Close() })
	mbMock := &failOnResolveMB{}
	w := NewWorker(Config{}, store.New(db), nil, mbMock, nil, nil, nil, nil, nil, nil, nil)

	complete := w.isReleaseGroupCompleteInLibrary(context.Background(), "11111111-1111-4111-8111-111111111111")
	if complete {
		t.Fatalf("expected false when no local tracks exist for release group")
	}
	if got := mbMock.resolveCalls.Load(); got != 0 {
		t.Fatalf("expected 0 ResolveBestRelease calls when library has no paths, got %d", got)
	}
}

type failIfCoverFetched struct {
	calls atomic.Int32
}

func (f *failIfCoverFetched) FetchCoverArt(context.Context, domain.Release) ([]byte, string, error) {
	f.calls.Add(1)
	return nil, "", errors.New("unexpected FetchCoverArt call")
}

func TestApplyLoosieCoverArtReusesExistingSidecarBeforeFetch(t *testing.T) {
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "01 - Track.flac")
	if err := os.WriteFile(trackPath, []byte("audio"), 0o644); err != nil {
		t.Fatalf("write track: %v", err)
	}
	sidecar := tagger.LoosieSidecarCoverPath(trackPath, ".jpg")
	if err := os.WriteFile(sidecar, []byte("\xff\xd8\xffexisting-jpeg"), 0o644); err != nil {
		t.Fatalf("write sidecar: %v", err)
	}

	fetcher := &failIfCoverFetched{}
	guard := tagger.NewPathGuard([]string{dir}, nil)
	w := NewWorker(Config{}, &store.Store{}, nil, nil, nil, nil, nil, guard, nil, nil, nil)
	w.coverFetcher = fetcher

	w.applyLoosieCoverArt(context.Background(), domain.Release{
		MBID: "11111111-1111-4111-8111-111111111111",
	}, trackPath, HygieneConfig{EmbedCoverArt: false})

	if got := fetcher.calls.Load(); got != 0 {
		t.Fatalf("expected 0 remote cover fetches when sidecar exists, got %d", got)
	}
}

func TestFetchCoverArtTriesPrimaryURLsBeforeListingReleaseGroup(t *testing.T) {
	const (
		relMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID  = "22222222-2222-4222-8222-222222222222"
		sibMBID = "33333333-3333-4333-8333-333333333333"
	)

	t.Run("primary hit skips GetReleaseGroupReleases", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/release/"+relMBID+"/front" {
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write([]byte("\xff\xd8\xffprimary-cover"))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		mbMock := &failOnResolveMB{rgReleases: []domain.Release{{MBID: sibMBID}}}
		w := NewWorker(Config{CoverArtBaseURL: srv.URL}, &store.Store{}, nil, mbMock, nil, nil, nil, nil, nil, nil, nil)
		body, _, err := w.fetchCoverArt(context.Background(), domain.Release{MBID: relMBID, ReleaseGroupMBID: rgMBID})
		if err != nil || len(body) == 0 {
			t.Fatalf("expected primary cover hit, got len=%d err=%v", len(body), err)
		}
		if got := mbMock.rgListCalls.Load(); got != 0 {
			t.Fatalf("expected 0 GetReleaseGroupReleases calls on primary hit, got %d", got)
		}
	})

	t.Run("primary 404s fall back to sibling edition list", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/release/"+sibMBID+"/front" {
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write([]byte("\xff\xd8\xffsibling-cover"))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		mbMock := &failOnResolveMB{rgReleases: []domain.Release{{MBID: sibMBID}}}
		w := NewWorker(Config{CoverArtBaseURL: srv.URL}, &store.Store{}, nil, mbMock, nil, nil, nil, nil, nil, nil, nil)
		body, _, err := w.fetchCoverArt(context.Background(), domain.Release{MBID: relMBID, ReleaseGroupMBID: rgMBID})
		if err != nil || len(body) == 0 {
			t.Fatalf("expected sibling cover hit after primary 404s, got len=%d err=%v", len(body), err)
		}
		if got := mbMock.rgListCalls.Load(); got != 1 {
			t.Fatalf("expected 1 GetReleaseGroupReleases call after primary 404s, got %d", got)
		}
	})
}
