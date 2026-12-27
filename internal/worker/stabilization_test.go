package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

func TestQuarantineRejectsDisguisedCorruptAndMismatched(t *testing.T) {
	dir := t.TempDir()
	val := &QuarantineValidator{Checker: stubStreamChecker{probe: StreamProbe{HasAudioStream: true, DurationMS: 180000, Codec: "flac"}}}

	// 1. Disguised HTML error page with .flac extension.
	htmlFlac := filepath.Join(dir, "poison.flac")
	if err := os.WriteFile(htmlFlac, []byte("<!DOCTYPE html><html>404</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := val.Validate(context.Background(), htmlFlac, 180000); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("expected ErrUnsupportedMedia for HTML payload, got %v", err)
	}

	// 2. Disguised executable MZ payload.
	exeMp3 := filepath.Join(dir, "malware.mp3")
	if err := os.WriteFile(exeMp3, []byte("MZ\x90\x00\x03\x00\x00\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := val.Validate(context.Background(), exeMp3, 180000); !errors.Is(err, ErrUnsupportedMedia) {
		t.Fatalf("expected ErrUnsupportedMedia for MZ payload, got %v", err)
	}

	// 3. Zero-byte file.
	zeroFlac := filepath.Join(dir, "zero.flac")
	if err := os.WriteFile(zeroFlac, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := val.Validate(context.Background(), zeroFlac, 180000); !errors.Is(err, ErrCorruptAudio) {
		t.Fatalf("expected ErrCorruptAudio for zero-byte file, got %v", err)
	}

	// 4. Extreme duration mismatch (>50% and >30s off).
	validHeaderFlac := filepath.Join(dir, "short.flac")
	if err := os.WriteFile(validHeaderFlac, []byte("fLaC\x00\x00\x00\x22"), 0o644); err != nil {
		t.Fatal(err)
	}
	shortVal := &QuarantineValidator{Checker: stubStreamChecker{probe: StreamProbe{HasAudioStream: true, DurationMS: 10000, Codec: "flac"}}}
	if _, err := shortVal.Validate(context.Background(), validHeaderFlac, 240000); !errors.Is(err, ErrDurationMismatch) {
		t.Fatalf("expected ErrDurationMismatch, got %v", err)
	}

	// 5. Real ffmpeg/ffprobe verification on a valid generated FLAC.
	requireWorkerBinary(t, "ffmpeg")
	realFlac := filepath.Join(dir, "real.flac")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "1", realFlac).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generate: %v (%s)", err, out)
	}
	realVal := NewQuarantineValidator()
	if _, err := realVal.Validate(context.Background(), realFlac, 1000); err != nil {
		t.Fatalf("real valid FLAC rejected: %v", err)
	}
}

func TestAcquisitionPipelineMultiSourceFallthroughAndQuarantine(t *testing.T) {
	staging := t.TempDir()
	quarantine := t.TempDir()

	// Source 1 returns a poisoned HTML file; Source 2 returns a valid FLAC header file.
	src1 := &stubSource{
		name: "slskd",
		cands: []SourceCandidate{
			{SourceName: "slskd", Peer: "badpeer", CandidateID: "1", QualityTier: judge.TierFLACStandard, Score: 0.9},
		},
		payload: []byte("<html>not audio</html>"),
		ext:     ".flac",
	}
	src2 := &stubSource{
		name: "ytdlp",
		cands: []SourceCandidate{
			{SourceName: "ytdlp", CandidateID: "yt1", ExpectedDurationMS: 0, QualityTier: judge.TierOpus, Score: 0.7},
		},
		payload: []byte("OggS\x00\x02\x00\x00"),
		ext:     ".opus",
	}

	pipe := &AcquisitionPipeline{
		Sources:       []Source{src1, src2},
		Validator:     &QuarantineValidator{Checker: stubStreamChecker{probe: StreamProbe{HasAudioStream: true, DurationMS: 180000, Codec: "opus"}}},
		QuarantineDir: quarantine,
	}
	art, _, err := pipe.AcquireTrack(context.Background(), SourceRequest{
		ArtistName:         "Artist",
		Title:              "Song",
		ExpectedDurationMS: 180000,
		QualityProfile:     judge.DefaultQualityProfile(),
	}, staging)
	if err != nil {
		t.Fatalf("AcquireTrack failed: %v", err)
	}
	if art.SourceName != "ytdlp" {
		t.Fatalf("expected fallthrough to ytdlp, got %s", art.SourceName)
	}
	entries, _ := os.ReadDir(quarantine)
	if len(entries) != 1 {
		t.Fatalf("expected 1 quarantined file, got %d", len(entries))
	}
}

func TestUsageSchedulerSleepWindowAndActivity(t *testing.T) {
	loc := time.UTC
	base := time.Date(2026, 12, 11, 23, 0, 0, 0, loc) // inside 22:00-06:00
	sched := NewUsageScheduler(DefaultSleepConfig(), base)

	// Recent UI activity keeps mode active until IdleGraceMinutes elapses.
	if m := sched.Mode(base.Add(5 * time.Minute)); m != ScheduleModeActive {
		t.Fatalf("expected active within idle grace, got %s", m)
	}
	// After 20m idle inside 22:00-06:00 -> sleep mode.
	if m := sched.Mode(base.Add(20 * time.Minute)); m != ScheduleModeSleep {
		t.Fatalf("expected sleep after idle grace in window, got %s", m)
	}
	// Playback/scrobble activity overrides back to active.
	sched.SetNowPlaying(true)
	if m := sched.Mode(base.Add(25 * time.Minute)); m != ScheduleModeActive {
		t.Fatalf("expected active during now-playing, got %s", m)
	}
	sched.SetNowPlaying(false)
	// Outside sleep window (12:00) -> active unless manual sleep.
	noon := time.Date(2026, 12, 11, 12, 0, 0, 0, loc)
	if m := sched.Mode(noon); m != ScheduleModeActive {
		t.Fatalf("expected active at noon, got %s", m)
	}
	if !sched.ShouldRunHeavyJob(noon, true) {
		t.Fatal("manual trigger must always run immediately")
	}

	// Missed SetNowPlaying(false) expires after nowPlayingTTL so heavy jobs aren't starved forever.
	nowWall := time.Date(2026, 12, 11, 22, 0, 0, 0, time.UTC)
	schedTTL := NewUsageScheduler(SleepConfig{
		Enabled:          true,
		WindowStart:      "22:00",
		WindowEnd:        "06:00",
		IdleGraceMinutes: 5,
		Timezone:         "America/New_York",
	}, nowWall.Add(-time.Hour))
	schedTTL.nowPlayingTTL = 10 * time.Minute
	schedTTL.nowFn = func() time.Time { return nowWall }
	schedTTL.SetNowPlaying(true)
	// 07:30 UTC == 02:30 EST (inside 22:00-06:00 NY window, outside 22:00-06:00 UTC).
	nySleepTime := time.Date(2026, 12, 12, 7, 30, 0, 0, time.UTC)
	if m := schedTTL.Mode(nySleepTime); m != ScheduleModeActive {
		t.Fatalf("expected active while nowPlaying TTL is valid, got %s", m)
	}
	nowWall = nowWall.Add(11 * time.Minute)
	if m := schedTTL.Mode(nySleepTime); m != ScheduleModeSleep {
		t.Fatalf("expected sleep in America/New_York timezone after nowPlaying TTL expired, got %s", m)
	}
}

func TestReleasePreferencesSeederAuditUndoAndHygiene(t *testing.T) {
	// Release ranking by preferred country/media.
	ranked := RankReleases([]domain.Release{
		{MBID: "a", Country: "US", Format: "CD", Status: "Official"},
		{MBID: "b", Country: "JP", Format: "Digital Media", Status: "Official"},
	}, ReleasePreferences{PreferredCountries: []string{"JP"}, PreferredMedia: []string{"Digital Media"}})
	if ranked[0].MBID != "b" {
		t.Fatalf("expected JP Digital Media ranked first, got %s", ranked[0].MBID)
	}

	// Tracklist seeder works on read-only paths without mutating.
	roRoot := t.TempDir()
	rwRoot := t.TempDir()
	roTrack := filepath.Join(roRoot, "01.flac")
	rwTrack := filepath.Join(rwRoot, "01.flac")
	_ = os.WriteFile(roTrack, []byte("x"), 0o644)
	_ = os.WriteFile(rwTrack, []byte("x"), 0o644)
	guard := tagger.NewPathGuard([]string{rwRoot}, []string{roRoot})
	tb := &memSeedTagger{tags: map[string]tagger.AudioTags{
		roTrack: {Album: "OST", AlbumArtist: "Composer", Artist: "Composer", Title: "Boss", DiscNumber: 1, TrackNumber: 1, DurationMS: 125000},
	}}
	seed, err := GenerateTracklistSeed(context.Background(), []string{roTrack}, tb)
	if err != nil || len(seed.Tracks) != 1 || !strings.Contains(seed.TracklistText, "Boss (2:05)") {
		t.Fatalf("unexpected tracklist seed: %+v err=%v", seed, err)
	}

	// Audit log + safe move_back undo.
	movedDst := filepath.Join(rwRoot, "moved.flac")
	if err := tagger.MoveFile(context.Background(), rwTrack, movedDst, guard); err != nil {
		t.Fatal(err)
	}
	audit := NewAuditStore(nil)
	id, err := audit.Record(context.Background(), "move", movedDst, "organized", "move_back", MoveBackPayload{
		CurrentPath: movedDst, OriginalPath: rwTrack,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.Undo(context.Background(), id, guard, tb); err != nil {
		t.Fatalf("Audit Undo failed: %v", err)
	}
	if _, err := os.Stat(rwTrack); err != nil {
		t.Fatalf("expected file restored to %s: %v", rwTrack, err)
	}

	// Genre normalization & filename fallback & stats aggregation.
	norm := NormalizeGenres([]string{"hip hop", "dnb", "HIP HOP", "ambient", "jazz"}, DefaultHygieneConfig().GenreAliases, 3)
	if len(norm) != 3 || norm[0] != "Hip-Hop" || norm[1] != "Drum and Bass" || norm[2] != "Ambient" {
		t.Fatalf("unexpected normalized genres: %v", norm)
	}
	_, trk, art, tit := ParseFromFilename("/music/03 - Artist - Song.flac")
	if trk != 3 || art != "Artist" || tit != "Song" {
		t.Fatalf("unexpected ParseFromFilename: trk=%d art=%q tit=%q", trk, art, tit)
	}
	stats := AggregateLibraryStats(1, 1, 1, []StatTrackInput{{Format: "flac", Tier: judge.TierFLACStandard, Root: rwRoot, DurationMS: 120000, SizeBytes: 1024, Genres: norm, Year: 2024, Label: "Indie"}}, 2)
	if stats.Tracks != 1 || stats.QuarantinedCount != 2 || len(stats.TopGenres) != 3 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func BenchmarkCatalogStatsAndRanking(b *testing.B) {
	tracks := make([]StatTrackInput, 2000)
	for i := range tracks {
		tracks[i] = StatTrackInput{
			Path: fmt.Sprintf("/music/a/b/%02d.flac", i), Root: "/music", Format: "flac",
			Tier: judge.TierFLACStandard, DurationMS: 200000, SizeBytes: 25 << 20,
			Genres: []string{"Electronic", "Ambient"}, Year: 2020 + (i % 5), Label: "Warp",
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = AggregateLibraryStats(100, 250, 300, tracks, 0)
	}
}

type stubStreamChecker struct {
	probe StreamProbe
	err   error
}

func (s stubStreamChecker) VerifyStream(context.Context, string) (StreamProbe, error) {
	return s.probe, s.err
}

type stubSource struct {
	name    string
	cands   []SourceCandidate
	payload []byte
	ext     string
}

func (s *stubSource) Name() string { return s.name }
func (s *stubSource) Search(context.Context, SourceRequest) ([]SourceCandidate, error) {
	return s.cands, nil
}

func (s *stubSource) Fetch(_ context.Context, cand SourceCandidate, stagingDir string) (FetchedArtifact, error) {
	p := filepath.Join(stagingDir, s.name+"-"+cand.CandidateID+s.ext)
	if err := os.WriteFile(p, s.payload, 0o644); err != nil {
		return FetchedArtifact{}, err
	}
	return FetchedArtifact{StagedPath: p, Peer: cand.Peer, SourceName: s.name}, nil
}

type memSeedTagger struct {
	tags map[string]tagger.AudioTags
}

func (m *memSeedTagger) ReadTags(_ context.Context, p string) (tagger.AudioTags, error) {
	return m.tags[p], nil
}
func (m *memSeedTagger) WriteTags(context.Context, string, tagger.TagPatch) error { return nil }

type fakeBitrateTagBackend struct {
	tagsByPath map[string]tagger.AudioTags
}

func (f *fakeBitrateTagBackend) ReadTags(_ context.Context, p string) (tagger.AudioTags, error) {
	if t, ok := f.tagsByPath[p]; ok {
		return t, nil
	}
	return tagger.AudioTags{}, nil
}

func (f *fakeBitrateTagBackend) WriteTags(context.Context, string, tagger.TagPatch) error {
	return nil
}

func TestPromoteStagedTrackDoesNotClobberHigherBitrate(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	rel := domain.Release{Title: "Album", ArtistCredit: "Artist"}
	tr := domain.TrackManifest{DiscNumber: 1, Position: 1, Title: "Song", ArtistCredit: "Artist"}
	dstPath := tagger.FormatPathTemplate(musicRoot, tagger.DefaultPathRulesConfig().StandardTemplate, tagger.PathTemplateData{
		AlbumArtist: "Artist", Artist: "Artist", Album: "Album", Title: "Song", DiscNumber: 1, TrackNumber: 1,
	}, ".mp3")
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dstPath, []byte("HIGH_QUALITY_320"), 0o644); err != nil {
		t.Fatal(err)
	}

	stagedSrc := filepath.Join(stagingRoot, "low.mp3")
	if err := os.WriteFile(stagedSrc, []byte("LOW_128"), 0o644); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	tb := &fakeBitrateTagBackend{
		tagsByPath: map[string]tagger.AudioTags{
			dstPath:   {BitrateKbps: 320},
			stagedSrc: {BitrateKbps: 128},
		},
	}
	w := NewWorker(Config{MusicRoot: musicRoot, StagingRoot: stagingRoot}, nil, nil, nil, nil, nil, tagger.New(guard, tb), guard, nil, nil, nil)
	gotPath, _, err := w.promoteStagedTrack(context.Background(), stagedSrc, rel, tr, "", false, nil)
	if err != nil {
		t.Fatalf("promoteStagedTrack: %v", err)
	}
	if gotPath != dstPath {
		t.Fatalf("gotPath = %q, want %q", gotPath, dstPath)
	}
	data, _ := os.ReadFile(dstPath)
	if string(data) != "HIGH_QUALITY_320" {
		t.Fatalf("existing 320kbps file was clobbered: %q", string(data))
	}
}

func TestMergeCanonicalTracklistPseudoRelease(t *testing.T) {
	pseudo := domain.Release{
		MBID:             "11111111-1111-1111-1111-111111111111",
		ReleaseGroupMBID: "22222222-2222-2222-2222-222222222222",
		Title:            "Kimi no Na wa.",
		ArtistCredit:     "RADWIMPS",
		Status:           "Pseudo-Release",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "Yume Tourou", DurationMS: 0},
			{DiscNumber: 1, Position: 2, Title: "Zenzenzense", DurationMS: 0},
		},
	}
	if !NeedsCanonicalTracklist(pseudo) {
		t.Fatal("expected NeedsCanonicalTracklist=true for pseudo-release")
	}
	official := domain.Release{
		MBID:             "33333333-3333-3333-3333-333333333333",
		ReleaseGroupMBID: "22222222-2222-2222-2222-222222222222",
		Title:            "君の名は。",
		Status:           "Official",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, RecordingMBID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", Title: "夢灯籠", DurationMS: 131000},
			{DiscNumber: 1, Position: 2, RecordingMBID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", Title: "前前前世", DurationMS: 285000},
		},
	}
	merged := MergeCanonicalTracklist(pseudo, official)
	if merged.Title != "Kimi no Na wa." || merged.Status != "Pseudo-Release" {
		t.Fatalf("pseudo-release metadata overwritten: %+v", merged)
	}
	if merged.Tracks[0].RecordingMBID != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa" || merged.Tracks[0].DurationMS != 131000 {
		t.Fatalf("expected canonical recording MBID and duration, got %+v", merged.Tracks[0])
	}
	if len(merged.Tracks[0].Aliases) == 0 || merged.Tracks[0].Aliases[0] != "夢灯籠" {
		t.Fatalf("expected canonical title alias, got %+v", merged.Tracks[0].Aliases)
	}
}

func TestPromoteStagedTrackDisambiguatesIntraAlbumCollisions(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	_ = os.MkdirAll(musicRoot, 0o755)
	_ = os.MkdirAll(stagingRoot, 0o755)

	src1 := filepath.Join(stagingRoot, "t1.flac")
	src2 := filepath.Join(stagingRoot, "t2.flac")
	_ = os.WriteFile(src1, []byte("fLaCtrack1"), 0o644)
	_ = os.WriteFile(src2, []byte("fLaCtrack2"), 0o644)

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	tb := &memSeedTagger{tags: map[string]tagger.AudioTags{}}
	w := NewWorker(Config{
		MusicRoot:   musicRoot,
		StagingRoot: stagingRoot,
		PathRules: tagger.PathRulesConfig{
			StandardTemplate: "{{AlbumArtist}}/{{Album}}/{{Title}}",
		},
	}, nil, nil, nil, nil, nil, tagger.New(guard, tb), guard, nil, nil, nil)

	rel := domain.Release{Title: "Double", ArtistCredit: "Artist"}
	used := make(map[string]bool)
	dst1, created1, err := w.promoteStagedTrack(context.Background(), src1, rel, domain.TrackManifest{DiscNumber: 1, Position: 1, Title: "Intro"}, "", true, used)
	if err != nil || !created1 {
		t.Fatalf("track 1 promote failed: %v created=%v", err, created1)
	}
	dst2, created2, err := w.promoteStagedTrack(context.Background(), src2, rel, domain.TrackManifest{DiscNumber: 2, Position: 1, Title: "Intro"}, "", true, used)
	if err != nil || !created2 {
		t.Fatalf("track 2 promote failed: %v created=%v", err, created2)
	}
	if dst1 == dst2 {
		t.Fatalf("intra-album collision not disambiguated: %s", dst1)
	}
	b1, _ := os.ReadFile(dst1)
	b2, _ := os.ReadFile(dst2)
	if string(b1) != "fLaCtrack1" || string(b2) != "fLaCtrack2" {
		t.Fatalf("unexpected file contents: %q vs %q", string(b1), string(b2))
	}
}

type fallthroughMB struct {
	rel domain.Release
}

func (m *fallthroughMB) GetRelease(context.Context, string) (domain.Release, error) {
	return m.rel, nil
}

func (m *fallthroughMB) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return m.rel, nil
}

