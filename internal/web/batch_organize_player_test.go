package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubBatchOrganizeBackend struct {
	*StoreBackend
	albumAction string
	albumIDs    []int64
	trackAction string
	trackIDs    []int64
	mergeIDs    []int64
	mergeTitle  string
}

func (b *stubBatchOrganizeBackend) MergeAlbums(_ context.Context, albums []domain.AlbumRef, targetTitle, _, _ string, _ bool) (int, error) {
	b.mergeTitle = targetTitle
	ids := make([]int64, 0, len(albums))
	for _, a := range albums {
		ids = append(ids, a.TrackID)
	}
	b.mergeIDs = ids
	return len(albums) * 2, nil
}

func (b *stubBatchOrganizeBackend) BatchAlbumAction(_ context.Context, albums []domain.AlbumRef, action string) (int, error) {
	b.albumAction = action
	ids := make([]int64, 0, len(albums))
	for _, a := range albums {
		ids = append(ids, a.TrackID)
	}
	b.albumIDs = ids
	return len(albums), nil
}

func (b *stubBatchOrganizeBackend) BatchTrackAction(_ context.Context, trackIDs []int64, action string, _ BatchTrackPatch) (int, error) {
	b.trackAction = action
	b.trackIDs = trackIDs
	return len(trackIDs), nil
}

type staticTagBackend struct {
	tags map[string]tagger.AudioTags
}

func (s *staticTagBackend) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	return s.tags[path], nil
}

func (s *staticTagBackend) WriteTags(context.Context, string, tagger.TagPatch) error {
	return nil
}

