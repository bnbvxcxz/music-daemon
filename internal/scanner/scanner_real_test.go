package scanner

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type realFFprobeTagReader struct{}

func (realFFprobeTagReader) ReadTags(ctx context.Context, path string) (tagger.AudioTags, error) {
	out, err := exec.CommandContext(ctx, "ffprobe",
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"--",
		path,
	).Output()
	if err != nil {
		return tagger.AudioTags{}, err
	}
	var parsed struct {
		Format struct {
			Duration string            `json:"duration"`
			BitRate  string            `json:"bit_rate"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
		Streams []struct {
			CodecType  string            `json:"codec_type"`
			SampleRate string            `json:"sample_rate"`
			Tags       map[string]string `json:"tags"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return tagger.AudioTags{}, err
	}
	rawTags := make(map[string]string)
	for k, v := range parsed.Format.Tags {
		rawTags[strings.ToUpper(k)] = v
	}
	var sampleRate int
	for _, st := range parsed.Streams {
		if st.CodecType != "audio" {
			continue
		}
		for k, v := range st.Tags {
			if rawTags[strings.ToUpper(k)] == "" {
				rawTags[strings.ToUpper(k)] = v
			}
		}
		sampleRate, _ = strconv.Atoi(st.SampleRate)
		break
	}
	durSec, _ := strconv.ParseFloat(parsed.Format.Duration, 64)
	bps, _ := strconv.ParseInt(parsed.Format.BitRate, 10, 64)
	trk, _ := strconv.Atoi(strings.Split(rawTags["TRACK"], "/")[0])
	disc, _ := strconv.Atoi(strings.Split(rawTags["DISC"], "/")[0])
	return tagger.AudioTags{
		Title:         rawTags["TITLE"],
		Artist:        rawTags["ARTIST"],
		AlbumArtist:   rawTags["ALBUMARTIST"],
		Album:         rawTags["ALBUM"],
		TrackNumber:   trk,
		DiscNumber:    disc,
		RecordingMBID: rawTags["MUSICBRAINZ_TRACKID"],
		ReleaseMBID:   rawTags["MUSICBRAINZ_ALBUMID"],
		DurationMS:    int(durSec * 1000),
		BitrateKbps:   int(bps / 1000),
		SampleRate:    sampleRate,
	}, nil
}

func TestScanRealGeneratedAudioFilesAndReadOnlyRoots(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	roDir := filepath.Join(root, "vg_ost")
	flacPath := filepath.Join(musicDir, "Artist", "Album", "01 - Real Track.flac")
	mp3Path := filepath.Join(musicDir, "Artist", "Album (MP3)", "01 - Real Track.mp3")
	roPath := filepath.Join(roDir, "Game", "02 - Boss.flac")
	for _, p := range []string{flacPath, mp3Path, roPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	recMBID := "12345678-1234-4123-8123-123456789012"
	relMBID := "87654321-4321-4321-8321-210987654321"
	genAudio := func(dst, title, artist, album string, track int) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), "ffmpeg",
			"-v", "error", "-y",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
			"-t", "0.5",
			"-metadata", "title="+title,
			"-metadata", "artist="+artist,
			"-metadata", "album="+album,
			"-metadata", "ALBUMARTIST="+artist,
			"-metadata", "track="+strconv.Itoa(track),
			"-metadata", "disc=1",
			"-metadata", "MUSICBRAINZ_TRACKID="+recMBID,
			"-metadata", "MUSICBRAINZ_ALBUMID="+relMBID,
			dst,
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generate %s: %v (%s)", dst, err, out)
		}
	}
	genAudio(flacPath, "Real Track", "Real Artist", "Real Album", 1)
	genAudio(mp3Path, "Real Track", "Real Artist", "Real Album", 1)
	if out, err := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo",
		"-t", "0.3",
		"-metadata", "title=Boss",
		"-metadata", "artist=Composer",
		"-metadata", "album=OST",
		"-metadata", "track=2",
		roPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("generate ro flac: %v (%s)", err, out)
	}

	sc := New(RootConfig{
		WritableRoots: []string{musicDir},
		ReadOnlyRoots: []string{roDir},
	}, realFFprobeTagReader{})

	res, err := sc.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan real files: %v", err)
	}
	if len(res.Tracks) != 3 {
		t.Fatalf("len(Tracks) = %d, want 3", len(res.Tracks))
	}

	byPath := make(map[string]ScannedTrack, len(res.Tracks))
	for _, tr := range res.Tracks {
		byPath[tr.Path] = tr
	}
	if fl := byPath[flacPath]; fl.ReadOnly || fl.TrackTitle != "Real Track" || fl.SampleRate != 44100 || fl.DurationMS < 400 || fl.RecordingMBID != recMBID {
		t.Fatalf("unexpected scanned FLAC track: %+v", fl)
	}
	if ro := byPath[roPath]; !ro.ReadOnly || ro.TrackTitle != "Boss" || ro.TrackNumber != 2 {
		t.Fatalf("unexpected scanned read-only track: %+v", ro)
	}
	if len(res.Duplicates) != 1 {
		t.Fatalf("expected 1 duplicate group (FLAC vs MP3), got %d", len(res.Duplicates))
	}
	if res.Duplicates[0].Keep.Path != flacPath || res.Duplicates[0].KeepTier != judge.TierFLACStandard {
		t.Fatalf("expected FLAC kept over MP3, got %+v", res.Duplicates[0])
	}
}

