package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type batch2Backend struct {
	*fakeWebBackend
	localFiles   []string
	localImgPath string
	remoteCalled int
}

func (b *batch2Backend) ListLocalDirectoryImages(context.Context, string, int64) []string {
	return b.localFiles
}

func (b *batch2Backend) ResolveLocalDirectoryImage(_ context.Context, _ string, _ int64, name string) (string, error) {
	if name == "front.jpg" && b.localImgPath != "" {
		return b.localImgPath, nil
	}
	return "", os.ErrNotExist
}

func (b *batch2Backend) ProposeAlbumCovers(context.Context, string, int64) []CoverCandidate {
	b.remoteCalled++
	return []CoverCandidate{{URL: "https://example.com/caa.jpg", Source: "Cover Art Archive"}}
}

func TestLazyCoverPickerAndLocalImages(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "front.jpg")
	if err := os.WriteFile(imgPath, []byte("\xff\xd8\xff\xe0jpeg"), 0o644); err != nil {
		t.Fatalf("seed jpg: %v", err)
	}
	b := &batch2Backend{
		fakeWebBackend: &fakeWebBackend{guard: tagger.NewPathGuard([]string{dir}, nil)},
		localFiles:     []string{"front.jpg", "back.png"},
		localImgPath:   imgPath,
	}
	srv, err := NewServer(b, b.guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. modals_tags.js must NOT call /covers/candidates inside openCoverModal.
	jsW := httptest.NewRecorder()
	h.ServeHTTP(jsW, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/modals_tags.js", nil))
	js := jsW.Body.String()
	openIdx := strings.Index(js, "function openCoverModal(")
	loadIdx := strings.Index(js, "function loadRemoteCoverProposals()")
	if openIdx < 0 || loadIdx <= openIdx {
		t.Fatalf("missing openCoverModal or loadRemoteCoverProposals in modals_tags.js")
	}
	openFnBody := js[openIdx:loadIdx]
	if strings.Contains(openFnBody, "/covers/candidates") {
		t.Fatal("openCoverModal still auto-fetches /covers/candidates on modal open")
	}
	if !strings.Contains(openFnBody, "/covers/local-files") {
		t.Fatal("openCoverModal must fetch /covers/local-files")
	}

	// 2. /covers/local-files returns directory images without triggering ProposeAlbumCovers.
	lfW := httptest.NewRecorder()
	h.ServeHTTP(lfW, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/local-files?track_id=5", nil))
	if lfW.Code != http.StatusOK || b.remoteCalled != 0 {
		t.Fatalf("local-files code=%d remoteCalled=%d", lfW.Code, b.remoteCalled)
	}
	var lfResp struct {
		Files []string `json:"files"`
	}
	if err := json.Unmarshal(lfW.Body.Bytes(), &lfResp); err != nil || len(lfResp.Files) != 2 {
		t.Fatalf("unexpected local-files payload: %+v err=%v", lfResp, err)
	}

	// 3. /covers/local-file serves the image safely.
	imgW := httptest.NewRecorder()
	h.ServeHTTP(imgW, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/local-file?track_id=5&name=front.jpg", nil))
	if imgW.Code != http.StatusOK {
		t.Fatalf("local-file code=%d", imgW.Code)
	}

	// 4. Only /covers/candidates queries remote providers.
	remW := httptest.NewRecorder()
	h.ServeHTTP(remW, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/candidates?track_id=5", nil))
	if remW.Code != http.StatusOK || b.remoteCalled != 1 {
		t.Fatalf("candidates code=%d remoteCalled=%d", remW.Code, b.remoteCalled)
	}
}

func TestArtistProfileLocalAndMismatchedRGs(t *testing.T) {
	b := &batch2Backend{
		fakeWebBackend: &fakeWebBackend{},
	}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Local-only artist profile route renders cleanly without dead Remote MBZ View toggle.
	lw := httptest.NewRecorder()
	h.ServeHTTP(lw, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/local?name=Midori", nil))
	if lw.Code != http.StatusOK {
		t.Fatalf("GET /artists/local = %d", lw.Code)
	}
	if !strings.Contains(lw.Body.String(), "Match to MB") || !strings.Contains(lw.Body.String(), "Midori") || strings.Contains(lw.Body.String(), "Remote MBZ View") {
		t.Fatalf("artist_detail local view should show Match to MB without Remote MBZ View toggle")
	}

	// Mismatch detector flags unmatched and wrong-RG local albums, while ignoring unhydrated stubs.
	view := &ArtistDetailView{
		Profile: mb.ArtistProfile{
			Albums: []domain.ReleaseGroup{{MBID: "rg-official-1", Title: "Aratamemashite"}},
		},
		Albums: []DiscographyCard{{ReleaseGroup: domain.ReleaseGroup{MBID: "rg-official-1", Title: "Aratamemashite"}}},
	}
	localAlbums := []LibraryAlbumRow{
		{Title: "Aratamemashite", ReleaseMBID: ""},                                   // unmatched
		{Title: "Other Tribute", ReleaseMBID: "rel-wrong-rg"},                        // filed under different RG
		{Title: "Aratamemashite", ReleaseMBID: "rel-good-rg"},                        // valid RG
		{Title: "Stub No RG", ReleaseMBID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"},   // unhydrated empty RG stub
		{Title: "Stub Self RG", ReleaseMBID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}, // legacy self-referential stub
	}
	relToRG := map[string]string{
		"rel-wrong-rg":                         "rg-different-99",
		"rel-good-rg":                          "rg-official-1",
		"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
	}
	mismatches := app.DetectArtistMismatchedAlbums(localAlbums, view, relToRG, nil)
	if len(mismatches) != 2 {
		t.Fatalf("expected 2 mismatched/unmatched albums (ignoring unhydrated stubs), got %+v", mismatches)
	}
}
