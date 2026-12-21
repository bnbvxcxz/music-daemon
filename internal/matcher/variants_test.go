package matcher

import "testing"

func TestVariantDetectionHardening(t *testing.T) {
	// Tribute, re-recorded, rehearsal
	if SameVersion("Track", "Track (Tribute Version)") {
		t.Fatalf("expected tribute mismatch")
	}
	if SameVersion("Track", "Track (Re-Recorded)") {
		t.Fatalf("expected re-recorded mismatch")
	}
	if SameVersion("Track", "Track (Rerecorded)") {
		t.Fatalf("expected rerecorded mismatch")
	}
	if SameVersion("Track", "Track (Rehearsal)") {
		t.Fatalf("expected rehearsal mismatch")
	}

	// Radio edit vs single edit vs extended vs alternate mix
	if SameVersion("Track (Radio Edit)", "Track (Single Edit)") {
		t.Fatalf("expected radio edit vs single edit mismatch")
	}
	if SameVersion("Track (Extended Mix)", "Track (Alternate Mix)") {
		t.Fatalf("expected extended mix vs alternate mix mismatch")
	}

	// Mono vs Stereo
	if SameVersion("Track (Mono)", "Track (Stereo)") {
		t.Fatalf("expected mono vs stereo mismatch")
	}
	if !SameVersion("Track", "Track (Mono)") {
		t.Fatalf("expected unmarked track to tolerate mono")
	}

	// Clean vs Explicit
	if SameVersion("Track (Clean)", "Track (Explicit)") {
		t.Fatalf("expected clean vs explicit mismatch")
	}
	if SameVersion("Track (Censored)", "Track (Explicit)") {
		t.Fatalf("expected censored vs explicit mismatch")
	}

	// MixCredit token overlap: "Avalon Remix" vs "DJ Avalon Remix"
	if !SameVersion("Track (Avalon Remix)", "Track (DJ Avalon Remix)") {
		t.Fatalf("expected Avalon Remix and DJ Avalon Remix to match via token overlap")
	}
	if SameVersion("Track (Avalon Remix)", "Track (Tiesto Remix)") {
		t.Fatalf("expected Avalon Remix vs Tiesto Remix to mismatch")
	}
	if SameVersion("Track (Avalon Remix)", "Track (Laughing Buddha Remix)") {
		t.Fatalf("expected Avalon Remix vs Laughing Buddha Remix to mismatch")
	}

	// YouTube noise filters
	for _, bad := range []string{
		"Artist - Track (Reaction)",
		"Artist - Track Guitar Tutorial",
		"Artist - Track (How To Play)",
		"Artist - Full Album",
		"Artist Discography",
		"Artist - Track (Fan-Made)",
		"Artist - Track (10 Hour Loop)",
		"Artist - Track 1 Hour",
	} {
		if !IsYouTubeNoiseTitle(bad, "Track") {
			t.Fatalf("expected IsYouTubeNoiseTitle(%q) = true", bad)
		}
	}
	if IsYouTubeNoiseTitle("Artist - 1 Hour", "1 Hour") {
		t.Fatalf("expected IsYouTubeNoiseTitle to allow when requested title contains it")
	}
}
