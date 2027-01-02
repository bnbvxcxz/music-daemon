package web

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type canonicalArtistTestBackend struct {
	*fakeWebBackend
	localDetails map[string]ArtistDetailView
	artistDetail ArtistDetailView
	libView      app.LibraryView
	homeView     app.HomeView
	searchView   app.SearchView
	releaseView  app.ReleaseDetailView
}

func (b *canonicalArtistTestBackend) GetLocalArtistDetail(_ context.Context, name string, triggerRemote bool) (ArtistDetailView, error) {
	if triggerRemote {
		panic("GetLocalArtistDetail must not trigger remote MB lookup on GET /artists/local")
	}
	if d, ok := b.localDetails[name]; ok {
		return d, nil
	}
	return ArtistDetailView{
		Artist:      ArtistRow{Name: name},
		Status:      "local",
		IsLocalOnly: true,
	}, nil
}

func (b *canonicalArtistTestBackend) GetArtistDetail(_ context.Context, mbid string) (ArtistDetailView, error) {
	d := b.artistDetail
	if d.Artist.MBID == "" {
		d.Artist.MBID = mbid
	}
	return d, nil
}

func (b *canonicalArtistTestBackend) GetLibrary(_ context.Context, q app.LibraryQuery) (app.LibraryView, error) {
	v := b.libView
	v.Query = q
	return v, nil
}

func (b *canonicalArtistTestBackend) GetHome(_ context.Context) (app.HomeView, error) {
	return b.homeView, nil
}

func (b *canonicalArtistTestBackend) GetSearch(_ context.Context, q string) (app.SearchView, error) {
	v := b.searchView
	v.Query = q
	return v, nil
}

func (b *canonicalArtistTestBackend) GetLocalAlbumDetail(_ context.Context, _ domain.AlbumRef) (app.ReleaseDetailView, error) {
	return b.releaseView, nil
}

func (b *canonicalArtistTestBackend) MatchLocalArtist(_ context.Context, _, _, _ string) error {
	return nil
}

func (b *canonicalArtistTestBackend) UnmatchLocalArtist(_ context.Context, _ string) error {
	return nil
}

func (b *canonicalArtistTestBackend) MergeArtists(_ context.Context, _ []string, _, _ string) (int, int, error) {
	return 2, 0, nil
}

func (b *canonicalArtistTestBackend) SaveArtistCover(_ context.Context, _, _ string, _ []byte, _ string) error {
	return nil
}

func (b *canonicalArtistTestBackend) RefreshArtistDetail(_ context.Context, _ string) error {
	return nil
}

func (b *canonicalArtistTestBackend) UpdateArtistRuleAssignment(_ context.Context, _ string, _ domain.ArtistRuleAssignment) error {
	return nil
}

func (b *canonicalArtistTestBackend) ToggleArtist(_ context.Context, _ string) error {
	return nil
}

func (b *canonicalArtistTestBackend) TriggerArtistCheck(_ context.Context, _ string) error {
	return nil
}

func TestCanonicalArtistURL(t *testing.T) {
	const mbid = "11111111-1111-4111-8111-111111111111"
	cases := []struct {
		mbid string
		name string
		want string
	}{
		{mbid, "Perfume", "/artists/mbz/" + mbid},
		{strings.ToUpper(mbid), "Perfume", "/artists/mbz/" + mbid},
		{"not-a-mbid", "Midori", "/artists/local?name=Midori"},
		{"", "Two Words", "/artists/local?name=Two+Words"},
		{"", "", "/library?tab=artists"},
	}
	for _, tc := range cases {
		if got := canonicalArtistURL(tc.mbid, tc.name); got != tc.want {
			t.Errorf("canonicalArtistURL(%q, %q) = %q, want %q", tc.mbid, tc.name, got, tc.want)
		}
	}
}

