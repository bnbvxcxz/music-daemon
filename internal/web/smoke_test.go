package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type smokeTagReader struct {
	tags map[string]tagger.AudioTags
}

func (r *smokeTagReader) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	if t, ok := r.tags[path]; ok {
		return t, nil
	}
	return tagger.AudioTags{BitrateKbps: 320, SampleRate: 44100}, nil
}

type smokeBackend struct {
	*fakeWebBackend
	libView     LibraryView
	localAlbums map[int64]ReleaseDetailView
	matchedName string
	matchedMBID string
	mergedSrc   []string
	mergedInto  string
}

func (s *smokeBackend) GetLibrary(_ context.Context, q LibraryQuery) (LibraryView, error) {
	v := s.libView
	v.Query = q
	return v, nil
}

func (s *smokeBackend) GetLocalArtistDetail(_ context.Context, name string, showRemote bool) (ArtistDetailView, error) {
	return ArtistDetailView{
		Artist:       ArtistRow{Name: name},
		Status:       "local",
		IsLocalOnly:  true,
		ShowRemoteMB: showRemote,
	}, nil
}

func (s *smokeBackend) GetLocalAlbumDetail(ctx context.Context, ref domain.AlbumRef) (ReleaseDetailView, error) {
	if v, ok := s.localAlbums[ref.TrackID]; ok {
		return v, nil
	}
	return s.fakeWebBackend.GetLocalAlbumDetail(ctx, ref)
}

func (s *smokeBackend) GetSearch(_ context.Context, q string) (SearchView, error) {
	return SearchView{
		Query:  q,
		Status: "ready",
		LocalAlbums: []LibraryAlbumRow{
			{
				FirstTrackID: 101,
				DetailURL:    "/albums/local/101",
				AlbumArtist:  "comma,local",
				Title:        "すべての夜",
				Year:         2015,
				TrackCount:   5,
			},
		},
	}, nil
}

func (s *smokeBackend) ExportInventoryCSV(context.Context) (string, error) {
	return "artist,album,title,path\n\"comma,local\",\"すべての夜\",\"彼の場合\",\"/music/comma,local/すべての夜/01 - 彼の場合.flac\"\n", nil
}

func (s *smokeBackend) ExportPlaylistM3U(context.Context, string) (string, error) {
	return "#EXTM3U\n#EXTINF:203,comma,local - 彼の場合\n/music/comma,local/すべての夜/01 - 彼の場合.flac\n", nil
}

func (s *smokeBackend) MatchLocalArtist(_ context.Context, currentName, artistMBID, _ string) error {
	s.matchedName = currentName
	s.matchedMBID = artistMBID
	return nil
}

func (s *smokeBackend) MergeArtists(_ context.Context, sourceArtists []string, targetName, _ string) (int, int, error) {
	s.mergedSrc = append([]string(nil), sourceArtists...)
	s.mergedInto = targetName
	return len(sourceArtists), 0, nil
}