func TestBatchOrganizeHandlersAndMiniPlayerHTML(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(musicDir, 0o755)
	_ = os.MkdirAll(stagingDir, 0o755)
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	be := &stubBatchOrganizeBackend{StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, guard)}
	be.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Album batch organize
	form := url.Values{
		"action":    {"organize"},
		"album_ids": {"10", "20"},
		"redirect":  {"/library?tab=albums"},
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/albums/batch", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || be.albumAction != "organize" || len(be.albumIDs) != 2 {
		t.Fatalf("album batch organize failed: code=%d action=%q ids=%v", rec.Code, be.albumAction, be.albumIDs)
	}

	// Track batch organize
	tform := url.Values{
		"action":    {"organize"},
		"track_ids": {"3", "4"},
		"redirect":  {"/library?tab=tracks"},
	}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/tracks/batch", strings.NewReader(tform.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || be.trackAction != "organize" || len(be.trackIDs) != 2 {
		t.Fatalf("track batch organize failed: code=%d action=%q ids=%v", rec.Code, be.trackAction, be.trackIDs)
	}

	// Verify persistent mini-player & Auto-Organize controls render in layout
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"/static/player.js", `data-ui-action="player-prev"`, `data-ui-action="player-next"`, `data-ui-action="play-selected-tracks"`, `data-ui-action="album-batch"`, `data-ui-action="track-batch"`, `data-batch-action="organize"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("layout missing %q", want)
		}
	}
	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/player.js", nil))
	if jsRec.Code != http.StatusOK || !strings.Contains(jsRec.Body.String(), "PLAYER_STORAGE_KEY") {
		t.Fatalf("/static/player.js missing PLAYER_STORAGE_KEY: status=%d", jsRec.Code)
	}
}

func TestOrganizePathsSelectiveMove(t *testing.T) {
	root := t.TempDir()
	src1 := filepath.Join(root, "unsorted", "a.flac")
	src2 := filepath.Join(root, "unsorted", "b.flac")
	if err := os.MkdirAll(filepath.Dir(src1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src1, []byte("flac1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("flac2"), 0o644); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{root}, nil)
	tb := &staticTagBackend{
		tags: map[string]tagger.AudioTags{
			src1: {Artist: "Boris", AlbumArtist: "Boris", Album: "Pink", Title: "Farewell", TrackNumber: 1},
			src2: {Artist: "Boris", AlbumArtist: "Boris", Album: "Pink", Title: "Pink", TrackNumber: 2},
		},
	}
	sb := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	sb.SetTagBackend(tb)
	moved, err := sb.OrganizePaths(context.Background(), []string{src1})
	if err != nil {
		t.Fatalf("OrganizePaths: %v", err)
	}
	if moved != 1 {
		t.Fatalf("expected 1 moved file, got %d", moved)
	}
	// src2 should remain untouched because only src1 was selected
	if _, err := os.Stat(src2); err != nil {
		t.Fatalf("unselected file src2 should not have moved: %v", err)
	}
	if _, err := os.Stat(src1); !os.IsNotExist(err) {
		t.Fatalf("selected file src1 should have moved")
	}
}

func TestBatchAndMergeFastValidation(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(musicDir, 0o755)
	_ = os.MkdirAll(stagingDir, 0o755)
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	be := &stubBatchOrganizeBackend{StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, guard)}
	be.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Invalid batch action fails fast with JSON 400 without calling BatchAlbumAction.
	badBatch := url.Values{"action": {"bogus_action"}, "album_ids": {"10", "20"}}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/albums/batch", strings.NewReader(badBatch.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || be.albumAction != "" {
		t.Fatalf("expected fast 400 without calling backend, got code=%d action=%q", rec.Code, be.albumAction)
	}

	// Merge with invalid MBID fails fast with JSON 400.
	badMerge := url.Values{"album_ids": {"10,20"}, "target_release_mbid": {"not-a-uuid"}}
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/merge", strings.NewReader(badMerge.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.Header.Set("Accept", "application/json")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("expected fast 400 on invalid target_release_mbid, got code=%d", rec2.Code)
	}
}

func TestOrganizePreviewSortingCapAndConfirmGuards(t *testing.T) {
	actions := make([]tagger.OrganizeAction, 0, 205)
	for i := 0; i < 203; i++ {
		actions = append(actions, tagger.OrganizeAction{Status: "unchanged", Src: "/music/u.flac", Dst: "/music/u.flac"})
	}
	actions = append(actions,
		tagger.OrganizeAction{Status: "move", Src: "/music/m.flac", Dst: "/music/m2.flac"},
		tagger.OrganizeAction{Status: "collision", Src: "/music/c.flac", Dst: "/music/m2.flac"},
	)
	rec := httptest.NewRecorder()
	writeOrganizePreviewHTMX(rec, tagger.OrganizePlan{Actions: actions}, nil)
	out := rec.Body.String()
	idxCol := strings.Index(out, "<td><span class=\"badge\">collision</span></td>")
	idxMove := strings.Index(out, "<td><span class=\"badge\">move</span></td>")
	idxUnch := strings.Index(out, "<td><span class=\"badge\">unchanged</span></td>")
	if idxCol < 0 || idxMove < 0 || idxUnch < 0 || idxCol >= idxMove || idxMove >= idxUnch {
		t.Fatalf("expected actionable rows sorted before unchanged (col=%d move=%d unch=%d)", idxCol, idxMove, idxUnch)
	}
	if !strings.Contains(out, "Hide unchanged") {
		t.Fatal("expected Hide unchanged toggle in organize preview")
	}

	srv, err := NewServer(&fakeWebBackend{}, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()
	libRec := httptest.NewRecorder()
	h.ServeHTTP(libRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library", nil))
	if !strings.Contains(libRec.Body.String(), `data-batch-action="organize" data-confirm-batch="1"`) {
		t.Fatal("expected Auto-Organize bulk buttons to require confirmation")
	}
}

func TestMultiSelectMergeAndDeleteFlashAndErrors(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(musicDir, 0o755)
	_ = os.MkdirAll(stagingDir, 0o755)
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	be := &stubBatchOrganizeBackend{StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, guard)}
	be.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})
	srv, err := NewServer(be, guard)
	if err != nil {
		t.Fatalf("NewServer err: %v", err)
	}
	h := srv.Handler()

	// Repeated album_ids hidden inputs merge properly and replace stale ?msg= query param.
	mergeForm := url.Values{
		"album_ids":    {"101", "202"},
		"target_title": {"Combined LP"},
		"redirect":     {"/library?tab=albums&msg=old+stale"},
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/merge", strings.NewReader(mergeForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("merge status = %d, want 303", rec.Code)
	}
	if len(be.mergeIDs) != 2 || be.mergeIDs[0] != 101 || be.mergeIDs[1] != 202 {
		t.Fatalf("mergeIDs = %v, want [101 202]", be.mergeIDs)
	}
	loc := rec.Header().Get("Location")
	if strings.Contains(loc, "old+stale") || !strings.Contains(loc, "msg=Merged+4+track") {
		t.Fatalf("merge redirect Location = %q, want stale msg stripped and new flash count", loc)
	}

	// Batch album delete with repeated album_ids.
	delAlb := url.Values{
		"action":    {"delete"},
		"album_ids": {"11", "22"},
		"redirect":  {"/library?tab=albums&err=old+err"},
	}
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/albums/batch", strings.NewReader(delAlb.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("album delete status = %d, want 303", rec2.Code)
	}
	if be.albumAction != "delete" || len(be.albumIDs) != 2 {
		t.Fatalf("album batch = (%q, %v), want (delete, [11 22])", be.albumAction, be.albumIDs)
	}
	loc2 := rec2.Header().Get("Location")
	if strings.Contains(loc2, "old+err") || !strings.Contains(loc2, "Batch+delete+completed+%282+updated%29") {
		t.Fatalf("album delete redirect Location = %q", loc2)
	}

	// Batch track delete with repeated track_ids.
	delTrk := url.Values{
		"action":    {"delete"},
		"track_ids": {"31", "32", "33"},
		"redirect":  {"/library?tab=tracks"},
	}
	req3 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/tracks/batch", strings.NewReader(delTrk.Encode()))
	req3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusSeeOther {
		t.Fatalf("track delete status = %d, want 303", rec3.Code)
	}
	if be.trackAction != "delete" || len(be.trackIDs) != 3 {
		t.Fatalf("track batch = (%q, %v), want (delete, [31 32 33])", be.trackAction, be.trackIDs)
	}
}