func TestCanonicalArtistRedirects(t *testing.T) {
	const mbid = "44444444-4444-4444-8444-444444444444"
	tmp := t.TempDir()
	guard := tagger.NewPathGuard([]string{tmp}, nil)
	b := &canonicalArtistTestBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		localDetails: map[string]ArtistDetailView{
			"Perfume": {
				Artist:           ArtistRow{Name: "Perfume"},
				RemoteArtistMBID: mbid,
				IsLocalOnly:      true,
			},
			"Midori": {
				Artist:      ArtistRow{Name: "Midori"},
				Status:      "local",
				IsLocalOnly: true,
			},
		},
	}
	srv, err := NewServer(b, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. GET /artists/local?name=Perfume redirects to /artists/mbz/{mbid}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/local?name=Perfume", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/artists/mbz/"+mbid {
		t.Fatalf("GET /artists/local matched = %d loc=%q, want 303 /artists/mbz/%s", rec.Code, rec.Header().Get("Location"), mbid)
	}

	// Preserves ?tab=discography
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/local?name=Perfume&tab=discography", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/artists/mbz/"+mbid+"?tab=discography" {
		t.Fatalf("GET /artists/local matched+tab = %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Unmatched local artist stays 200 on /artists/local
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/local?name=Midori", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /artists/local unmatched = %d, want 200", rec.Code)
	}

	// 2. POST mutation redirects land on canonicalArtistURL
	postForm := func(path string, vals url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(vals.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// match -> /artists/mbz/{mbid}
	r := postForm("/artists/local/match", url.Values{"current_name": {"Midori"}, "artist_mbid": {mbid}})
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/artists/mbz/"+mbid) {
		t.Fatalf("POST /artists/local/match = %d loc=%q", r.Code, r.Header().Get("Location"))
	}
	// unmatch -> /artists/local?name=Midori
	r = postForm("/artists/local/match", url.Values{"current_name": {"Midori"}, "remove_match": {"1"}})
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/artists/local?name=Midori") {
		t.Fatalf("POST /artists/local/match unmatch = %d loc=%q", r.Code, r.Header().Get("Location"))
	}
	// merge matched -> /artists/mbz/{mbid}
	r = postForm("/artists/merge", url.Values{"source_artists": {"A"}, "target_name": {"Perfume"}, "target_mbid": {mbid}})
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/artists/mbz/"+mbid) {
		t.Fatalf("POST /artists/merge matched = %d loc=%q", r.Code, r.Header().Get("Location"))
	}
	// merge unmatched -> /artists/local?name=Midori
	r = postForm("/artists/merge", url.Values{"source_artists": {"A"}, "target_name": {"Midori"}})
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/artists/local?name=Midori") {
		t.Fatalf("POST /artists/merge unmatched = %d loc=%q", r.Code, r.Header().Get("Location"))
	}

	// mbz mutations: monitoring, toggle, refresh, check
	for _, action := range []string{"monitoring", "toggle", "refresh", "check"} {
		r = postForm("/artists/mbz/"+mbid+"/"+action, url.Values{"rule_mode": {"default"}})
		if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/artists/mbz/"+mbid) {
			t.Fatalf("POST /artists/mbz/{mbid}/%s = %d loc=%q", action, r.Code, r.Header().Get("Location"))
		}
	}

	// cover upload matched vs unmatched
	uploadCover := func(path, artistName string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("artist_name", artistName)
		fw, _ := mw.CreateFormFile("cover_file", "cover.png")
		// minimal 1x1 PNG header
		_, _ = fw.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde"))
		_ = mw.Close()
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}
	r = uploadCover("/artists/mbz/"+mbid+"/cover", "Perfume")
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/artists/mbz/"+mbid) {
		t.Fatalf("POST /artists/mbz/{mbid}/cover = %d loc=%q", r.Code, r.Header().Get("Location"))
	}
	r = uploadCover("/artists/local/cover", "Midori")
	if r.Code != http.StatusSeeOther || !strings.HasPrefix(r.Header().Get("Location"), "/artists/local?name=Midori") {
		t.Fatalf("POST /artists/local/cover = %d loc=%q", r.Code, r.Header().Get("Location"))
	}
}

