package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type lyricsEditorBackend struct {
	*StoreBackend
	lastTrackID int64
	lastLyrics  string
	lastMode    string
	lastTagUpd  TrackTagUpdate
	inspectInfo FileInspectInfo
}

func (b *lyricsEditorBackend) UpdateTrackTags(_ context.Context, trackID int64, upd TrackTagUpdate) error {
	b.lastTrackID = trackID
	b.lastTagUpd = upd
	return nil
}

func (b *lyricsEditorBackend) SaveTrackLyrics(_ context.Context, trackID int64, lyrics, mode string) error {
	b.lastTrackID = trackID
	b.lastLyrics = lyrics
	b.lastMode = mode
	return nil
}

func (b *lyricsEditorBackend) InspectTrack(_ context.Context, trackID int64) (FileInspectInfo, error) {
	info := b.inspectInfo
	info.TrackID = trackID
	return info, nil
}

func TestSaveTrackLyricsAndInspectLyrics(t *testing.T) {
	be := &lyricsEditorBackend{
		StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, nil),
		inspectInfo: FileInspectInfo{
			Title:        "Test Track",
			TrackNumber:  3,
			DiscNumber:   2,
			ISRC:         "USRC17607839",
			Lyrics:       "[00:05.00] Hello world",
			LyricsSource: "sidecar",
		},
	}
	if err := be.SaveDirectoryConfig(context.Background(), DirectoryConfig{MusicRoot: t.TempDir(), StagingRoot: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(be, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Inspect returns lyrics, lyrics_source, track_number, disc_number, isrc
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/tracks/42/inspect", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect status = %d", rec.Code)
	}
	var got FileInspectInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode inspect: %v", err)
	}
	if got.Lyrics != "[00:05.00] Hello world" || got.LyricsSource != "sidecar" || got.TrackNumber != 3 || got.DiscNumber != 2 || got.ISRC != "USRC17607839" {
		t.Fatalf("unexpected inspect info: %+v", got)
	}

	// 2. SaveTrackLyrics via JSON
	form := url.Values{}
	form.Set("lyrics", "[00:01.00] Updated")
	form.Set("lyrics_mode", "sidecar")
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/tracks/42/lyrics", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save lyrics status = %d: %s", rec.Code, rec.Body.String())
	}
	if be.lastTrackID != 42 || be.lastLyrics != "[00:01.00] Updated" || be.lastMode != "sidecar" {
		t.Fatalf("unexpected saved lyrics call: id=%d lyrics=%q mode=%q", be.lastTrackID, be.lastLyrics, be.lastMode)
	}

	// 3. SaveTrackLyrics via redirect
	form.Set("redirect", "/releases/12345678-1234-1234-1234-1234567890ab")
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/tracks/42/lyrics", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save lyrics redirect status = %d", rec.Code)
	}

	// 4. UpdateTrackTags forwards lyrics_mode
	tagForm := url.Values{}
	tagForm.Set("title", "Test Track")
	tagForm.Set("lyrics", "[00:02.00] Both")
	tagForm.Set("lyrics_mode", "both")
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/tracks/42/tags", strings.NewReader(tagForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("update track tags status = %d", rec.Code)
	}
	if be.lastTagUpd.LyricsMode != "both" {
		t.Fatalf("expected UpdateTrackTags LyricsMode=both, got %q", be.lastTagUpd.LyricsMode)
	}

	// 5. Clear toggles + helper copy in layout & batch-track-summary in modals_tags.js
	pageRec := httptest.NewRecorder()
	h.ServeHTTP(pageRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library", nil))
	pageBody := pageRec.Body.String()
	for _, want := range []string{
		`Blank fields keep their current value.`,
		`id="batch-track-summary"`,
		`name="include_readonly_db"`,
		`name="clear_isrc"`,
		`name="clear_label"`,
		`name="clear_barcode"`,
	} {
		if !strings.Contains(pageBody, want) {
			t.Fatalf("expected %q in rendered layout", want)
		}
	}

	// 6. htmx:responseError extracts real server error & cover picker uses resetCoverSources
	coreRec := httptest.NewRecorder()
	h.ServeHTTP(coreRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil))
	if !strings.Contains(coreRec.Body.String(), "extractXHRMessage") || !strings.Contains(coreRec.Body.String(), "modal-htmx-error") {
		t.Fatal("expected core.js to surface real server errors via extractXHRMessage and .modal-htmx-error")
	}
	tagsRec := httptest.NewRecorder()
	h.ServeHTTP(tagsRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/modals_tags.js", nil))
	if !strings.Contains(tagsRec.Body.String(), "resetCoverSources") {
		t.Fatal("expected modals_tags.js to use shared resetCoverSources helper")
	}
}
