package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzSanitizeUploadRelPath(f *testing.F) {
	f.Add("01 - Track.flac")
	f.Add("../etc/passwd")
	f.Add("Artist/Album/Disc 1/01.flac")
	f.Add("a\\b\\..\\c.mp3")
	f.Add("")
	f.Fuzz(func(t *testing.T, rel string) {
		clean, err := SanitizeUploadRelPath(rel)
		if err != nil {
			return
		}
		for _, seg := range strings.Split(clean, "/") {
			if seg == ".." || seg == "." || seg == "" {
				t.Fatalf("SanitizeUploadRelPath(%q) returned unsafe segment %q in %q", rel, seg, clean)
			}
		}
		if strings.HasPrefix(clean, "/") {
			t.Fatalf("SanitizeUploadRelPath(%q) returned absolute path %q", rel, clean)
		}
	})
}

func FuzzParseArtistListInput(f *testing.F) {
	f.Add([]byte("Radiohead\nBoards of Canada\n"))
	f.Add([]byte(`[{"name":"Boris","mbid":"a16d9d9c-0000-4000-8000-000000000001"}]`))
	f.Add([]byte("artist,mbid\nPortishead,\n"))
	f.Fuzz(func(_ *testing.T, raw []byte) {
		_ = ParseArtistListInput(raw)
	})
}

func FuzzExtractZipSafe(f *testing.F) {
	f.Add([]byte("PK\x03\x04\x14\x00\x00\x00\x00\x00"))
	f.Add([]byte("not-a-zip"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 256*1024 {
			return
		}
		tmp := t.TempDir()
		zp := filepath.Join(tmp, "in.zip")
		dst := filepath.Join(tmp, "out")
		if err := os.WriteFile(zp, raw, 0o600); err != nil {
			return
		}
		_ = extractZipSafe(zp, dst)
	})
}

func FuzzExtractTarSafe(f *testing.F) {
	f.Add([]byte("ustar"), false)
	f.Add([]byte("\x1f\x8b\x08\x00\x00\x00\x00\x00"), true)
	f.Fuzz(func(t *testing.T, raw []byte, gz bool) {
		if len(raw) > 256*1024 {
			return
		}
		tmp := t.TempDir()
		tp := filepath.Join(tmp, "in.tar")
		dst := filepath.Join(tmp, "out")
		if err := os.WriteFile(tp, raw, 0o600); err != nil {
			return
		}
		_ = ExtractTarSafe(tp, dst, gz)
	})
}