func TestUnifiedArtistHeaderTabsAndLinks(t *testing.T) {
	const matchedMBID = "55555555-5555-4555-8555-555555555555"
	b := &canonicalArtistTestBackend{
		fakeWebBackend: &fakeWebBackend{},
		localDetails: map[string]ArtistDetailView{
			"Midori": {
				Artist:      ArtistRow{Name: "Midori"},
				Status:      "local",
				IsLocalOnly: true,
				LocalAlbums: []LibraryAlbumRow{{Title: "Local LP", AlbumArtist: "Midori", FirstTrackID: 1, DetailURL: "/albums/local/1", TrackCount: 8, Quality: "FLAC"}},
				TrackCount:  8,
			},
		},
		artistDetail: ArtistDetailView{
			Artist:        ArtistRow{MBID: matchedMBID, Name: "Perfume", Monitored: true},
			ArtistTracked: true,
			Status:        "loading",
			LocalAlbums:   []LibraryAlbumRow{{Title: "GAME", AlbumArtist: "Perfume", FirstTrackID: 10, DetailURL: "/albums/local/10", TrackCount: 12, Quality: "FLAC"}},
			TrackCount:    12,
		},
		libView: app.LibraryView{
			Artists: []app.LibraryArtistRow{
				{Name: "Perfume", MBID: matchedMBID, AlbumCount: 1, TrackCount: 12},
				{Name: "Midori", MBID: "", AlbumCount: 1, TrackCount: 8},
			},
			Albums: []LibraryAlbumRow{
				{Title: "GAME", AlbumArtist: "Perfume", ArtistMBID: matchedMBID, FirstTrackID: 10, DetailURL: "/albums/local/10"},
				{Title: "Local LP", AlbumArtist: "Midori", ArtistMBID: "", FirstTrackID: 1, DetailURL: "/albums/local/1"},
			},
			Tracks: []app.LibraryTrackRow{
				{TrackRow: TrackRow{ID: 10, Title: "Polyrhythm", ArtistCredit: "Perfume"}, AlbumArtist: "Perfume", ArtistMBID: matchedMBID, AlbumTitle: "GAME"},
				{TrackRow: TrackRow{ID: 1, Title: "Yukiko", ArtistCredit: "Midori"}, AlbumArtist: "Midori", ArtistMBID: "", AlbumTitle: "Local LP"},
			},
		},
		homeView: app.HomeView{
			RecentAlbums: []LibraryAlbumRow{
				{Title: "GAME", AlbumArtist: "Perfume", ArtistMBID: matchedMBID, FirstTrackID: 10, DetailURL: "/albums/local/10"},
			},
		},
		searchView: app.SearchView{
			Status: "ready",
			LocalAlbums: []LibraryAlbumRow{
				{Title: "GAME", AlbumArtist: "Perfume", ArtistMBID: matchedMBID, FirstTrackID: 10, DetailURL: "/albums/local/10"},
			},
		},
		releaseView: app.ReleaseDetailView{
			LocalAlbum:   true,
			FirstTrackID: 10,
			Release: domain.Release{
				Title:        "GAME",
				ArtistCredit: "Perfume",
				ArtistMBIDs:  []string{matchedMBID},
			},
			Tracks: []TrackRow{
				{ID: 10, DiscNumber: 1, TrackNumber: 1, Title: "Polyrhythm", ArtistCredit: "Perfume", Owned: true},
				{ID: 11, DiscNumber: 1, TrackNumber: 2, Title: "Edge", ArtistCredit: "Perfume feat. Guest", Owned: true},
			},
		},
	}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. Matched artist with local albums defaults to In Library tab, no blocking discography hx-get
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+matchedMBID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET matched artist = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Unmonitor", "Match / Rematch MB", "Merge Artists", "Change Artwork", "In Library (1)", "Discography", "GAME"} {
		if !strings.Contains(body, want) {
			t.Errorf("matched artist page missing %q", want)
		}
	}
	for _, forbid := range []string{"Remote MBZ View", "Local Artist Profile", "MBZ View", `/artists/mbz/` + matchedMBID + `/discography`} {
		if strings.Contains(body, forbid) {
			t.Errorf("matched artist default In Library tab should not contain %q", forbid)
		}
	}

	// 2. Matched artist with ZERO local albums defaults to Discography tab
	b.artistDetail.LocalAlbums = nil
	b.artistDetail.TrackCount = 0
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+matchedMBID, nil))
	body = rec.Body.String()
	if !strings.Contains(body, `/artists/mbz/`+matchedMBID+`/discography`) {
		t.Errorf("zero-local-album matched artist should default to Discography tab and lazy-load discography")
	}

	// 3. Unmatched artist renders unified header minus MB-only actions and no Remote MBZ View button
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/local?name=Midori", nil))
	body = rec.Body.String()
	for _, want := range []string{"Match to MB", "Merge Artists", "Change Artwork", "Local LP"} {
		if !strings.Contains(body, want) {
			t.Errorf("unmatched artist page missing %q", want)
		}
	}
	for _, forbid := range []string{"Remote MBZ View", "MBZ View", "Unmonitor", "Refresh Discography"} {
		if strings.Contains(body, forbid) {
			t.Errorf("unmatched artist page should not contain %q", forbid)
		}
	}

	// 4. Library tabs (artists, albums, tracks): matched -> /artists/mbz/{mbid}, unmatched -> /artists/local?name=...
	for _, tab := range []string{"artists", "albums", "tracks"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab="+tab, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /library?tab=%s = %d", tab, rec.Code)
		}
		libBody := rec.Body.String()
		if !strings.Contains(libBody, `href="/artists/mbz/`+matchedMBID+`"`) {
			t.Errorf("library?tab=%s missing canonical MBZ link for matched artist", tab)
		}
		if strings.Contains(libBody, `href="/artists/local?name=Perfume"`) {
			t.Errorf("library?tab=%s must not link matched artist Perfume to /artists/local", tab)
		}
		if !strings.Contains(libBody, `href="/artists/local?name=Midori"`) {
			t.Errorf("library?tab=%s missing local link for unmatched artist Midori", tab)
		}
	}

	// 5. Home, local search, and local release_detail link matched artists directly to /artists/mbz/{mbid}
	for _, tc := range []struct {
		name string
		path string
	}{
		{"home", "/"},
		{"search_local", "/search?scope=local&q=Perfume"},
		{"release_detail_local", "/albums/local/10"},
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", tc.path, rec.Code)
		}
		pageBody := rec.Body.String()
		if !strings.Contains(pageBody, `href="/artists/mbz/`+matchedMBID+`"`) {
			t.Errorf("%s (%s) missing canonical MBZ link for matched artist", tc.name, tc.path)
		}
		if strings.Contains(pageBody, `href="/artists/local?name=Perfume"`) {
			t.Errorf("%s (%s) must not link matched artist Perfume to /artists/local", tc.name, tc.path)
		}
	}
}

