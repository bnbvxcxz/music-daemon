package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type discographyDetailBackend struct {
	fakeWebBackend
	detail ArtistDetailView
}

func (b *discographyDetailBackend) GetArtistDetail(context.Context, string) (ArtistDetailView, error) {
	return b.detail, nil
}

func TestArtistDiscographyShowsCollabCreditAndTypedSections(t *testing.T) {
	const madlibID = "22222222-2222-4222-8222-222222222222"
	be := &discographyDetailBackend{
		detail: ArtistDetailView{
			Status: "ready",
			Artist: ArtistRow{MBID: madlibID, Name: "Madlib"},
			Profile: mb.ArtistProfile{
				MBID: madlibID,
				Name: "Madlib",
			},
			Albums: []DiscographyCard{
				{
					ReleaseGroup: domain.ReleaseGroup{
						MBID:         "10000000-0000-4000-8000-000000000001",
						Title:        "Piñata",
						PrimaryType:  "Album",
						ArtistCredit: "Freddie Gibbs & Madlib",
					},
					StatusLabel: "Not Downloaded",
				},
			},
			SinglesEPs: []DiscographyCard{
				{
					ReleaseGroup: domain.ReleaseGroup{
						MBID:         "10000000-0000-4000-8000-000000000002",
						Title:        "Thuggin'",
						PrimaryType:  "EP",
						ArtistCredit: "Freddie Gibbs & Madlib",
					},
					StatusLabel: "Not Downloaded",
				},
				{
					ReleaseGroup: domain.ReleaseGroup{
						MBID:         "10000000-0000-4000-8000-000000000003",
						Title:        "Shame",
						PrimaryType:  "Single",
						ArtistCredit: "MED, Blu & Madlib",
					},
					StatusLabel: "Not Downloaded",
				},
			},
			Compilations: []DiscographyCard{
				{
					ReleaseGroup: domain.ReleaseGroup{
						MBID:           "10000000-0000-4000-8000-000000000004",
						Title:          "Movie OST",
						PrimaryType:    "Album",
						SecondaryTypes: []string{"Soundtrack"},
						ArtistCredit:   "Madlib",
					},
					StatusLabel: "Not Downloaded",
				},
				{
					ReleaseGroup: domain.ReleaseGroup{
						MBID:           "10000000-0000-4000-8000-000000000005",
						Title:          "Medicine Show",
						PrimaryType:    "Album",
						SecondaryTypes: []string{"Compilation"},
						ArtistCredit:   "Madlib",
					},
					StatusLabel: "Not Downloaded",
				},
				{
					ReleaseGroup: domain.ReleaseGroup{
						MBID:           "10000000-0000-4000-8000-000000000006",
						Title:          "Beat Tape Remixes",
						PrimaryType:    "Album",
						SecondaryTypes: []string{"Remix"},
						ArtistCredit:   "Madlib",
					},
					StatusLabel: "Not Downloaded",
				},
			},
			LiveBootlegs: []DiscographyCard{
				{
					ReleaseGroup: domain.ReleaseGroup{
						MBID:           "10000000-0000-4000-8000-000000000007",
						Title:          "Live at Blue Note",
						PrimaryType:    "Album",
						SecondaryTypes: []string{"Live"},
						ArtistCredit:   "Madlib",
					},
					StatusLabel: "Not Downloaded",
				},
			},
			LocalAlbums: []LibraryAlbumRow{
				{Title: "Piñata", AlbumArtist: "Madlib", TypeBadge: "Album", TrackCount: 10},
			},
			LocalAlbumsMain:   []LibraryAlbumRow{{Title: "Piñata", AlbumArtist: "Madlib", TypeBadge: "Album", TrackCount: 10}},
			LocalEPs:          []LibraryAlbumRow{{Title: "Thuggin'", AlbumArtist: "Madlib", TypeBadge: "EP", TrackCount: 4}},
			LocalSingles:      []LibraryAlbumRow{{Title: "Shame", AlbumArtist: "Madlib", TypeBadge: "Single", TrackCount: 1}},
			LocalCompilations: []LibraryAlbumRow{{Title: "Medicine Show", AlbumArtist: "Madlib", TypeBadge: "Compilation", TrackCount: 12}},
			LocalLive:         []LibraryAlbumRow{{Title: "Live at Blue Note", AlbumArtist: "Madlib", TypeBadge: "Live", TrackCount: 8}},
			LocalRemixes:      []LibraryAlbumRow{{Title: "Beat Tape Remixes", AlbumArtist: "Madlib", TypeBadge: "Remix", TrackCount: 9}},
			LocalSoundtracks:  []LibraryAlbumRow{{Title: "Movie OST", AlbumArtist: "Madlib", TypeBadge: "Soundtrack", TrackCount: 15}},
		},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	// 1. Discography tab
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+madlibID+"?tab=discography&view=grid", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("discography status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<h3>Albums (1)</h3>",
		"<h3>EPs (1)</h3>",
		"<h3>Singles (1)</h3>",
		"<h3>Compilations (1)</h3>",
		"<h3>Live (1)</h3>",
		"<h3>Remixes (1)</h3>",
		"<h3>Soundtracks (1)</h3>",
		"Freddie Gibbs &amp; Madlib",
		"MED, Blu &amp; Madlib",
		">Live<",
		">Remix<",
		">Soundtrack<",
		">Compilation<",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in discography HTML", want)
		}
	}
	for _, forbid := range []string{"<h3>Appears On", "<h3>Other"} {
		if strings.Contains(body, forbid) {
			t.Errorf("empty section %q should be hidden in discography", forbid)
		}
	}
	// 2. In Library tab
	libRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(libRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/mbz/"+madlibID+"?tab=library", nil))
	if libRec.Code != http.StatusOK {
		t.Fatalf("library status = %d", libRec.Code)
	}
	libBody := libRec.Body.String()
	for _, want := range []string{
		"<h3>Albums (1)</h3>",
		"<h3>EPs (1)</h3>",
		"<h3>Singles (1)</h3>",
		"<h3>Compilations (1)</h3>",
		"<h3>Live (1)</h3>",
		"<h3>Remixes (1)</h3>",
		"<h3>Soundtracks (1)</h3>",
		">Live<",
		">Remix<",
		">Soundtrack<",
		">Compilation<",
	} {
		if !strings.Contains(libBody, want) {
			t.Errorf("missing %q in library tab HTML", want)
		}
	}
}
