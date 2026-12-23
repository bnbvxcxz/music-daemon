package mb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestBuildReleaseSearchQuery(t *testing.T) {
	got := BuildReleaseSearchQuery(`Massive Attack`, `Mezzanine "Deluxe"`)
	want := `release:"Mezzanine \"Deluxe\"" AND artist:"Massive Attack"`
	if got != want {
		t.Fatalf("BuildReleaseSearchQuery = %q, want %q", got, want)
	}
	if gotOnly := BuildReleaseSearchQuery("", "Dummy"); gotOnly != `release:"Dummy"` {
		t.Fatalf("release-only query = %q", gotOnly)
	}
	if gotArtist := BuildArtistSearchQuery("E+E"); gotArtist != `(artist:"E\+E"^3 OR alias:"E\+E"^2 OR sortname:"E\+E"^2)` {
		t.Fatalf("BuildArtistSearchQuery(E+E) = %q, want %q", gotArtist, `(artist:"E\+E"^3 OR alias:"E\+E"^2 OR sortname:"E\+E"^2)`)
	}
}

func TestBuildArtistSearchQuery(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "   ", want: ""},
		{
			name: "single_token_includes_alias_sortname_and_unquoted",
			in:   "haisuinonasa",
			want: `(artist:"haisuinonasa"^3 OR alias:"haisuinonasa"^2 OR sortname:"haisuinonasa"^2 OR artist:haisuinonasa)`,
		},
		{
			name: "multi_word_phrase",
			in:   "Massive Attack",
			want: `(artist:"Massive Attack"^3 OR alias:"Massive Attack"^2 OR sortname:"Massive Attack"^2)`,
		},
		{
			name: "pre_fielded_passthrough",
			in:   "alias:haisuinonasa",
			want: "alias:haisuinonasa",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := BuildArtistSearchQuery(tc.in); got != tc.want {
				t.Fatalf("BuildArtistSearchQuery(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSearchCatalogArtistAliasAndFallback(t *testing.T) {
	t.Run("keeps_japanese_canonical_name_for_romanized_query", func(t *testing.T) {
		var artistQueries []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/artist":
				artistQueries = append(artistQueries, r.URL.Query().Get("query"))
				_, _ = w.Write([]byte(`{"artists":[{"id":"41b397f7-f5a3-4b92-8e56-6f7a716d7c1b","name":"ハイスイノナサ","type":"Group","country":"JP","score":100}]}`))
			case "/release-group":
				_, _ = w.Write([]byte(`{"release-groups":[]}`))
			case "/recording":
				_, _ = w.Write([]byte(`{"recordings":[]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res, err := newTestClient(srv).SearchCatalog(context.Background(), "haisuinonasa")
		if err != nil {
			t.Fatalf("SearchCatalog error: %v", err)
		}
		if len(artistQueries) != 1 || artistQueries[0] != `(artist:"haisuinonasa"^3 OR alias:"haisuinonasa"^2 OR sortname:"haisuinonasa"^2 OR artist:haisuinonasa)` {
			t.Fatalf("artist queries = %v", artistQueries)
		}
		if len(res.Artists) != 1 || res.Artists[0].Name != "ハイスイノナサ" {
			t.Fatalf("Artists = %+v, want ハイスイノナサ", res.Artists)
		}
	})

	t.Run("falls_back_to_unfielded_query_on_zero_strict_hits", func(t *testing.T) {
		var artistQueries []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/artist":
				q := r.URL.Query().Get("query")
				artistQueries = append(artistQueries, q)
				if q == "haisuinonasa" {
					_, _ = w.Write([]byte(`{"artists":[{"id":"41b397f7-f5a3-4b92-8e56-6f7a716d7c1b","name":"ハイスイノナサ","type":"Group","country":"JP","score":95}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"artists":[]}`))
			case "/release-group":
				_, _ = w.Write([]byte(`{"release-groups":[]}`))
			case "/recording":
				_, _ = w.Write([]byte(`{"recordings":[]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res, err := newTestClient(srv).SearchCatalog(context.Background(), "haisuinonasa")
		if err != nil {
			t.Fatalf("SearchCatalog error: %v", err)
		}
		if len(artistQueries) != 2 || artistQueries[1] != "haisuinonasa" {
			t.Fatalf("expected fallback to unfielded query, got %v", artistQueries)
		}
		if len(res.Artists) != 1 || res.Artists[0].Name != "ハイスイノナサ" {
			t.Fatalf("Artists = %+v, want ハイスイノナサ", res.Artists)
		}
	})
}

func TestRankReleaseMatches(t *testing.T) {
	rels := []domain.Release{
		{MBID: "r1", Title: "Dummy", ArtistCredit: "Other Band", TrackCount: 14, Status: "Official"},
		{MBID: "r2", Title: "Dummy", ArtistCredit: "Portishead", TrackCount: 11, Status: "Official", ReleaseDate: "1994"},
		{MBID: "r3", Title: "Dummy", ArtistCredit: "Portishead", TrackCount: 6, Status: "Bootleg"},
	}
	ranked := RankReleaseMatches(rels, "Portishead", "Dummy", 11)
	if len(ranked) != 3 || ranked[0].MBID != "r2" {
		t.Fatalf("expected r2 ranked first, got %+v", ranked)
	}
}
