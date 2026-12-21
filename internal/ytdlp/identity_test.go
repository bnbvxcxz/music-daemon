package ytdlp

import (
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

func TestParseYouTubeTitleAndChannelArtist(t *testing.T) {
	a, title, alb := ParseYouTubeTitle("Midori - Yukikosan | Aratamemashite")
	if a != "Midori" || title != "Yukikosan" || alb != "Aratamemashite" {
		t.Fatalf("ParseYouTubeTitle dash+album = (%q, %q, %q)", a, title, alb)
	}
	a, title, alb = ParseYouTubeTitle("ずっと真夜中でいいのに。「秒針を噛む」 | 潜潜話")
	if a != "ずっと真夜中でいいのに。" || title != "秒針を噛む" || alb != "潜潜話" {
		t.Fatalf("ParseYouTubeTitle corner+album = (%q, %q, %q)", a, title, alb)
	}
	if got := NormalizeChannelArtist("Midori - Topic"); got != "Midori" {
		t.Fatalf("NormalizeChannelArtist Topic = %q", got)
	}
	if got := NormalizeChannelArtist("ArtistVEVO"); got != "Artist" {
		t.Fatalf("NormalizeChannelArtist VEVO = %q", got)
	}
	if got := NormalizeChannelArtist("Artist Official"); got != "Artist" {
		t.Fatalf("NormalizeChannelArtist Official = %q", got)
	}
}

func TestVerifyIdentityYouTubeMusicAndVideoRules(t *testing.T) {
	req := matcher.TrackRequest{
		Title:   "Yukikosan",
		Artists: []string{"Midori"},
	}

	// 1. Structured YouTube Music song result passes.
	song := SearchResult{
		Title:   "Yukikosan",
		Track:   "Yukikosan",
		Artist:  "Midori",
		Album:   "Aratamemashite",
		Channel: "Midori - Topic",
	}
	if err := VerifyIdentity(song, req); err != nil {
		t.Fatalf("expected structured YT Music song to pass, got %v", err)
	}

	// 2. Music video rejected, lyric video / visualizer allowed.
	mv := SearchResult{
		Title:   "Midori - Yukikosan (Official Music Video)",
		Channel: "Midori Official",
	}
	if err := VerifyIdentity(mv, req); err == nil {
		t.Fatalf("expected music video to be rejected")
	}
	lyricVid := SearchResult{
		Title:   "Midori - Yukikosan (Official Lyric Video)",
		Channel: "Midori Official",
	}
	if err := VerifyIdentity(lyricVid, req); err != nil {
		t.Fatalf("expected lyric video to pass, got %v", err)
	}
	visualizerVid := SearchResult{
		Title:   "Midori - Yukikosan (Official Visualizer)",
		Channel: "MidoriVEVO",
	}
	if err := VerifyIdentity(visualizerVid, req); err != nil {
		t.Fatalf("expected VEVO visualizer video to pass, got %v", err)
	}

	// 3. Unlisted edits ("Concept", "Reworked") rejected.
	concept := SearchResult{
		Title:   "Midori - Yukikosan (Concept)",
		Channel: "SomeUploader",
	}
	if err := VerifyIdentity(concept, req); err == nil {
		t.Fatalf("expected Concept upload to be rejected")
	}
	reworked := SearchResult{
		Title:   "Midori - Yukikosan (Reworked)",
		Channel: "Midori",
	}
	if err := VerifyIdentity(reworked, req); err == nil {
		t.Fatalf("expected Reworked upload to be rejected")
	}

	// 4. Title - Artist reversed format passes when artist & title match.
	reversed := SearchResult{
		Title:   "Yukikosan - Midori",
		Channel: "RandomChannel",
	}
	if err := VerifyIdentity(reversed, req); err != nil {
		t.Fatalf("expected Title - Artist to pass, got %v", err)
	}

	// 5. YouTube noise uploads ("Full Album", "10 Hour Loop", "Reaction") are rejected.
	for _, noisy := range []string{
		"Midori - Yukikosan (10 Hour Loop)",
		"Midori - Yukikosan (Reaction)",
		"Midori - Full Album",
	} {
		if err := VerifyIdentity(SearchResult{Title: noisy, Channel: "Midori"}, req); err == nil {
			t.Fatalf("expected noise upload %q to be rejected", noisy)
		}
	}
}
