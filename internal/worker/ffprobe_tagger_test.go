package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestFFmpegTagAndCoverRoundTripIsolation(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	dir := t.TempDir()
	flacPath := filepath.Join(dir, "test.flac")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "0.2", flacPath).CombinedOutput(); err != nil {
		t.Fatalf("generate test flac: %v (%s)", err, out)
	}

	coverPath := filepath.Join(dir, "cover.png")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "color=c=blue:s=16x16", "-frames:v", "1", coverPath).CombinedOutput(); err != nil {
		t.Fatalf("generate test cover: %v (%s)", err, out)
	}

	backend := NewFFmpegTagBackend()
	recMBID := "11111111-1111-4111-8111-111111111111"
	rtMBID := "22222222-2222-4222-8222-222222222222"
	isrc := "USRC17607839"
	origDate := "1999-01-01"
	relType := "album"
	lyrics := "[00:01.00] Hello"
	albArtist := "Vorbis Album Artist"

	err := backend.WriteTags(context.Background(), flacPath, tagger.TagPatch{
		RecordingMBID:    &recMBID,
		ReleaseTrackMBID: &rtMBID,
		ISRC:             &isrc,
		OriginalDate:     &origDate,
		ReleaseType:      &relType,
		Lyrics:           &lyrics,
		AlbumArtist:      &albArtist,
	})
	if err != nil {
		t.Fatalf("WriteTags: %v", err)
	}

	got, err := backend.ReadTags(context.Background(), flacPath)
	if err != nil {
		t.Fatalf("ReadTags: %v", err)
	}
	if got.RecordingMBID != recMBID || got.ReleaseTrackMBID != rtMBID {
		t.Fatalf("MBID isolation failed: recording=%q releaseTrack=%q", got.RecordingMBID, got.ReleaseTrackMBID)
	}
	if got.ISRC != isrc || got.OriginalDate != origDate || got.ReleaseType != relType || got.Lyrics != lyrics || got.AlbumArtist != albArtist {
		t.Fatalf("extended tag round-trip mismatch: %+v", got)
	}

	// Also verify ReadTags does NOT copy ReleaseTrackMBID into RecordingMBID when RecordingMBID is absent.
	flacOnlyRT := filepath.Join(dir, "rt_only.flac")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "0.2", flacOnlyRT).CombinedOutput(); err != nil {
		t.Fatalf("generate rt_only flac: %v (%s)", err, out)
	}
	if err := backend.WriteTags(context.Background(), flacOnlyRT, tagger.TagPatch{ReleaseTrackMBID: &rtMBID}); err != nil {
		t.Fatalf("WriteTags rt_only: %v", err)
	}
	gotRT, err := backend.ReadTags(context.Background(), flacOnlyRT)
	if err != nil {
		t.Fatalf("ReadTags rt_only: %v", err)
	}
	if gotRT.RecordingMBID != "" || gotRT.ReleaseTrackMBID != rtMBID {
		t.Fatalf("RecordingMBID leaked from ReleaseTrackMBID: rec=%q rt=%q", gotRT.RecordingMBID, gotRT.ReleaseTrackMBID)
	}
}

func TestIsVorbisExt(t *testing.T) {
	for _, ext := range []string{".flac", ".ogg", ".oga", ".opus"} {
		if !isVorbisExt(ext) {
			t.Fatalf("expected %s to be vorbis", ext)
		}
	}
	for _, ext := range []string{".mp3", ".m4a", ".wav"} {
		if isVorbisExt(ext) {
			t.Fatalf("expected %s not to be vorbis", ext)
		}
	}
}

func requireWorkerBinary(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatalf("%s is required in CI: %v", name, err)
		}
		t.Skipf("%s not installed, skipping real-media check: %v", name, err)
	}
}

func TestBuildFFmpegMetadataArgsSanitizesNULAndMP3ID3(t *testing.T) {
	dirty := "Track\x00Title"
	args := buildFFmpegMetadataArgs(".mp3", tagger.TagPatch{Title: &dirty})
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "\x00") || !strings.Contains(joined, "TrackTitle") {
		t.Fatalf("expected NUL bytes stripped cleanly, got %v", args)
	}
	requireWorkerBinary(t, "ffmpeg")
	requireWorkerBinary(t, "ffprobe")
	dir := t.TempDir()
	mp3Path := filepath.Join(dir, "test.mp3")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "0.2", mp3Path).CombinedOutput(); err == nil {
		backend := NewFFmpegTagBackend()
		if err := backend.WriteTags(context.Background(), mp3Path, tagger.TagPatch{Title: &dirty}); err != nil {
			t.Fatalf("MP3 WriteTags failed: %v", err)
		}
		got, err := backend.ReadTags(context.Background(), mp3Path)
		if err != nil || got.Title != "TrackTitle" {
			t.Fatalf("MP3 ReadTags after NUL sanitize = (%+v, %v)", got, err)
		}
	} else {
		t.Fatalf("ffmpeg generate mp3 failed: %v (%s)", err, string(out))
	}
}
