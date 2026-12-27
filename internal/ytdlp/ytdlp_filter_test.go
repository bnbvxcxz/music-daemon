// Package ytdlp tests for negative-evidence filtering and ISRC matching.
package ytdlp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

func TestSelectBestCandidateNegativeEvidenceAndISRC(t *testing.T) {
	t.Parallel()
	req := matcher.TrackRequest{
		Title:      "Midnight City",
		Artists:    []string{"M83"},
		DurationMS: 243000,
		ISRC:       "FR6V81100020",
	}
	results := []SearchResult{
		{ID: "1", Title: "M83 - Midnight City (Slowed + Reverb)", Channel: "Random", Duration: 243},
		{ID: "2", Title: "M83 - Midnight City (Acoustic Cover)", Channel: "Random", Duration: 243},
		{ID: "3", Title: "Midnight City", Channel: "M83 - Topic", Duration: 243, Description: "ISRC: FR6V81100020"},
	}
	chosen, _ := SelectBestCandidate(req, results, matcher.DefaultPolicy)
	if chosen == nil || chosen.ID != "3" {
		t.Fatalf("expected ISRC-matched official topic result 3, got %+v", chosen)
	}

	// ISRC match with duration outside tolerance must be rejected.
	badDurResults := []SearchResult{
		{ID: "bad-dur", Title: "Midnight City", Channel: "M83 - Topic", Duration: 600, Description: "ISRC: FR6V81100020"},
	}
	if badChosen, _ := SelectBestCandidate(req, badDurResults, matcher.DefaultPolicy); badChosen != nil {
		t.Fatalf("expected out-of-tolerance ISRC match to be rejected, got %+v", badChosen)
	}

	// Word-boundary negative evidence must not reject "Discover" or "Alive".
	if hasNegativeEvidence(matcher.TrackRequest{Title: "Discover"}, SearchResult{Title: "Discover"}) {
		t.Fatal("expected 'Discover' not to trigger 'cover' negative token")
	}
	if hasNegativeEvidence(matcher.TrackRequest{Title: "Alive"}, SearchResult{Title: "Alive"}) {
		t.Fatal("expected 'Alive' not to trigger 'live' negative token")
	}

	// Word-boundary artist matching must not match "Ai" inside "Rain".
	if ytAnyArtistMatches("Rain", []string{"Ai"}) {
		t.Fatal("expected 'Rain' not to match artist 'Ai'")
	}
	if !ytAnyArtistMatches("Ai feat. Someone", []string{"Ai"}) {
		t.Fatal("expected 'Ai feat. Someone' to match artist 'Ai'")
	}

	// Format selector matches audioFormat.
	if got := formatSelectorFor("m4a"); got != "bestaudio[ext=m4a]/bestaudio" {
		t.Fatalf("formatSelectorFor(m4a) = %q", got)
	}

	// ErrBotCheck triggers cooldown.
	cli := NewClient()
	err := cli.classifyRunError(errors.New("exit 1"), "ERROR: Sign in to confirm you're not a bot", "")
	if !errors.Is(err, ErrBotCheck) {
		t.Fatalf("expected ErrBotCheck, got %v", err)
	}
	cli.mu.Lock()
	limitErr := cli.limitErr
	limitedUntil := cli.limitedUntil
	cli.mu.Unlock()
	if !errors.Is(limitErr, ErrBotCheck) || !time.Now().Before(limitedUntil) {
		t.Fatalf("expected ErrBotCheck cooldown, got (%v, %v)", limitErr, limitedUntil)
	}
}

func TestSearchRejectsWasLiveAndPostLiveAndPassesTrackAlbum(t *testing.T) {
	// Verify SelectBestCandidate prefers structured Track/Artist/Album fields when present.
	req := matcher.TrackRequest{
		Title:      "Midnight City",
		Artists:    []string{"M83"},
		DurationMS: 243000,
	}
	results := []SearchResult{
		{ID: "1", Title: "Some Channel Upload", Channel: "Random", Duration: 243},
		{ID: "2", Title: "Midnight City (Official)", Track: "Midnight City", Artist: "M83", Album: "Hurry Up, We're Dreaming", Channel: "M83 - Topic", Duration: 243},
	}
	chosen, dec := SelectBestCandidate(req, results, matcher.DefaultPolicy)
	if chosen == nil || chosen.ID != "2" {
		t.Fatalf("expected structured YTMusic candidate 2, got %+v (dec=%+v)", chosen, dec)
	}

	// Verify Search filters out is_live, is_upcoming, was_live, post_live.
	bin := filepath.Join(t.TempDir(), "yt-dlp")
	script := `#!/bin/sh
cat <<'EOF'
{"id":"l1","title":"Song","live_status":"is_live"}
{"id":"l2","title":"Song","live_status":"is_upcoming"}
{"id":"l3","title":"Song","live_status":"was_live"}
{"id":"l4","title":"Song","live_status":"post_live"}
{"id":"ok1","title":"Song","live_status":"not_live","duration":200}
EOF
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake yt-dlp: %v", err)
	}
	cli := NewClient(WithBinary(bin))
	got, err := cli.Search(context.Background(), "M83 Midnight City", 5)
	if err != nil {
		t.Fatalf("Search error: %v", err)
	}
	if len(got) != 1 || got[0].ID != "ok1" {
		t.Fatalf("expected only non-live result ok1, got %+v", got)
	}
}
