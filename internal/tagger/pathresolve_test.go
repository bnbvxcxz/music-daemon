package tagger

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type organizeMockReader struct {
	tags map[string]AudioTags
}

func (m *organizeMockReader) ReadTags(_ context.Context, path string) (AudioTags, error) {
	return m.tags[filepath.Clean(path)], nil
}

func (m *organizeMockReader) WriteTags(context.Context, string, TagPatch) error { return nil }

func TestLoosiesPreservationArtistCoverAndCaseAgnosticDirReuse(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	guard := NewPathGuard([]string{root}, nil)

	// Existing folder with mixed casing ("advantage Lucy") and bilingual artist ("ミドリ (Midori)").
	existingLucy := filepath.Join(root, "advantage Lucy")
	existingAlb := filepath.Join(existingLucy, "Bulbous Bow")
	if err := os.MkdirAll(existingAlb, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// Artist root cover saved atomically at <MusicRoot>/<Artist>/folder.jpg.
	covPath, err := SaveArtistCover(ctx, root, "Advantage Lucy", []byte("jpgdata"), ".jpg", guard)
	if err != nil {
		t.Fatalf("SaveArtistCover: %v", err)
	}
	if filepath.Dir(covPath) != existingLucy {
		t.Fatalf("expected artist cover inside reused dir %q, got %q", existingLucy, covPath)
	}
	foundCov, _ := FindArtistCover(root, "advantage lucy")
	if foundCov != covPath {
		t.Fatalf("FindArtistCover = %q, want %q", foundCov, covPath)
	}

	// Resolved child dir must reuse existing case-matched directory rather than creating "Advantage Lucy".
	reused := ResolveExistingLibraryDir(root, "Advantage Lucy", "bulbous bow")
	if reused != existingAlb {
		t.Fatalf("ResolveExistingLibraryDir = %q, want %q", reused, existingAlb)
	}

	// Loosie track under <Artist>/loosies/ must stay under /loosies/ during PlanOrganize.
	loosieFile := filepath.Join(existingLucy, "loosies", "01 - Track.flac")
	if err := AtomicWriteFile(ctx, loosieFile, []byte("fLaC"), 0o644, guard); err != nil {
		t.Fatalf("seed loosie: %v", err)
	}
	if !IsLoosiePath(loosieFile) {
		t.Fatalf("expected IsLoosiePath(%q) = true", loosieFile)
	}

	reader := &organizeMockReader{
		tags: map[string]AudioTags{
			filepath.Clean(loosieFile): {
				AlbumArtist: "Advantage Lucy",
				Artist:      "Advantage Lucy",
				Album:       "Some Album",
				Title:       "Loose Gem",
				TrackNumber: 1,
			},
		},
	}
	plan, err := PlanOrganize(ctx, []string{root}, DefaultPathRulesConfig(), reader, guard, func(s string) bool {
		return strings.HasSuffix(s, ".flac")
	})
	if err != nil {
		t.Fatalf("PlanOrganize: %v", err)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Status != "move" {
		t.Fatalf("unexpected organize plan: %+v", plan.Actions)
	}
	wantLoosieDst := filepath.Join(existingLucy, "loosies", "Loose Gem.flac")
	if plan.Actions[0].Dst != wantLoosieDst {
		t.Fatalf("loosie Dst = %q, want %q (must stay in /loosies/ under reused dir)", plan.Actions[0].Dst, wantLoosieDst)
	}

	// Loosie sidecar cover never overwrites artist folder.jpg.
	sidecar := LoosieSidecarCoverPath(loosieFile, ".png")
	if sidecar != filepath.Join(existingLucy, "loosies", "01 - Track.png") {
		t.Fatalf("LoosieSidecarCoverPath = %q", sidecar)
	}
}
