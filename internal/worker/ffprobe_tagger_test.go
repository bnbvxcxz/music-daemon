package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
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

func TestBuildFFmpegWriteArgsSkipsVideoStreamForOggOpus(t *testing.T) {
	title := "Song"
	for _, ext := range []string{".opus", ".ogg", ".oga", ".OPUS"} {
		joined := strings.Join(buildFFmpegWriteArgs("/in/a"+ext, "/tmp/b"+ext, ext, tagger.TagPatch{Title: &title}), " ")
		if strings.Contains(joined, "0:v?") {
			t.Fatalf("ext %s must not map 0:v?: %s", ext, joined)
		}
	}
	for _, ext := range []string{".flac", ".mp3", ".m4a"} {
		joined := strings.Join(buildFFmpegWriteArgs("/in/a"+ext, "/tmp/b"+ext, ext, tagger.TagPatch{Title: &title}), " ")
		if !strings.Contains(joined, "0:v?") {
			t.Fatalf("ext %s should map 0:v?: %s", ext, joined)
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

func TestFFmpegTagRoundTripMP3FLACM4A(t *testing.T) {
	requireWorkerBinary(t, "ffmpeg")
	requireWorkerBinary(t, "ffprobe")

	ctx := context.Background()
	dir := t.TempDir()
	backend := NewFFmpegTagBackend()
	guard := tagger.NewPathGuard([]string{dir}, nil)
	backend.SetPathGuard(guard)
	tgr := tagger.New(guard, backend)

	oldRelMBID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	newRelMBID := "11111111-1111-4111-8111-111111111111"
	newRGMBID := "22222222-2222-4222-8222-222222222222"
	newRecMBID := "33333333-3333-4333-8333-333333333333"
	newRTMBID := "44444444-4444-4444-8444-444444444444"
	art1MBID := "55555555-5555-4555-8555-555555555555"
	art2MBID := "66666666-6666-4666-8666-666666666666"
	albArtMBID := "77777777-7777-4777-8777-777777777777"

	formats := []struct {
		ext   string
		codec string
		extra []string
	}{
		{ext: ".mp3", codec: "libmp3lame", extra: []string{"-id3v2_version", "3", "-write_id3v1", "1"}},
		{ext: ".flac", codec: "flac"},
		{ext: ".m4a", codec: "aac", extra: []string{"-movflags", "use_metadata_tags"}},
	}

	for _, f := range formats {
		t.Run(f.ext, func(t *testing.T) {
			p := filepath.Join(dir, "track"+f.ext)
			args := []string{
				"-v", "error", "-y",
				"-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "0.2",
				"-c:a", f.codec,
				"-metadata", "title=Old Title",
				"-metadata", "artist=Artist One; Artist Two",
				"-metadata", "artists=Artist One; Artist Two",
				"-metadata", "album_artist=Stale Album Artist",
				"-metadata", "ALBUMARTIST=Stale Album Artist 2",
				"-metadata", "date=2021-08-14",
				"-metadata", "genre=Synthpop",
				"-metadata", "ISRC=USRC17607839",
				"-metadata", "track=1",
				"-metadata", "TOTALTRACKS=99",
				"-metadata", "disc=1/2",
				"-metadata", "MusicBrainz Album Id=" + oldRelMBID,
			}
			args = append(args, f.extra...)
			args = append(args, p)
			if out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput(); err != nil {
				t.Skipf("ffmpeg %s unavailable: %v (%s)", f.ext, err, string(out))
			}

			rel := tagger.PlanReleaseTags(
				func() (r domain.Release) {
					r.MBID = newRelMBID
					r.ReleaseGroupMBID = newRGMBID
					r.Title = "Authoritative Album"
					r.ArtistCredit = "Album Artist"
					r.ArtistMBIDs = []string{albArtMBID}
					r.ReleaseDate = "2021" // sparser than existing 2021-08-14
					r.Tracks = make([]domain.TrackManifest, 10)
					r.Tracks[0] = domain.TrackManifest{
						DiscNumber:       2,
						Position:         1,
						Title:            "Authoritative Title",
						ArtistCredit:     "Artist One & Artist Two",
						ArtistMBIDs:      []string{art1MBID, art2MBID},
						RecordingMBID:    newRecMBID,
						ReleaseTrackMBID: newRTMBID,
					}
					for i := 1; i < 10; i++ {
						r.Tracks[i] = domain.TrackManifest{DiscNumber: 2, Position: i + 1, Title: "Filler"}
					}
					return r
				}(),
				domain.TrackManifest{
					DiscNumber:       2,
					Position:         1,
					Title:            "Authoritative Title",
					ArtistCredit:     "Artist One & Artist Two",
					ArtistMBIDs:      []string{art1MBID, art2MBID},
					RecordingMBID:    newRecMBID,
					ReleaseTrackMBID: newRTMBID,
				},
				nil,
			)

			if _, err := tgr.ApplyTags(ctx, p, rel, tagger.ApplyOptions{}); err != nil {
				t.Fatalf("ApplyTags(%s): %v", f.ext, err)
			}
			// Also run hygiene (genre normalization + ReplayGain off) to verify M4A/FLAC/MP3 tags survive.
			if err := ApplyTrackHygieneWithOptions(ctx, p, HygieneConfig{GenreAliases: map[string]string{"synthpop": "Synth-pop"}}, guard, backend, HygieneOptions{SkipReplayGain: true}); err != nil {
				t.Fatalf("ApplyTrackHygieneWithOptions(%s): %v", f.ext, err)
			}

			got, err := backend.ReadTags(ctx, p)
			if err != nil {
				t.Fatalf("ReadTags(%s): %v", f.ext, err)
			}
			if got.TrackNumber != 1 || got.TrackTotal != 10 {
				t.Fatalf("%s track/total = %d/%d, want 1/10", f.ext, got.TrackNumber, got.TrackTotal)
			}
			if got.DiscNumber != 2 || got.DiscTotal != 2 {
				t.Fatalf("%s disc/total = %d/%d, want 2/2", f.ext, got.DiscNumber, got.DiscTotal)
			}
			if got.ReleaseMBID != newRelMBID || got.ReleaseGroupMBID != newRGMBID || got.RecordingMBID != newRecMBID || got.ReleaseTrackMBID != newRTMBID {
				t.Fatalf("%s MBIDs mismatch: %+v", f.ext, got)
			}
			if len(got.ArtistMBIDs) != 2 || got.ArtistMBIDs[0] != art1MBID || got.ArtistMBIDs[1] != art2MBID {
				t.Fatalf("%s ArtistMBIDs = %v, want [%s %s]", f.ext, got.ArtistMBIDs, art1MBID, art2MBID)
			}
			if len(got.AlbumArtistMBIDs) != 1 || got.AlbumArtistMBIDs[0] != albArtMBID {
				t.Fatalf("%s AlbumArtistMBIDs = %v, want [%s]", f.ext, got.AlbumArtistMBIDs, albArtMBID)
			}
			if got.AlbumArtist != "Album Artist" {
				t.Fatalf("%s AlbumArtist = %q, want Album Artist", f.ext, got.AlbumArtist)
			}
			if len(got.Artists) != 2 || got.Artists[0] != "Artist One" || got.Artists[1] != "Artist Two" {
				t.Fatalf("%s multi-artist corrupted: %v", f.ext, got.Artists)
			}
			if got.Date != "2021-08-14" {
				t.Fatalf("%s Date = %q, want preserved 2021-08-14", f.ext, got.Date)
			}
			if got.ISRC != "USRC17607839" {
				t.Fatalf("%s ISRC = %q, want preserved USRC17607839", f.ext, got.ISRC)
			}
			if len(got.Genres) != 1 || got.Genres[0] != "Synth-pop" {
				t.Fatalf("%s Genres = %v, want [Synth-pop]", f.ext, got.Genres)
			}
		})
	}
}

func TestBoundedBufferAndSubprocessTimeouts(t *testing.T) {
	var b boundedBuffer
	b.limit = 8
	n, err := b.Write([]byte("0123456789abcdef"))
	if err != nil || n != 16 || b.String() != "01234567" {
		t.Fatalf("boundedBuffer = (%d, %v, %q), want (16, nil, \"01234567\")", n, err, b.String())
	}
	if ffprobeCallTimeout <= 0 || ffprobeCallTimeout > 30*time.Second {
		t.Fatalf("unexpected ffprobeCallTimeout: %v", ffprobeCallTimeout)
	}
	if ffmpegCallTimeout < 2*time.Minute || ffmpegCallTimeout > 5*time.Minute {
		t.Fatalf("unexpected ffmpegCallTimeout: %v", ffmpegCallTimeout)
	}
}

func TestReadTagsFFprobeEmptyStderrIncludesDetails(t *testing.T) {
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "fake-ffprobe.sh")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatalf("write fake ffprobe: %v", err)
	}
	audioPath := filepath.Join(dir, "broken.m4a")
	if err := os.WriteFile(audioPath, []byte("not-a-real-m4a"), 0o600); err != nil {
		t.Fatalf("write fake m4a: %v", err)
	}

	backend := &FFmpegTagBackend{FFprobeBin: fakeBin}
	_, err := backend.ReadTags(context.Background(), audioPath)
	if err == nil {
		t.Fatal("expected error from failing ffprobe")
	}
	msg := err.Error()
	if strings.Contains(msg, "()") {
		t.Fatalf("expected non-empty error details instead of empty parens, got: %s", msg)
	}
	for _, want := range []string{"exit_code=1", "ext=.m4a", "size=14B", "no stderr"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("expected %q in error message, got: %s", want, msg)
		}
	}
}

