// Package ytdlp tests for negative-evidence filtering and ISRC matching.
package ytdlp

import (
	"testing"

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
}