func TestScanRealCorruptZeroByteCJKAndMultiArtists(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	albDir := filepath.Join(musicDir, "東京事変", "教育 (Live!)")
	if err := os.MkdirAll(albDir, 0o755); err != nil {
		t.Fatal(err)
	}

	opusPath := filepath.Join(albDir, "01 - 東京 (Live!).opus")
	m4aPath := filepath.Join(albDir, "02 - 群青日和.m4a")
	zeroFlac := filepath.Join(albDir, "03 - empty.flac")
	corruptMP3 := filepath.Join(albDir, "04 - corrupt.mp3")
	nonUTF8Cue := filepath.Join(albDir, "album.cue")

	if out, err := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "0.3",
		"-metadata", "title=東京 (Live!)",
		"-metadata", "artist=Artist A feat. Artist B",
		"-metadata", "ARTISTS=Artist A",
		"-metadata", "ARTISTS=Artist B",
		"-metadata", "album=教育",
		"-metadata", "track=1",
		opusPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("generate opus: %v (%s)", err, out)
	}
	if out, err := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=523:sample_rate=44100",
		"-t", "0.3",
		"-metadata", "title=群青日和",
		"-metadata", "artist=東京事変",
		"-metadata", "album=教育",
		"-metadata", "track=2",
		m4aPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("generate m4a: %v (%s)", err, out)
	}
	if err := os.WriteFile(zeroFlac, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corruptMP3, []byte("not-valid-mp3-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Shift-JIS / Latin-1 non-UTF8 bytes in .cue sheet must be skipped cleanly.
	if err := os.WriteFile(nonUTF8Cue, []byte{0x54, 0x49, 0x54, 0x4c, 0x45, 0x20, 0x82, 0xa0, 0x0a}, 0o644); err != nil {
		t.Fatal(err)
	}

	sc := New(RootConfig{WritableRoots: []string{musicDir}}, realFFprobeTagReader{})
	res, err := sc.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if res.SkippedNonAudio < 1 {
		t.Fatalf("expected non-UTF8 .cue skipped as non-audio, got SkippedNonAudio=%d", res.SkippedNonAudio)
	}
	var validOpus, validM4A bool
	for _, tr := range res.Tracks {
		switch tr.Path {
		case opusPath:
			validOpus = true
		case m4aPath:
			validM4A = true
		}
	}
	if !validOpus || !validM4A {
		t.Fatalf("expected both CJK Opus and M4A tracks scanned, got opus=%v m4a=%v", validOpus, validM4A)
	}
}
