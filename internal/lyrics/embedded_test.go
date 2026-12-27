package lyrics

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type panicLyricsFetcher struct{}

func (panicLyricsFetcher) GetLyrics(context.Context, LookupRequest) (LookupResult, error) {
	panic("remote lyrics fetcher should not be called when embedded lyrics exist")
}

func TestEmbeddedSYLTAndELRCPreservedBeforeRemote(t *testing.T) {
	// 1. Build a minimal MP3 with ID3v2.3 SYLT frame containing eLRC word timestamps.
	tmpDir := t.TempDir()
	mp3Path := filepath.Join(tmpDir, "01 - Track.mp3")

	var sylt bytesWriter
	sylt.putByte(0x03) // UTF-8
	sylt.WriteString("eng")
	sylt.putByte(0x02) // ms timestamps
	sylt.putByte(0x01) // lyrics
	sylt.putByte(0x00) // empty description NUL
	// Entry 1: "<00:01.20>Hello <00:01.50>world" at 1200ms
	sylt.WriteString("<00:01.20>Hello <00:01.50>world")
	sylt.putByte(0x00)
	sylt.WriteUint32BE(1200)

	frameData := sylt.Bytes()
	var id3 bytesWriter
	id3.WriteString("ID3")
	id3.putByte(3) // v2.3
	id3.putByte(0)
	id3.putByte(0) // flags
	tagSize := 10 + len(frameData)
	id3.WriteSyncSafe(tagSize)
	id3.WriteString("SYLT")
	id3.WriteUint32BE(uint32(len(frameData)))
	id3.putByte(0)
	id3.putByte(0)
	id3.WriteBytes(frameData)

	if err := os.WriteFile(mp3Path, id3.Bytes(), 0o644); err != nil {
		t.Fatalf("write mp3: %v", err)
	}

	svc := NewService(panicLyricsFetcher{}, nil)
	res, err := svc.ProcessTrack(context.Background(), TrackInput{
		Path:   mp3Path,
		Artist: "Artist",
		Title:  "Track",
	})
	if err != nil {
		t.Fatalf("ProcessTrack: %v", err)
	}
	if res.Status != domain.LyricStatusSynced || !res.WroteSidecar {
		t.Fatalf("expected SYNCED & WroteSidecar=true from embedded SYLT, got %+v", res)
	}
	sidecarBytes, err := os.ReadFile(SidecarPath(mp3Path))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	got := string(sidecarBytes)
	if got != "[00:01.20]<00:01.20>Hello <00:01.50>world\n" {
		t.Fatalf("unexpected sidecar content: %q", got)
	}
}

type bytesWriter struct{ b []byte }

func (w *bytesWriter) putByte(v byte)       { w.b = append(w.b, v) }
func (w *bytesWriter) WriteString(s string) { w.b = append(w.b, s...) }
func (w *bytesWriter) WriteBytes(p []byte)  { w.b = append(w.b, p...) }

func (w *bytesWriter) WriteUint32BE(v uint32) {
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], v)
	w.b = append(w.b, buf[:]...)
}

func (w *bytesWriter) WriteSyncSafe(v int) {
	w.b = append(w.b, byte((v>>21)&0x7f), byte((v>>14)&0x7f), byte((v>>7)&0x7f), byte(v&0x7f))
}

func (w *bytesWriter) Bytes() []byte { return w.b }

func TestSYLTLatin1BOMAndCRLineEndings(t *testing.T) {
	// 1. Latin-1 (enc=0): 0xE9 ('é') must decode as 'é', not invalid UTF-8.
	s, n, _ := readEncodedStringUntilNull([]byte{'C', 'a', 'f', 0xE9, 0x00}, 0, false)
	if n != 5 || s != "Café" {
		t.Fatalf("Latin-1 decode = (%q, %d), want (\"Café\", 5)", s, n)
	}

	// 2. UTF-16 BOM endianness preserved across entries:
	// First entry has BE BOM (0xFE 0xFF) -> "A", second entry has no BOM -> still BE "B".
	entry1 := []byte{0xFE, 0xFF, 0x00, 'A', 0x00, 0x00}
	entry2 := []byte{0x00, 'B', 0x00, 0x00}
	combined := make([]byte, 0, len(entry1)+len(entry2))
	combined = append(combined, entry1...)
	combined = append(combined, entry2...)
	s1, n1, be1 := readEncodedStringUntilNull(combined, 1, false)
	if s1 != "A" || !be1 {
		t.Fatalf("entry1 = (%q, be=%v), want (\"A\", true)", s1, be1)
	}
	s2, _, be2 := readEncodedStringUntilNull(combined[n1:], 1, be1)
	if s2 != "B" || !be2 {
		t.Fatalf("entry2 = (%q, be=%v), want (\"B\", true)", s2, be2)
	}

	// 3. Classic Mac \r line endings in ParseLRC and StripWordTimestamps.
	crLyrics := "[00:01.00]<00:01.10>Hello\r[00:02.00]<00:02.10>World"
	parsed, ok := ParseLRC(crLyrics)
	if !ok || !parsed.Synced || len(parsed.Lines) != 2 {
		t.Fatalf("ParseLRC(\\r) = (%+v, %v), want 2 synced lines", parsed, ok)
	}
	stripped := StripWordTimestamps("<00:01.10>Hello\r<00:02.10>World")
	if stripped != "Hello\nWorld" {
		t.Fatalf("StripWordTimestamps(\\r) = %q, want %q", stripped, "Hello\\nWorld")
	}
}
