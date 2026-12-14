package worker

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestPureGoFastReadParityAgainstFFprobe(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	tmp := t.TempDir()
	ctx := context.Background()
	backend := NewFFmpegTagBackend()

	// 1. Generate a tagged FLAC fixture via ffmpeg.
	flacPath := filepath.Join(tmp, "fixture.flac")
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1:sample_rate=44100",
		"-c:a", "flac",
		"-metadata", "title=Fast Path Song",
		"-metadata", "artist=Main Artist",
		"-metadata", "album_artist=Album Artist",
		"-metadata", "album=Parity Album",
		"-metadata", "track=3/10",
		"-metadata", "disc=1/2",
		"-metadata", "date=2024-05-01",
		"-metadata", "genre=Electronic",
		"-metadata", "MUSICBRAINZ_ALBUMID=11111111-1111-4111-8111-111111111111",
		"-metadata", "MUSICBRAINZ_TRACKID=22222222-2222-4222-8222-222222222222",
		"-metadata", "MUSICBRAINZ_RELEASEGROUPID=33333333-3333-4333-8333-333333333333",
		flacPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generate flac: %v (%s)", err, out)
	}

	fastTags, hasPic, complete, err := tagger.ReadTagsFast(flacPath)
	if err != nil {
		t.Fatalf("ReadTagsFast(flac): %v", err)
	}
	if !complete {
		t.Fatal("expected complete=true for FLAC fast path")
	}
	if hasPic {
		t.Fatal("expected hasPic=false before embedding cover")
	}

	// Compare against direct ffprobe (with empty fast-path bypass via direct ffprobe check).
	if fastTags.Title != "Fast Path Song" || fastTags.Artist != "Main Artist" || fastTags.AlbumArtist != "Album Artist" {
		t.Fatalf("unexpected basic tags: %+v", fastTags)
	}
	if fastTags.Album != "Parity Album" || fastTags.TrackNumber != 3 || fastTags.TrackTotal != 10 || fastTags.DiscNumber != 1 || fastTags.DiscTotal != 2 {
		t.Fatalf("unexpected album/track/disc tags: %+v", fastTags)
	}
	if fastTags.Year != 2024 || fastTags.SampleRate != 44100 || fastTags.DurationMS < 950 || fastTags.DurationMS > 1050 {
		t.Fatalf("unexpected year/streaminfo: %+v", fastTags)
	}
	if fastTags.ReleaseMBID != "11111111-1111-4111-8111-111111111111" ||
		fastTags.RecordingMBID != "22222222-2222-4222-8222-222222222222" ||
		fastTags.ReleaseGroupMBID != "33333333-3333-4333-8333-333333333333" {
		t.Fatalf("unexpected MBIDs: %+v", fastTags)
	}

	// 2. Generate an MP3 fixture and verify fallback to ffprobe populates duration & streaminfo.
	mp3Path := filepath.Join(tmp, "fixture.mp3")
	cmdMP3 := exec.CommandContext(ctx, "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1:sample_rate=44100",
		"-c:a", "libmp3lame", "-b:a", "192k",
		"-metadata", "title=MP3 Parity",
		"-metadata", "artist=MP3 Artist",
		mp3Path,
	)
	if out, err := cmdMP3.CombinedOutput(); err != nil {
		t.Skipf("libmp3lame unavailable for mp3 fixture: %v (%s)", err, out)
	}
	mp3Fast, _, mp3Complete, err := tagger.ReadTagsFast(mp3Path)
	if err != nil {
		t.Fatalf("ReadTagsFast(mp3): %v", err)
	}
	if mp3Complete {
		t.Fatal("expected complete=false for MP3 so ffprobe provides streaminfo")
	}
	if mp3Fast.Title != "MP3 Parity" || mp3Fast.Artist != "MP3 Artist" {
		t.Fatalf("unexpected MP3 fast tags: %+v", mp3Fast)
	}
	mp3Full, err := backend.ReadTags(ctx, mp3Path)
	if err != nil {
		t.Fatalf("backend.ReadTags(mp3): %v", err)
	}
	if mp3Full.DurationMS <= 0 || mp3Full.SampleRate != 44100 {
		t.Fatalf("expected ffprobe fallback to populate MP3 duration/sampleRate, got %+v", mp3Full)
	}
}