func TestSmokeScannerRealisticLibraryTree(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	ostRoot := filepath.Join(root, "ost-ro")

	// Anonymized files covering real-world layout & sidecar edge cases:
	// 1. Comma-in-name unlinked local artist + CJK album/tracks
	// 2. Bilingual CJK/Latin artist with MusicBrainz IDs
	// 3. Multi-disc folder + .cue/.log/.m3u/.accurip + Artwork/
	// 4. Mixed .opus/.m4a + 2-01 disc-prefixed filename + full-width colon + .lrc/.reapeaks
	// 5. Various Artists compilation
	// 6. Read-only OST root
	files := []string{
		filepath.Join(musicRoot, "comma,local", "すべての夜", "01 - 彼の場合.flac"),
		filepath.Join(musicRoot, "comma,local", "すべての夜", "02 - カナリア.flac"),
		filepath.Join(musicRoot, "Aoi Sato", "Postcards for Nine", "01 - Water Copy.flac"),
		filepath.Join(musicRoot, "Double Feature", "2015 Album", "Disc 1", "01 - Opening.flac"),
		filepath.Join(musicRoot, "Double Feature", "2015 Album", "Disc 1", "Album [Disc 1].cue"),
		filepath.Join(musicRoot, "Double Feature", "2015 Album", "Disc 1", "Album [Disc 1].log"),
		filepath.Join(musicRoot, "Double Feature", "2015 Album", "Disc 1", "Album [Disc 1].m3u"),
		filepath.Join(musicRoot, "Double Feature", "2015 Album", "Disc 2", "01 - Finale.flac"),
		filepath.Join(musicRoot, "Double Feature", "2015 Album", "Album.accurip"),
		filepath.Join(musicRoot, "Double Feature", "2015 Album", "Artwork", "front.jpg"),
		filepath.Join(musicRoot, "Composer X", "Drifter Extras", "01 - Theme： City.opus"),
		filepath.Join(musicRoot, "Composer X", "Drifter Extras", "01 - Theme： City.lrc"),
		filepath.Join(musicRoot, "Composer X", "Drifter Extras", "08 - East #4.m4a"),
		filepath.Join(musicRoot, "Composer X", "Drifter Extras", "2-01 - Preview Build Mix.opus"),
		filepath.Join(musicRoot, "Composer X", "Drifter Extras", "2-01 - Preview Build Mix.reapeaks"),
		filepath.Join(musicRoot, "Various Artists", "In-Store Sampler", "01 - Ambient One.flac"),
		filepath.Join(ostRoot, "Game OST", "01 - Title Screen.flac"),
	}

	for _, p := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("audio-or-sidecar"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rgID := "ca95b2d5-bbbd-479a-9f4a-155fcaedd090"
	relID := "382b254e-d81e-440f-a1d6-17ef62c69e4b"
	artID := "9a197894-1a40-4650-89a2-928dcfcd1ef6"
	recID := "cfaa0ceb-db02-4495-add7-d1d40dda9685"

	reader := &smokeTagReader{
		tags: map[string]tagger.AudioTags{
			filepath.Join(musicRoot, "comma,local", "すべての夜", "01 - 彼の場合.flac"): {
				Title:       "彼の場合",
				Artist:      "comma,local",
				AlbumArtist: "comma,local",
				Album:       "すべての夜",
				Year:        2015,
				TrackNumber: 1,
				TrackTotal:  5,
				DiscNumber:  1,
				DiscTotal:   1,
				BitDepth:    16,
				SampleRate:  44100,
			},
			filepath.Join(musicRoot, "Aoi Sato", "Postcards for Nine", "01 - Water Copy.flac"): {
				Title:            "Water Copy",
				Artist:           "佐藤葵",
				Artists:          []string{"佐藤葵"},
				AlbumArtist:      "Aoi Sato",
				Album:            "Postcards for Nine",
				Date:             "1982-05",
				OriginalDate:     "1982-05",
				TrackNumber:      1,
				TrackTotal:       9,
				DiscNumber:       1,
				DiscTotal:        1,
				Genres:           []string{"Electronic"},
				ReleaseGroupMBID: rgID,
				ReleaseMBID:      relID,
				RecordingMBID:    recID,
				AlbumArtistMBIDs: []string{artID},
				BitDepth:         16,
				SampleRate:       44100,
			},
			filepath.Join(ostRoot, "Game OST", "01 - Title Screen.flac"): {
				Title:       "Title Screen",
				Artist:      "OST Composer",
				AlbumArtist: "OST Composer",
				Album:       "Game OST",
				TrackNumber: 1,
				DiscNumber:  1,
				BitDepth:    24,
				SampleRate:  48000,
			},
		},
	}

	sc := scanner.New(scanner.RootConfig{
		WritableRoots: []string{musicRoot},
		ReadOnlyRoots: []string{ostRoot},
	}, reader)

	res, err := sc.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if len(res.Errors) > 0 {
		t.Fatalf("unexpected scan errors: %+v", res.Errors)
	}

	// Exactly 10 audio files (7 sidecars/covers must be skipped).
	if len(res.Tracks) != 10 {
		t.Fatalf("scanned tracks = %d, want 10", len(res.Tracks))
	}

	byBase := make(map[string]scanner.ScannedTrack, len(res.Tracks))
	for _, tr := range res.Tracks {
		byBase[filepath.Base(tr.Path)] = tr
	}

	localTr, ok := byBase["01 - 彼の場合.flac"]
	if !ok || localTr.ReleaseMBID != "" || localTr.AlbumArtist != "comma,local" || localTr.ReadOnly {
		t.Fatalf("unexpected local track: %+v", localTr)
	}

	disc2Tr, ok := byBase["01 - Finale.flac"]
	if !ok || disc2Tr.DiscNumber != 2 || disc2Tr.TrackNumber != 1 {
		t.Fatalf("unexpected Disc 2 track: %+v", disc2Tr)
	}

	opusDiscPrefix, ok := byBase["2-01 - Preview Build Mix.opus"]
	if !ok || opusDiscPrefix.DiscNumber != 2 || opusDiscPrefix.TrackNumber != 1 {
		t.Fatalf("unexpected 2-01 opus track: %+v", opusDiscPrefix)
	}

	ostTr, ok := byBase["01 - Title Screen.flac"]
	if !ok || !ostTr.ReadOnly {
		t.Fatalf("expected OST track ReadOnly=true, got %+v", ostTr)
	}
}

func TestSmokeHTTPAllCoreRoutesAndEdgeCases(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	ostRoot := filepath.Join(root, "ost-ro")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ostRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	roDup := filepath.Join(ostRoot, "ost-theme.flac")
	rwDup := filepath.Join(musicRoot, "ost-theme.mp3")
	for _, p := range []string{roDup, rwDup} {
		if err := os.WriteFile(p, []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	guard := tagger.NewPathGuard([]string{musicRoot}, []string{ostRoot})
	rgID := "11111111-1111-4111-8111-111111111111"
	relID := "22222222-2222-4222-8222-222222222222"
	artID := "33333333-3333-4333-8333-333333333333"

	fb := &fakeWebBackend{
		artists: []ArtistRow{
			{MBID: artID, Name: "Aoi Sato", Monitored: true, Rule: DefaultMonitoringRule()},
		},
		dups: []scanner.DuplicateGroup{
			{
				Key:  "rec:ost-smoke",
				Keep: scanner.ScannedTrack{Path: roDup, TrackTitle: "Title Screen", ReadOnly: true},
				Duplicates: []scanner.DuplicateCopy{
					{Track: scanner.ScannedTrack{Path: rwDup, TrackTitle: "Title Screen"}, Removable: true},
				},
			},
		},
		guard: guard,
	}

	sb := &smokeBackend{
		fakeWebBackend: fb,
		libView: LibraryView{
			AlbumCount:  3,
			ArtistCount: 3,
			TrackCount:  15,
			GenreCount:  2,
			ReadOnlyCnt: 1,
			WritableCnt: 14,
			Albums: []LibraryAlbumRow{
				{
					FirstTrackID: 101,
					DetailURL:    "/albums/local/101",
					AlbumArtist:  "comma,local",
					Title:        "すべての夜",
					Year:         2015,
					TrackCount:   5,
					DiscCount:    1,
					Quality:      "FLAC 16/44.1",
				},
				{
					ReleaseMBID:      relID,
					ReleaseGroupMBID: rgID,
					FirstTrackID:     106,
					DetailURL:        "/release-groups/mbz/" + rgID + "?release=" + relID,
					AlbumArtist:      "Aoi Sato",
					ArtistMBID:       artID,
					Title:            "Postcards for Nine",
					Year:             1982,
					TrackCount:       9,
					DiscCount:        1,
					Quality:          "FLAC 16/44.1",
				},
			},
			Artists: []LibraryArtistRow{
				{Name: "comma,local", AlbumCount: 1, TrackCount: 5},
				{Name: "Aoi Sato", MBID: artID, AlbumCount: 1, TrackCount: 9},
				{Name: "Various Artists", AlbumCount: 1, TrackCount: 1},
			},
			Tracks: []LibraryTrackRow{
				{
					TrackRow: TrackRow{
						ID:           101,
						Path:         filepath.Join(musicRoot, "comma,local", "すべての夜", "01 - 彼の場合.flac"),
						DiscNumber:   1,
						TrackNumber:  1,
						Title:        "彼の場合",
						AlbumTitle:   "すべての夜",
						ArtistCredit: "comma,local",
						DurationMS:   203000,
						QualityLabel: "FLAC",
						Owned:        true,
					},
					AlbumArtist: "comma,local",
					AlbumTitle:  "すべての夜",
					Year:        2015,
				},
			},
			Genres: []LibraryGenreRow{
				{Name: "Electronic", AlbumCount: 1, TrackCount: 9},
			},
		},
		localAlbums: map[int64]ReleaseDetailView{
			101: {
				Release: domain.Release{
					Title:        "すべての夜",
					ArtistCredit: "comma,local",
					ReleaseDate:  "2015",
				},
				LocalAlbum:   true,
				FirstTrackID: 101,
				HasWritable:  true,
				CoverURL:     "/covers/track/101",
				Tracks: []TrackRow{
					{ID: 101, DiscNumber: 1, TrackNumber: 1, Title: "彼の場合", ArtistCredit: "comma,local", DurationMS: 203000, Owned: true},
					{ID: 102, DiscNumber: 1, TrackNumber: 2, Title: "カナリア", ArtistCredit: "comma,local", DurationMS: 236000, Owned: true},
				},
			},
		},
	}

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	getRoutes := []struct {
		path    string
		wantSub string
	}{
		{"/healthz", "ok"},
		{"/", ""},
		{"/library?tab=albums", "comma,local"},
		{"/library?tab=tracks", "彼の場合"},
		{"/library?tab=artists", "Aoi Sato"},
		{"/library?tab=genres", "Electronic"},
		{"/artists", "Aoi Sato"},
		{"/artists/calendar", ""},
		{"/artists/local?name=" + url.QueryEscape("comma,local"), "comma,local"},
		{"/artists/mbz/" + artID, "Tracked Artist"},
		{"/albums/local/101", "すべての夜"},
		{"/release-groups/mbz/" + rgID + "?release=" + relID, "Test Album"},
		{"/search?scope=unified&q=comma", "すべての夜"},
		{"/activity", ""},
		{"/queue", ""},
		{"/review", ""},
		{"/review?tab=quarantine", ""},
		{"/review?tab=cleanup", "Title Screen"},
		{"/health", ""},
		{"/library?tab=overview", ""},
		{"/logs?tab=audit", ""},
		{"/settings", ""},
		{"/import", ""},
		{"/logs", ""},
		{"/export/library.csv", "comma,local"},
		{"/export/playlist.m3u", "#EXTM3U"},
	}

	for _, tc := range getRoutes {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", tc.path, rec.Code)
		}
		if tc.wantSub != "" && !strings.Contains(rec.Body.String(), tc.wantSub) {
			t.Fatalf("GET %s body missing %q", tc.path, tc.wantSub)
		}
	}

	// Legacy /quarantine redirects to /review?tab=quarantine.
	qRec := httptest.NewRecorder()
	h.ServeHTTP(qRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/quarantine", nil))
	if qRec.Code != http.StatusSeeOther || qRec.Header().Get("Location") != "/review?tab=quarantine" {
		t.Fatalf("GET /quarantine = (%d, %q), want (303, /review?tab=quarantine)", qRec.Code, qRec.Header().Get("Location"))
	}

	// Gzip compression check on HTML library response.
	gzReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=albums", nil)
	gzReq.Header.Set("Accept-Encoding", "gzip")
	gzRec := httptest.NewRecorder()
	h.ServeHTTP(gzRec, gzReq)
	if gzRec.Code != http.StatusOK || gzRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip GET /library = %d encoding=%q", gzRec.Code, gzRec.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(gzRec.Body)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	unzipped, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	if !strings.Contains(string(unzipped), "すべての夜") {
		t.Fatalf("gzipped /library body missing expected album title")
	}

	// Static ETag -> 304 Not Modified.
	stReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil)
	stRec := httptest.NewRecorder()
	h.ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK || stRec.Header().Get("ETag") == "" {
		t.Fatalf("GET /static/core.js = %d etag=%q", stRec.Code, stRec.Header().Get("ETag"))
	}
	stReq304 := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil)
	stReq304.Header.Set("If-None-Match", stRec.Header().Get("ETag"))
	stRec304 := httptest.NewRecorder()
	h.ServeHTTP(stRec304, stReq304)
	if stRec304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET /static/core.js = %d, want 304", stRec304.Code)
	}

	// Local artist match & merge endpoints (Phase 7).
	matchForm := url.Values{
		"current_name":   {"comma,local"},
		"artist_mbid":    {artID},
		"canonical_name": {"comma,local"},
	}
	matchReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/artists/local/match", strings.NewReader(matchForm.Encode()))
	matchReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	matchRec := httptest.NewRecorder()
	h.ServeHTTP(matchRec, matchReq)
	if matchRec.Code != http.StatusSeeOther || sb.matchedMBID != artID {
		t.Fatalf("POST /artists/local/match = %d matched=%q", matchRec.Code, sb.matchedMBID)
	}

	mergeForm := url.Values{
		"source_artists": {"Aoi Sato (alias)", "佐藤葵"},
		"target_name":    {"Aoi Sato"},
		"target_mbid":    {artID},
	}
	mergeReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/artists/merge", strings.NewReader(mergeForm.Encode()))
	mergeReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mergeRec := httptest.NewRecorder()
	h.ServeHTTP(mergeRec, mergeReq)
	if mergeRec.Code != http.StatusSeeOther || sb.mergedInto != "Aoi Sato" || len(sb.mergedSrc) != 2 {
		t.Fatalf("POST /artists/merge = %d mergedInto=%q sources=%v", mergeRec.Code, sb.mergedInto, sb.mergedSrc)
	}

	// Phase 6 2 MiB body cap on non-upload POST.
	oversized := bytes.Repeat([]byte("a"), (2<<20)+1024)
	capReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/paths", bytes.NewReader(oversized))
	capReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	capRec := httptest.NewRecorder()
	h.ServeHTTP(capRec, capReq)
	if capRec.Code != http.StatusBadRequest && capRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST /settings/paths = %d, want 400 or 413", capRec.Code)
	}

	// PathGuard blocks deleting a file in the read-only OST root.
	delForm := url.Values{"path": {roDup}}
	delReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/duplicates/delete", strings.NewReader(delForm.Encode()))
	delReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusForbidden {
		t.Fatalf("POST /duplicates/delete on read-only OST = %d, want 403", delRec.Code)
	}
}