func (m *fallthroughMB) ListArtistReleaseGroups(context.Context, string) ([]domain.ReleaseGroup, error) {
	return nil, nil
}

type fallthroughSlskd struct {
	stagingRoot string
	deleted     []string
}

func (s *fallthroughSlskd) SearchAndPoll(context.Context, string, slskd.SearchOptions) (slskd.Search, error) {
	return slskd.Search{
		Responses: []slskd.SearchResponse{
			{
				Username: "badpeer",
				Files: []slskd.SearchFile{
					{Filename: "bad/TestArtist/TestAlbum/01 - Alpha.flac", Size: 15000000, BitRate: 1000, Length: 180},
					{Filename: "bad/TestArtist/TestAlbum/02 - Beta.flac", Size: 15000000, BitRate: 1000, Length: 180},
				},
			},
			{
				Username: "goodpeer",
				Files: []slskd.SearchFile{
					{Filename: "good/TestArtist/TestAlbum/01 - Alpha.flac", Size: 15000000, BitRate: 1000, Length: 180},
					{Filename: "good/TestArtist/TestAlbum/02 - Beta.flac", Size: 15000000, BitRate: 1000, Length: 180},
				},
			},
		},
	}, nil
}

func (s *fallthroughSlskd) EnqueueBatch(_ context.Context, username string, files []slskd.EnqueueFile) (slskd.EnqueueResult, error) {
	var trs []slskd.Transfer
	for i, f := range files {
		trs = append(trs, slskd.Transfer{ID: fmt.Sprintf("%s-%d", username, i), Filename: f.Filename})
	}
	return slskd.EnqueueResult{Transfers: trs}, nil
}