type roCanonicalArtistBackend struct{ *canonicalArtistTestBackend }

func (roCanonicalArtistBackend) RootsWritableStatus(context.Context) (bool, string) {
	return false, "no writable roots"
}

func TestArtistDetailAutoMatchDisabledInReadOnlyMode(t *testing.T) {
	const matchedMBID = "55555555-5555-4555-8555-555555555555"
	roGuard := tagger.NewPathGuard(nil, nil)
	b := roCanonicalArtistBackend{
		canonicalArtistTestBackend: &canonicalArtistTestBackend{
			fakeWebBackend: &fakeWebBackend{guard: roGuard},
			artistDetail: ArtistDetailView{
				Artist:     ArtistRow{MBID: matchedMBID, Name: "Perfume"},
				TrackCount: 10,
				MismatchedAlbums: []app.ArtistMismatchedAlbum{
					{
						Album:      app.LibraryAlbumRow{Title: "GAME", FirstTrackID: 42, DetailURL: "/albums/local/42"},
						Reason:     "wrong release group",
						ExpectedRG: "66666666-6666-4666-8666-666666666666",
					},
				},
			},
		},
	}
	srv, err := NewServer(b, roGuard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+matchedMBID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /artists/mbz/%s = %d", matchedMBID, rec.Code)
	}
	body := rec.Body.String()
	want := `<button type="submit" class="btn" disabled title="Configure writable roots first">Auto Match</button>`
	if !strings.Contains(body, want) {
		idx := strings.Index(body, "Auto Match")
		snippet := ""
		if idx >= 0 {
			start := idx - 120
			if start < 0 {
				start = 0
			}
			end := idx + 40
			if end > len(body) {
				end = len(body)
			}
			snippet = body[start:end]
		}
		t.Fatalf("expected disabled Auto Match button when RootsReadOnlyMode is true; want %q, got snippet: %q", want, snippet)
	}
	if !strings.Contains(body, `data-ui-action="pick-release-mbid"`) || !strings.Contains(body, `data-action="/albums/local/42/match"`) {
		t.Fatalf("expected mismatched album row to expose inline album match trigger")
	}
}

