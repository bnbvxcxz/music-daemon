// Package judge tests for CUE + single lossless image awareness.
package judge

import (
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

func TestJudgeReleaseRecognizesCuePlusLosslessImage(t *testing.T) {
	t.Parallel()
	manifest := ManifestFromRelease(domain.Release{
		MBID:         "11111111-1111-1111-1111-111111111111",
		Title:        "Example Album",
		ArtistCredit: "Example Artist",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "Track One"},
			{DiscNumber: 1, Position: 2, Title: "Track Two"},
		},
	})
	listing := Listing{
		ArtistLabel: "Example Artist",
		AlbumLabel:  "Example Album",
		Files: []ListingFile{
			{Filename: "Example Album.cue", Path: "/Example Artist/Example Album/Example Album.cue"},
			{Filename: "Example Album.flac", Path: "/Example Artist/Example Album/Example Album.flac", BitDepth: 16, SampleRate: 44100},
		},
	}
	verdict := Release(manifest, listing, matcher.DefaultPolicy)
	if verdict.Kind != VerdictExact || !verdict.CueImage {
		t.Fatalf("expected VerdictExact with CueImage=true, got kind=%s cue=%v reason=%s", verdict.Kind, verdict.CueImage, verdict.Reason)
	}
	if verdict.CueFile == nil || verdict.ImageFile == nil {
		t.Fatalf("expected CueFile and ImageFile populated")
	}
}