func (s *fallthroughSlskd) WaitForTransfers(context.Context, string, []string) ([]slskd.Transfer, error) {
	return nil, nil
}

func (s *fallthroughSlskd) DeleteTransfer(_ context.Context, _ string, id string, _ bool) error {
	s.deleted = append(s.deleted, id)
	return nil
}

func (s *fallthroughSlskd) TranslatePath(remotePath string) (string, error) {
	return filepath.Join(s.stagingRoot, filepath.FromSlash(remotePath)), nil
}

type selectiveStreamChecker struct {
	badFile string
}

func (c selectiveStreamChecker) VerifyStream(_ context.Context, path string) (StreamProbe, error) {
	if strings.Contains(path, c.badFile) {
		return StreamProbe{}, errors.New("corrupt stream")
	}
	return StreamProbe{HasAudioStream: true, DurationMS: 180000, Codec: "flac"}, nil
}

func TestHandleReleaseAcquireFallthroughAndRollback(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	quarantineDir := filepath.Join(root, "quarantine")
	for _, d := range []string{
		musicRoot,
		filepath.Join(stagingRoot, "bad", "TestArtist", "TestAlbum"),
		filepath.Join(stagingRoot, "good", "TestArtist", "TestAlbum"),
		quarantineDir,
	} {
		_ = os.MkdirAll(d, 0o755)
	}
	// badpeer has track 1 valid and track 2 poisoned (HTML error page).
	_ = os.WriteFile(filepath.Join(stagingRoot, "bad/TestArtist/TestAlbum/01 - Alpha.flac"), []byte("fLaCbad1"), 0o644)
	_ = os.WriteFile(filepath.Join(stagingRoot, "bad/TestArtist/TestAlbum/02 - Beta.flac"), []byte("<!DOCTYPE html>poison"), 0o644)
	// goodpeer has both valid.
	_ = os.WriteFile(filepath.Join(stagingRoot, "good/TestArtist/TestAlbum/01 - Alpha.flac"), []byte("fLaCgood1"), 0o644)
	_ = os.WriteFile(filepath.Join(stagingRoot, "good/TestArtist/TestAlbum/02 - Beta.flac"), []byte("fLaCgood2"), 0o644)

	rel := domain.Release{
		MBID:         "44444444-4444-4444-4444-444444444444",
		Title:        "TestAlbum",
		ArtistCredit: "TestArtist",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "Alpha", DurationMS: 180000},
			{DiscNumber: 1, Position: 2, Title: "Beta", DurationMS: 180000},
		},
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot, quarantineDir}, nil)
	tb := &memSeedTagger{tags: map[string]tagger.AudioTags{}}
	w := NewWorker(
		Config{MusicRoot: musicRoot, StagingRoot: stagingRoot, QuarantineDir: quarantineDir},
		nil, nil,
		&fallthroughMB{rel: rel},
		&fallthroughSlskd{stagingRoot: stagingRoot},
		nil,
		tagger.New(guard, tb),
		guard, nil, nil, nil,
	)
	w.SetValidator(&QuarantineValidator{Checker: selectiveStreamChecker{badFile: "bad/TestArtist/TestAlbum/02"}})

	err := w.handleReleaseAcquire(context.Background(), ReleaseAcquirePayload{ReleaseMBID: rel.MBID})
	if err != nil {
		t.Fatalf("expected fallthrough to goodpeer to succeed, got: %v", err)
	}
	t1 := filepath.Join(musicRoot, "TestArtist", "TestAlbum", "01 - Alpha.flac")
	t2 := filepath.Join(musicRoot, "TestArtist", "TestAlbum", "02 - Beta.flac")
	b1, err := os.ReadFile(t1)
	if err != nil || string(b1) != "fLaCgood1" {
		t.Fatalf("expected goodpeer track 1 (rolled back badpeer), got %q err=%v", string(b1), err)
	}
	b2, err := os.ReadFile(t2)
	if err != nil || string(b2) != "fLaCgood2" {
		t.Fatalf("expected goodpeer track 2, got %q err=%v", string(b2), err)
	}
}