func TestParseFFprobeOutputFallsBackToStreamDuration(t *testing.T) {
	var parsed ffprobeOutput
	parsed.Format.Duration = ""
	parsed.Streams = []struct {
		CodecType     string            `json:"codec_type"`
		Duration      string            `json:"duration"`
		SampleRate    string            `json:"sample_rate"`
		BitsPerRaw    string            `json:"bits_per_raw_sample"`
		BitsPerSample int               `json:"bits_per_sample"`
		Tags          map[string]string `json:"tags"`
	}{
		{CodecType: "audio", Duration: "12.345", SampleRate: "44100"},
	}
	tags := parseFFprobeOutput(parsed)
	if tags.DurationMS != 12345 {
		t.Fatalf("DurationMS = %d, want 12345", tags.DurationMS)
	}
}

func TestReadTagsValidAndTruncatedM4A(t *testing.T) {
	requireWorkerBinary(t, "ffmpeg")
	requireWorkerBinary(t, "ffprobe")

	dir := t.TempDir()
	validM4A := filepath.Join(dir, "valid.m4a")
	cmd := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:a", "aac", "-b:a", "128k",
		"-metadata", "title=M4A Test",
		"-metadata", "artist=Test Artist",
		validM4A,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate valid.m4a: %v (%s)", err, string(out))
	}

	backend := NewFFmpegTagBackend()
	tags, err := backend.ReadTags(context.Background(), validM4A)
	if err != nil {
		t.Fatalf("ReadTags(valid.m4a) error: %v", err)
	}
	if tags.DurationMS < 1500 {
		t.Fatalf("valid.m4a DurationMS = %d, want >= 1500", tags.DurationMS)
	}

	raw, err := os.ReadFile(validM4A)
	if err != nil {
		t.Fatalf("read valid.m4a: %v", err)
	}
	truncM4A := filepath.Join(dir, "truncated.m4a")
	cut := min(len(raw)/3, 1024)
	if err := os.WriteFile(truncM4A, raw[:cut], 0o600); err != nil {
		t.Fatalf("write truncated.m4a: %v", err)
	}
	if badTags, badErr := backend.ReadTags(context.Background(), truncM4A); badErr == nil && badTags.DurationMS > 0 {
		t.Fatalf("expected truncated.m4a to fail or have zero duration, got tags=%+v err=nil", badTags)
	}
}