func TestArtistMismatchedDedupAndCollapsibleAndNoLiteralLoadingPill(t *testing.T) {
	const (
		artistMBID = "55555555-5555-4555-8555-555555555555"
		rgExp1     = "11111111-1111-4111-8111-111111111111"
		rgExp2     = "22222222-2222-4222-8222-222222222222"
		rgWrong    = "99999999-9999-4999-8999-999999999999"
		relComp1   = "aaaa1111-1111-4111-8111-111111111111"
	)
	view := &ArtistDetailView{
		Compilations: []app.DiscographyCard{
			{ReleaseGroup: domain.ReleaseGroup{MBID: rgExp1, Title: "Bladee Comp 1"}},
			{ReleaseGroup: domain.ReleaseGroup{MBID: rgExp2, Title: "Bladee Comp 2"}},
		},
	}
	localAlbums := []app.LibraryAlbumRow{
		{Title: "Bladee Comp 1", ReleaseMBID: relComp1, FirstTrackID: 1, DetailURL: "/albums/local/1"},
		{Title: "Bladee Comp 1", ReleaseMBID: relComp1, FirstTrackID: 2, DetailURL: "/albums/local/2"},
		{Title: "Bladee Comp 2", ReleaseMBID: "", FirstTrackID: 3, DetailURL: "/albums/local/3"},
		{Title: "Bladee Comp 2", ReleaseMBID: "", FirstTrackID: 4, DetailURL: "/albums/local/4"},
	}
	relToRG := map[string]string{relComp1: rgWrong}
	mismatches := app.DetectArtistMismatchedAlbums(localAlbums, view, relToRG, nil)
	if len(mismatches) != 2 {
		t.Fatalf("expected 2 deduplicated mismatched albums, got %d: %+v", len(mismatches), mismatches)
	}

	roGuard := tagger.NewPathGuard(nil, nil)
	b := &canonicalArtistTestBackend{
		fakeWebBackend: &fakeWebBackend{guard: roGuard},
		artistDetail: ArtistDetailView{
			Artist:           ArtistRow{MBID: artistMBID, Name: "Bladee"},
			Status:           "loading",
			TrackCount:       10,
			MismatchedAlbums: mismatches,
		},
	}
	srv, err := NewServer(b, roGuard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Library tab must not show literal "loading" pill next to avatar.
	recLib := httptest.NewRecorder()
	h.ServeHTTP(recLib, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+artistMBID+"?tab=library", nil))
	if recLib.Code != http.StatusOK {
		t.Fatalf("GET library tab = %d", recLib.Code)
	}
	if strings.Contains(recLib.Body.String(), `<span class="badge">loading</span>`) {
		t.Fatalf("artist header rendered literal loading badge on library tab")
	}

	// Discography tab renders Mismatched / Alternate Release Groups collapsed by default.
	recDisc := httptest.NewRecorder()
	h.ServeHTTP(recDisc, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+artistMBID+"?tab=discography", nil))
	if recDisc.Code != http.StatusOK {
		t.Fatalf("GET discography tab = %d", recDisc.Code)
	}
	body := recDisc.Body.String()
	if !strings.Contains(body, `class="drawer card artist-mismatched-drawer"`) {
		t.Fatalf("expected collapsible mismatched drawer on discography tab")
	}
	if strings.Contains(body, `class="drawer card artist-mismatched-drawer" open`) {
		t.Fatalf("expected mismatched drawer to be collapsed by default")
	}
	if !strings.Contains(body, `Mismatched / Alternate Release Groups (2)`) {
		t.Fatalf("expected deduplicated count (2) in mismatched drawer summary")
	}
	if strings.Contains(body, `<span class="badge">loading</span>`) {
		t.Fatalf("artist header rendered literal loading badge on discography tab")
	}
}

func TestArtistDeleteTwoStepModalAndRejectUnconfirmedPost(t *testing.T) {
	const artistMBID = "77777777-7777-4777-8777-777777777777"
	b := &canonicalArtistTestBackend{
		fakeWebBackend: &fakeWebBackend{},
		artistDetail: ArtistDetailView{
			Artist:         ArtistRow{MBID: artistMBID, Name: "Bladee", Monitored: true},
			ArtistTracked:  true,
			TrackCount:     12,
			TotalSizeBytes: 5 * 1024 * 1024,
			LocalAlbums: []app.LibraryAlbumRow{
				{Title: "Eversince", FirstTrackID: 1, DetailURL: "/albums/local/1"},
				{Title: "Red Light", FirstTrackID: 2, DetailURL: "/albums/local/2"},
			},
		},
	}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+artistMBID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET artist detail = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`data-ui-action="open-delete-artist-modal"`,
		`id="delete-artist-modal"`,
		`id="delete-artist-step-1"`,
		`id="delete-artist-step-2"`,
		`data-ui-action="delete-artist-step-2"`,
		`name="confirm_delete" value="1"`,
		`name="confirm_step" value="2"`,
		`Yes, Delete Artist &amp; 2 Albums`,
		`5.0 MiB`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("artist detail missing %q in 2-step delete modal", want)
		}
	}

	// Unconfirmed POST must return 400.
	badRec := httptest.NewRecorder()
	badReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/artists/mbz/"+artistMBID+"/delete", strings.NewReader("redirect=/artists"))
	badReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed POST delete = %d, want 400", badRec.Code)
	}
}
