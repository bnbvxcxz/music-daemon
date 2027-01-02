package mb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListArtistReleaseGroupsPreservesArtistCredit(t *testing.T) {
	const madlibID = "22222222-2222-4222-8222-222222222222"
	const gibbsID = "11111111-1111-4111-8111-111111111111"
	var gotInc string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotInc = r.URL.Query().Get("inc")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"release-group-count": 1,
			"release-group-offset": 0,
			"release-groups": [{
				"id": "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
				"title": "Piñata",
				"primary-type": "Album",
				"secondary-types": [],
				"first-release-date": "2014-03-18",
				"artist-credit": [
					{"name": "Freddie Gibbs", "joinphrase": " & ", "artist": {"id": "` + gibbsID + `", "name": "Freddie Gibbs"}},
					{"name": "Madlib", "joinphrase": "", "artist": {"id": "` + madlibID + `", "name": "Madlib"}}
				]
			}]
		}`))
	}))
	defer srv.Close()

	client := NewClient(WithBaseURL(srv.URL))
	rgs, err := client.ListArtistReleaseGroups(context.Background(), madlibID)
	if err != nil {
		t.Fatalf("ListArtistReleaseGroups: %v", err)
	}
	if gotInc != "artist-credits" {
		t.Fatalf("inc = %q, want artist-credits", gotInc)
	}
	if len(rgs) != 1 {
		t.Fatalf("len(rgs) = %d, want 1", len(rgs))
	}
	if rgs[0].ArtistCredit != "Freddie Gibbs & Madlib" {
		t.Fatalf("ArtistCredit = %q, want %q", rgs[0].ArtistCredit, "Freddie Gibbs & Madlib")
	}
	if len(rgs[0].ArtistCreditParts) != 2 || rgs[0].ArtistCreditParts[0].JoinPhrase != " & " {
		t.Fatalf("ArtistCreditParts = %#v, want 2 parts with joinphrase", rgs[0].ArtistCreditParts)
	}
}

func TestGetArtistProfilePreservesCollabReleaseGroupCredit(t *testing.T) {
	const madlibID = "22222222-2222-4222-8222-222222222222"
	const gibbsID = "11111111-1111-4111-8111-111111111111"
	var gotInc string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotInc = r.URL.Query().Get("inc")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "` + madlibID + `",
			"name": "Madlib",
			"release-groups": [{
				"id": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
				"title": "Bandana",
				"primary-type": "Album",
				"secondary-types": [],
				"first-release-date": "2019-06-28",
				"artist-credit": [
					{"name": "Freddie Gibbs", "joinphrase": " & ", "artist": {"id": "` + gibbsID + `", "name": "Freddie Gibbs"}},
					{"name": "Madlib", "joinphrase": "", "artist": {"id": "` + madlibID + `", "name": "Madlib"}}
				]
			}]
		}`))
	}))
	defer srv.Close()

	client := NewClient(WithBaseURL(srv.URL))
	prof, err := client.GetArtistProfile(context.Background(), madlibID)
	if err != nil {
		t.Fatalf("GetArtistProfile: %v", err)
	}
	if !strings.Contains(gotInc, "artist-credits") {
		t.Fatalf("inc = %q, want artist-credits included", gotInc)
	}
	if len(prof.Albums) != 1 || prof.Albums[0].ArtistCredit != "Freddie Gibbs & Madlib" {
		t.Fatalf("prof.Albums = %#v, want ArtistCredit=Freddie Gibbs & Madlib", prof.Albums)
	}
}