type fakeYtdlpFallback struct {
	content []byte
}

func (y *fakeYtdlpFallback) DownloadRecording(_ context.Context, _ matcher.TrackRequest, _ ytdlp.QueryContext, outDir string) (ytdlp.DownloadOutcome, error) {
	_ = os.MkdirAll(outDir, 0o755)
	p := filepath.Join(outDir, "fallback.opus")
	if err := os.WriteFile(p, y.content, 0o644); err != nil {
		return ytdlp.DownloadOutcome{}, err
	}
	return ytdlp.DownloadOutcome{FilePath: p}, nil
}

type singleBadSlskd struct {
	stagingRoot string
}

func (s *singleBadSlskd) SearchAndPoll(context.Context, string, slskd.SearchOptions) (slskd.Search, error) {
	return slskd.Search{
		Responses: []slskd.SearchResponse{
			{
				Username: "poisonpeer",
				Files: []slskd.SearchFile{
					{Filename: "poison/Track.flac", Size: 15000000, BitRate: 1000, Length: 180},
				},
			},
		},
	}, nil
}

func (s *singleBadSlskd) EnqueueBatch(context.Context, string, []slskd.EnqueueFile) (slskd.EnqueueResult, error) {
	return slskd.EnqueueResult{Transfers: []slskd.Transfer{{ID: "t1"}}}, nil
}

