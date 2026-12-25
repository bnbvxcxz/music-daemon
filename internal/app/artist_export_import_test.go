package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestExportArtistListRoundTripAndExtractErrorsJoin(t *testing.T) {
	artists := []ArtistRow{
		{
			Name:           "Hood",
			MBID:           "11111111-1111-4111-8111-111111111111",
			Monitored:      true,
			RuleMode:       "custom",
			RulePresetName: "",
			Rule: domain.MonitoringRule{
				Scope:          "selected",
				PrimaryTypes:   []string{"Album", "EP"},
				SecondaryTypes: []string{"Live"},
				QualityProfile: "flac_only",
				CutoffTier:     "flac-standard",
				MaxTier:        "flac-standard",
				TierOrder:      "flac-standard,opus",
			},
		},
		{
			Name:      "Paused Artist",
			MBID:      "22222222-2222-4222-8222-222222222222",
			Monitored: false,
			RuleMode:  "default",
			Rule:      DefaultMonitoringRule(),
		},
	}

	for _, format := range []string{"txt", "csv", "json"} {
		raw, _, _, err := ExportArtistList(artists, format, true)
		if err != nil {
			t.Fatalf("ExportArtistList(%s): %v", format, err)
		}
		parsed := ParseArtistListInput(raw)
		if len(parsed) != 2 {
			t.Fatalf("ParseArtistListInput(%s) returned %d entries, want 2: %s", format, len(parsed), string(raw))
		}
		if parsed[0].RuleMode != "custom" || parsed[0].Rule == nil || parsed[0].Rule.Scope != "selected" || len(parsed[0].Rule.PrimaryTypes) != 2 || len(parsed[0].Rule.SecondaryTypes) != 1 || parsed[0].Rule.MaxTier != "flac-standard" {
			t.Fatalf("format %s lost custom rule details: %+v", format, parsed[0])
		}
		if parsed[1].Monitored == nil || *parsed[1].Monitored {
			t.Fatalf("format %s lost paused monitored=false state: %+v", format, parsed[1])
		}
	}

	// Verify extractUploadArchives joins multiple errors instead of overwriting earlier ones.
	dir := t.TempDir()
	ext := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.rar"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.7z"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := extractUploadArchives(dir, ext)
	if err == nil || !strings.Contains(err.Error(), "a.rar") || !strings.Contains(err.Error(), "b.7z") {
		t.Fatalf("expected joined error mentioning both a.rar and b.7z, got: %v", err)
	}
}
