package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type storageTabBackend struct {
	fakeWebBackend
	view      app.StorageView
	refreshed bool
	lastQuery app.StorageQuery
}

func (b *storageTabBackend) GetStorageView(_ context.Context, q app.StorageQuery) (app.StorageView, error) {
	b.lastQuery = q
	return b.view, nil
}

func (b *storageTabBackend) InvalidateStorageDirCache() {
	b.refreshed = true
}

func TestStorageTabRendersBarsDirsAndPlayCountDegradation(t *testing.T) {
	be := &storageTabBackend{
		view: app.StorageView{
			Mode:              "artists",
			Sort:              "size",
			Filter:            "all",
			TotalBytes:        1024 << 20,
			TrackCount:        20,
			AlbumCount:        2,
			ArtistCount:       2,
			PlayCountsEnabled: false,
			PlayCountsOK:      false,
			PlayCountsStatus:  "unconfigured",
			Artists: []app.StorageArtistRow{
				{
					Name:         "Big Artist",
					ArtistMBID:   "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
					DetailURL:    "/artists/mbz/aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
					TotalBytes:   768 << 20,
					Percent:      75.0,
					AlbumCount:   1,
					TrackCount:   12,
					QualityLabel: "FLAC Hi-Res",
					Color:        "#4e79a7",
				},
			},
			StackedSegments: []app.StorageBarSegment{
				{
					Label:      "Big Artist",
					DetailURL:  "/artists/mbz/aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
					TotalBytes: 768 << 20,
					Percent:    75.0,
					Color:      "#4e79a7",
				},
				{
					Label:      "Other",
					TotalBytes: 256 << 20,
					Percent:    25.0,
					Color:      "var(--muted)",
					IsOther:    true,
				},
			},
			Dirs: []app.StorageDirRow{
				{Label: "Music Root", Path: "/music", SizeBytes: 1024 << 20, FreeBytes: 500 << 30, TotalBytes: 1000 << 30, HasDisk: true, Exists: true},
				{Label: "Cover Cache Dir", Path: "/staging/.cover-cache", SizeBytes: 12 << 20, HasDisk: true, Exists: true},
			},
			DirsCachedAt: "2027-01-02 00:00:00",
		},
	}

	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. Artists view with Subsonic unconfigured.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=storage", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /maintenance/health?tab=storage status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`class="storage-stacked-bar"`,
		`class="storage-row-bar-fill"`,
		"Big Artist",
		"75.0%",
		"Other",
		"Music Root",
		"Cover Cache Dir",
		"Play counts: unconfigured",
		`/maintenance/health/storage/refresh`,
		`id="md-confirm-check-wrap"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in storage tab output", want)
		}
	}
	if strings.Contains(body, "Never Played") {
		t.Fatalf("did not expect Never Played pill when Subsonic is unconfigured")
	}

	// 2. Albums view with play counts enabled & synced.
	be.view.Mode = "albums"
	be.view.PlayCountsEnabled = true
	be.view.PlayCountsOK = true
	be.view.PlayCountsStatus = "ok"
	be.view.LargeCount = 1
	be.view.NeverPlayedCount = 1
	be.view.DeadWeightCount = 1
	be.view.Albums = []app.StorageAlbumRow{
		{
			Title:        "Heavy Unused",
			AlbumArtist:  "Big Artist",
			ArtistMBID:   "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
			ReleaseMBID:  "11111111-1111-1111-1111-111111111111",
			DetailURL:    "/releases/mbz/11111111-1111-1111-1111-111111111111",
			TotalBytes:   768 << 20,
			Percent:      75.0,
			TrackCount:   12,
			QualityLabel: "FLAC Hi-Res",
			DirPath:      "/music/Big Artist/Heavy Unused",
			PlayCount:    0,
			HasPlayCount: true,
		},
	}
	recAlb := httptest.NewRecorder()
	h.ServeHTTP(recAlb, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/maintenance/health?tab=storage&mode=albums", nil))
	if recAlb.Code != http.StatusOK {
		t.Fatalf("GET albums storage tab status = %d", recAlb.Code)
	}
	albBody := recAlb.Body.String()
	for _, want := range []string{
		"Hi-Res / Large (&gt; 500 MiB) (1)",
		"Never Played (1)",
		"0 Plays &amp; &gt; 500 MiB (1)",
		"Play counts: synced",
		"Heavy Unused",
		"data-storage-remove-album=\"1\"",
		"Remove Files",
		">Plays<",
	} {
		if !strings.Contains(albBody, want) {
			t.Fatalf("missing %q in storage albums view", want)
		}
	}

	// 3. Refresh endpoint invalidates cache and redirects.
	reqRef := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/maintenance/health/storage/refresh", nil)
	recRef := httptest.NewRecorder()
	h.ServeHTTP(recRef, reqRef)
	if recRef.Code != http.StatusSeeOther {
		t.Fatalf("POST /maintenance/health/storage/refresh status = %d, want 303", recRef.Code)
	}
	if !be.refreshed {
		t.Fatalf("expected InvalidateStorageDirCache to be called")
	}
}