func (s *singleBadSlskd) WaitForTransfers(context.Context, string, []string) ([]slskd.Transfer, error) {
	return nil, nil
}
func (s *singleBadSlskd) DeleteTransfer(context.Context, string, string, bool) error { return nil }
func (s *singleBadSlskd) TranslatePath(remotePath string) (string, error) {
	return filepath.Join(s.stagingRoot, filepath.FromSlash(remotePath)), nil
}

func TestHandleRecordingAcquireSlskdQuarantineFallthroughToYtdlp(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	quarantineDir := filepath.Join(root, "quarantine")
	for _, d := range []string{musicRoot, filepath.Join(stagingRoot, "poison"), quarantineDir} {
		_ = os.MkdirAll(d, 0o755)
	}
	_ = os.WriteFile(filepath.Join(stagingRoot, "poison/Track.flac"), []byte("<!DOCTYPE html>bad"), 0o644)

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot, quarantineDir}, nil)
	tb := &memSeedTagger{tags: map[string]tagger.AudioTags{}}
	w := NewWorker(
		Config{MusicRoot: musicRoot, StagingRoot: stagingRoot, QuarantineDir: quarantineDir},
		nil, nil, nil,
		&singleBadSlskd{stagingRoot: stagingRoot},
		&fakeYtdlpFallback{content: []byte("OggSgoodopus")},
		tagger.New(guard, tb),
		guard, nil, nil, nil,
	)
	w.SetValidator(&QuarantineValidator{Checker: stubStreamChecker{probe: StreamProbe{HasAudioStream: true, DurationMS: 180000, Codec: "opus"}}})

	err := w.handleRecordingAcquire(context.Background(), RecordingAcquirePayload{
		ArtistName: "Artist",
		Title:      "Track",
		DurationMS: 180000,
	})
	if err != nil {
		t.Fatalf("expected fallthrough to ytdlp to succeed, got: %v", err)
	}
	dst := filepath.Join(musicRoot, "Artist", "Singles", "01 - Track.opus")
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("expected ytdlp fallback track at %s: %v", dst, err)
	}
}
