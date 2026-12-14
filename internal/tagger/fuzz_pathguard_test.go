package tagger

import (
	"path/filepath"
	"strings"
	"testing"
)

func FuzzPathGuardAndSanitize(f *testing.F) {
	f.Add("Artist / Name?", "Album: #1 (2024)", "01 - Track*Title%.flac")
	f.Add("../../../etc/passwd", "..\\..\\secret", "normal.mp3")
	f.Add("日本語テスト", "Café\u0301", "a\x00b")

	f.Fuzz(func(t *testing.T, artist, album, track string) {
		sa := SanitizePathComponent(artist)
		sb := SanitizePathComponent(album)
		sc := SanitizePathComponent(track)
		for _, comp := range []string{sa, sb, sc} {
			if strings.Contains(comp, "\x00") {
				t.Fatalf("SanitizePathComponent leaked NUL byte: %q", comp)
			}
			if strings.Contains(comp, "/") || strings.Contains(comp, "\\") {
				t.Fatalf("SanitizePathComponent leaked path separator: %q", comp)
			}
		}

		root := t.TempDir()
		ro := t.TempDir()
		pg := NewPathGuard([]string{root}, []string{ro})
		cand := filepath.Join(root, sa, sb, sc)
		if resolved, err := pg.AssertWritablePath(cand); err == nil {
			if !strings.HasPrefix(resolved, filepath.Clean(root)) {
				t.Fatalf("AssertWritablePath escaped root %q -> %q", root, resolved)
			}
		}
		roCand := filepath.Join(ro, sc)
		if _, err := pg.AssertWritablePath(roCand); err == nil {
			t.Fatalf("AssertWritablePath allowed read-only path %q", roCand)
		}
	})
}
