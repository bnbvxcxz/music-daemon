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
