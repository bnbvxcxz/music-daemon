package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type stubPlaylistBackend struct {
	*StoreBackend
	gotName   string
	gotTracks []int64
	gotAlbums []int64
}

func (b *stubPlaylistBackend) PushPlaylistToNavidrome(_ context.Context, name string, trackIDs, albumIDs []int64) (int, error) {
	b.gotName = name
	b.gotTracks = trackIDs
	b.gotAlbums = albumIDs
	return len(trackIDs) + len(albumIDs), nil
}

func TestHandlePushNavidromePlaylist(t *testing.T) {
	be := &stubPlaylistBackend{StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, nil)}
	srv, err := NewServer(be, nil)
	if err != nil {
		t.Fatal(err)
	}

	form := url.Values{
		"name":      {"My Mix"},
		"track_ids": {"1, 2, 3"},
		"redirect":  {"/library"},
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/library/push-playlist", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /library/push-playlist status = %d", rec.Code)
	}
	if be.gotName != "My Mix" || len(be.gotTracks) != 3 {
		t.Fatalf("unexpected push args: name=%q tracks=%v", be.gotName, be.gotTracks)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "Pushed+3+track") {
		t.Fatalf("unexpected redirect: %q", loc)
	}
}
