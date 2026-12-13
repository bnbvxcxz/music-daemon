// Package tagger tests for multi-disc TrackTotal and DiscTotal hygiene.
package tagger

import (
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestPlanReleaseTagsComputesPerDiscTrackTotalAndDiscTotal(t *testing.T) {
	t.Parallel()
	rel := domain.Release{
		MBID:         "11111111-1111-1111-1111-111111111111",
		Title:        "Double Album",
		ArtistCredit: "Artist",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "D1T1"},
			{DiscNumber: 1, Position: 2, Title: "D1T2"},
			{DiscNumber: 2, Position: 1, Title: "D2T1"},
		},
	}
	p1 := PlanReleaseTags(rel, rel.Tracks[0], nil)
	if p1.TrackTotal == nil || *p1.TrackTotal != 2 || p1.DiscTotal == nil || *p1.DiscTotal != 2 {
		t.Fatalf("disc 1 expected TrackTotal=2 DiscTotal=2, got %v %v", p1.TrackTotal, p1.DiscTotal)
	}
	p2 := PlanReleaseTags(rel, rel.Tracks[2], nil)
	if p2.TrackTotal == nil || *p2.TrackTotal != 1 || p2.DiscTotal == nil || *p2.DiscTotal != 2 {
		t.Fatalf("disc 2 expected TrackTotal=1 DiscTotal=2, got %v %v", p2.TrackTotal, p2.DiscTotal)
	}
	diff, planned := PlanChanges(AudioTags{}, p2, ApplyOptions{})
	if diff.IsEmpty() || planned.DiscTotal == nil || *planned.DiscTotal != 2 {
		t.Fatalf("expected DiscTotal=2 in PlanChanges, got %+v", planned)
	}
}
