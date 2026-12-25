package tagger

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathDotDotSegmentBoundaryChecks(t *testing.T) {
	// ValidatePathTemplate allows "..." in a segment name, rejects "." and "..".
	if err := ValidatePathTemplate("{{Artist}}/.../{{Album}}/{{TrackNum}} - {{Title}}", true, false); err != nil {
		t.Fatalf("expected '...' segment to be allowed in path template: %v", err)
	}
	if err := ValidatePathTemplate("{{Artist}}/../{{Title}}", true, false); err == nil {
		t.Fatal("expected '..' segment to be rejected in path template")
	}
	if err := ValidatePathTemplate("{{Artist}}/./{{Title}}", true, false); err == nil {
		t.Fatal("expected '.' segment to be rejected in path template")
	}

	// ReuseNormalizedParentDirs treats "..hidden" inside root as inside root, and outside paths as outside.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "..hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root, "..hidden", "01.flac")
	if got := ReuseNormalizedParentDirs(root, inside); got != inside {
		t.Fatalf("ReuseNormalizedParentDirs(%q) = %q, want %q", inside, got, inside)
	}
}
