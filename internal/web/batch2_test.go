package web

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type batch2WebBackend struct {
	*fakeWebBackend
	artistDetail    ArtistDetailView
	releaseDetail   ReleaseDetailView
	artistCoverPath string
}

func (b *batch2WebBackend) GetArtistDetail(context.Context, string) (ArtistDetailView, error) {
	return b.artistDetail, nil
}

func (b *batch2WebBackend) GetReleaseGroupDetail(context.Context, string, string) (ReleaseDetailView, error) {
	return b.releaseDetail, nil
}

func (b *batch2WebBackend) ResolveArtistCover(context.Context, string, string) (string, []byte, string) {
	return b.artistCoverPath, nil, ""
}

func TestBatch2ReleaseGroupOptInMonitoringAndUnmonitorVsDelete(t *testing.T) {
	rgMBID := "77777777-7777-4777-8777-777777777777"
	rel1 := "88888888-8888-4888-8888-888888888881"
	rel2 := "88888888-8888-4888-8888-888888888882"
	artMBID := "99999999-9999-4999-8999-999999999999"

	fb := &batch2WebBackend{
		fakeWebBackend: &fakeWebBackend{},
		artistDetail: ArtistDetailView{
			Artist:        ArtistRow{MBID: artMBID, Name: "Perfume", Monitored: false},
			ArtistTracked: false,
			Status:        "ready",
			ShowRemoteMB:  true,
		},
		releaseDetail: ReleaseDetailView{
			Release: domain.Release{
				MBID:             rel2,
				ReleaseGroupMBID: rgMBID,
				Title:            "GAME",
				ArtistCredit:     "Perfume",
				ArtistMBIDs:      []string{artMBID},
				Status:           "Pseudo-Release",
			},
			ReleaseGroupMBID:     rgMBID,
			IsReleaseGroupView:   true,
			SelectedEditionLabel: "Pseudo-Release · Romanized",
			Editions: []domain.Release{
				{MBID: rel1, Title: "GAME", Disambiguation: "Standard"},
				{MBID: rel2, Title: "GAME", Status: "Pseudo-Release", Disambiguation: "Romanized"},
			},
			Tracks: []TrackRow{
				{DiscNumber: 1, TrackNumber: 1, Title: "Polyrhythm", ArtistCredit: "Perfume", RecordingMBID: "11111111-1111-4111-8111-111111111111", Owned: false},
			},
		},
	}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Canonical release-group route + ?release= pressing selection & batch track grab.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/release-groups/mbz/"+rgMBID+"?release="+rel2, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /release-groups/mbz/%s status = %d", rgMBID, rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Pseudo-Release") || !strings.Contains(body, "Add to Library / Grab Release") || !strings.Contains(body, "wanted-track-select") {
		t.Fatalf("unexpected release group page HTML")
	}

	form := url.Values{
		"tracks":   {"11111111-1111-4111-8111-111111111111|Perfume|Polyrhythm"},
		"redirect": {"/release-groups/mbz/" + rgMBID},
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/wanted/tracks", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /wanted/tracks status = %d", rec.Code)
	}

	// 2. Unmonitored remote artist must NEVER be labeled Monitored or show Unmonitor/Delete until tracked.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+artMBID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET unmonitored artist status = %d", rec.Code)
	}
	body = rec.Body.String()
	if strings.Contains(body, "Monitored MusicBrainz Artist") || strings.Contains(body, ">Delete Artist<") {
		t.Fatalf("untracked artist should not show Monitored label or Delete Artist")
	}
	if !strings.Contains(body, ">Monitor Artist<") {
		t.Fatalf("expected Monitor Artist button on untracked artist")
	}

	// 3. Monitored artist exposes BOTH distinct Unmonitor (toggle) and Delete Artist actions.
	fb.artistDetail.Artist.Monitored = true
	fb.artistDetail.ArtistTracked = true
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+artMBID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET monitored artist status = %d", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "/artists/mbz/"+artMBID+"/toggle") || !strings.Contains(body, ">Unmonitor<") || !strings.Contains(body, ">Delete Artist<") {
		t.Fatalf("expected distinct Unmonitor and Delete Artist buttons on monitored artist")
	}
}

func TestArtistCoverSVGAndETagCacheHeaders(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "artist.jpg")
	if err := os.WriteFile(imgPath, []byte("fakejpegbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{dir}, nil)
	fb := &batch2WebBackend{
		fakeWebBackend:  &fakeWebBackend{guard: guard},
		artistCoverPath: imgPath,
	}
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/artist?name=Test", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /covers/artist status = %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || !strings.Contains(rec.Header().Get("Cache-Control"), "max-age=604800") {
		t.Fatalf("missing cover cache headers: etag=%q cc=%q", etag, rec.Header().Get("Cache-Control"))
	}

	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/artist?name=Test", nil)
	req2.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for matching ETag, got %d", rec2.Code)
	}
}

func TestUpgradeCooldownSkipsTrackFor7Days(t *testing.T) {
	ctx := context.Background()
	trackAttemptAt := time.Now().UTC().Add(-48 * time.Hour)
	stateMap := map[string]string{}
	setStamp := func(k string, ts time.Time) {
		raw, _ := json.Marshal(ts)
		stateMap[k] = string(raw)
	}
	setStamp("upgrade_attempt_track:42", trackAttemptAt)

	st := openStubStore(t, &stubSQLState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "FROM daemon_state") && len(args) > 0 {
				if key, ok := args[0].Value.(string); ok {
					if val, found := stateMap[key]; found {
						return []string{"value", "updated_at"}, [][]driver.Value{{val, time.Now().UTC()}}, nil
					}
				}
			}
			return []string{"value", "updated_at"}, nil, nil
		},
	})
	sb := NewStoreBackend(context.Background(), st, nil, nil, nil)

	recMBID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	relMBID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	pol := UpgradePolicy{CooldownHours: 1, SkipReadOnly: false, RequireReleaseMBID: false}
	tr := TrackRow{ID: 42, ReleaseMBID: relMBID, RecordingMBID: recMBID, Path: filepath.Join(t.TempDir(), "song.mp3")}
	if !sb.ShouldSkipUpgradeTrack(ctx, tr, pol, judge.QualityProfile{}, map[string]bool{}, map[string]bool{}) {
		t.Fatal("expected track within 7-day upgrade cooldown to be skipped even when release CooldownHours elapsed")
	}

	// Expired (>7d) track cooldown without recent release attempt should NOT skip.
	setStamp("upgrade_attempt_track:42", time.Now().UTC().Add(-8*24*time.Hour))
	if sb.ShouldSkipUpgradeTrack(ctx, tr, pol, judge.QualityProfile{}, map[string]bool{}, map[string]bool{}) {
		t.Fatal("expected track older than 7-day cooldown to be eligible again")
	}
}
