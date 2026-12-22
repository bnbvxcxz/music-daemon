// Package worker tests for Chunk 3 recording reuse and upgrade sidecar preservation.
package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubUpgradeTagBackend struct{}

func (s *stubUpgradeTagBackend) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	ext := filepath.Ext(path)
	if ext == ".flac" {
		return tagger.AudioTags{
			Title:       "Song",
			Artist:      "Artist",
			Album:       "Album",
			AlbumArtist: "Artist",
			DiscNumber:  1,
			TrackNumber: 1,
			DurationMS:  180000,
			BitDepth:    16,
			SampleRate:  44100,
		}, nil
	}
	return tagger.AudioTags{
		Title:       "Song",
		Artist:      "Artist",
		Album:       "Album",
		AlbumArtist: "Artist",
		DiscNumber:  1,
		TrackNumber: 1,
		DurationMS:  180000,
		BitrateKbps: 192,
	}, nil
}

func (s *stubUpgradeTagBackend) WriteTags(_ context.Context, _ string, _ tagger.TagPatch) error {
	return nil
}

func TestPromoteStagedTrackPreservesLRCSidecarOnQualityUpgrade(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	guard := &tagger.PathGuard{WritableRoots: []string{musicRoot, stagingRoot}}
	tgr := tagger.New(guard, &stubUpgradeTagBackend{})
	rules := tagger.DefaultPathRulesConfig()

	w := NewWorker(Config{
		MusicRoot:      musicRoot,
		StagingRoot:    stagingRoot,
		PathRules:      rules,
		QualityProfile: judge.DefaultQualityProfile(),
	}, nil, nil, nil, nil, nil, tgr, guard, nil, nil, nil)

	rel := domain.Release{
		MBID:         "11111111-1111-1111-1111-111111111111",
		Title:        "Album",
		ArtistCredit: "Artist",
	}
	tr := domain.TrackManifest{
		DiscNumber:    1,
		Position:      1,
		Title:         "Song",
		ArtistCredit:  "Artist",
		RecordingMBID: "22222222-2222-2222-2222-222222222222",
	}

	albumDir := filepath.Join(musicRoot, "Artist", "Album")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldMP3 := filepath.Join(albumDir, "01 - Song.mp3")
	oldLRC := filepath.Join(albumDir, "01 - Song.lrc")
	if err := os.WriteFile(oldMP3, []byte("old-mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldLRC, []byte("[00:01.00] Hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	stagedFLAC := filepath.Join(stagingRoot, "01 - Song.flac")
	if err := os.WriteFile(stagedFLAC, []byte("new-flac"), 0o644); err != nil {
		t.Fatal(err)
	}

	dstPath, _, err := w.promoteStagedTrack(context.Background(), stagedFLAC, rel, tr, "", false, nil)
	if err != nil {
		t.Fatalf("promoteStagedTrack failed: %v", err)
	}
	expectedFLAC := filepath.Join(albumDir, "01 - Song.flac")
	if dstPath != expectedFLAC {
		t.Fatalf("expected %s, got %s", expectedFLAC, dstPath)
	}
	if _, err := os.Stat(expectedFLAC); err != nil {
		t.Fatalf("expected promoted flac at %s: %v", expectedFLAC, err)
	}
	if _, err := os.Stat(oldMP3); !os.IsNotExist(err) {
		t.Fatalf("expected superseded mp3 %s to be removed", oldMP3)
	}
	if data, err := os.ReadFile(oldLRC); err != nil || string(data) != "[00:01.00] Hello" {
		t.Fatalf("expected .lrc sidecar preserved, got err=%v data=%q", err, string(data))
	}
}

func TestReclaimCanonicalTrackPathSuffixAndCollision(t *testing.T) {
	dir := t.TempDir()
	guard := tagger.NewPathGuard([]string{dir}, nil)

	// 1. Suffix reclaim: "07 - Title (2).flac" -> "07 - Title.flac" when canonical is absent.
	suffixed := filepath.Join(dir, "07 - Title (2).flac")
	canonical := filepath.Join(dir, "07 - Title.flac")
	if err := os.WriteFile(suffixed, []byte("upgraded-flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := reclaimCanonicalTrackPath(suffixed, guard)
	if got != canonical {
		t.Fatalf("reclaimCanonicalTrackPath = %q, want %q", got, canonical)
	}
	if _, err := os.Stat(suffixed); !os.IsNotExist(err) {
		t.Fatalf("expected suffixed path %s to be unlinked", suffixed)
	}
	if data, err := os.ReadFile(canonical); err != nil || string(data) != "upgraded-flac" {
		t.Fatalf("expected canonical file content preserved, err=%v data=%q", err, string(data))
	}

	// 2. Collision preservation: if canonical already exists, keep suffixed and do not overwrite.
	if err := os.WriteFile(canonical, []byte("existing-keeper"), 0o644); err != nil {
		t.Fatal(err)
	}
	suffixed2 := filepath.Join(dir, "07 - Title (2).flac")
	if err := os.WriteFile(suffixed2, []byte("other-track"), 0o644); err != nil {
		t.Fatal(err)
	}
	got2 := reclaimCanonicalTrackPath(suffixed2, guard)
	if got2 != suffixed2 {
		t.Fatalf("expected collision to keep %q, got %q", suffixed2, got2)
	}
	if data, err := os.ReadFile(canonical); err != nil || string(data) != "existing-keeper" {
		t.Fatalf("existing canonical file was modified: err=%v data=%q", err, string(data))
	}
}

type spyBudgetSlskdClient struct {
	queries []string
}

func (s *spyBudgetSlskdClient) SearchAndPoll(_ context.Context, query string, _ slskd.SearchOptions) (slskd.Search, error) {
	s.queries = append(s.queries, query)
	return slskd.Search{
		Responses: []slskd.SearchResponse{
			{
				Username: "somepeer",
				Files: []slskd.SearchFile{
					{Filename: "Artist/Album/01 - Unrelated.mp3", BitRate: 128, Size: 1000},
				},
			},
		},
	}, nil
}

func (s *spyBudgetSlskdClient) EnqueueBatch(context.Context, string, []slskd.EnqueueFile) (slskd.EnqueueResult, error) {
	return slskd.EnqueueResult{}, nil
}

func (s *spyBudgetSlskdClient) WaitForTransfers(context.Context, string, []string) ([]slskd.Transfer, error) {
	return nil, nil
}

func (s *spyBudgetSlskdClient) DeleteTransfer(context.Context, string, string, bool) error {
	return nil
}

func (s *spyBudgetSlskdClient) TranslatePath(remotePath string) (string, error) {
	return remotePath, nil
}

func TestAurralIssueParityHelpers(t *testing.T) {
	// 1. Self-hosted ListenBrainz URL resolver (#2486).
	if got := ResolveListenBrainzURL("", "alice"); got != "https://api.listenbrainz.org/1/user/alice/listens?count=25" {
		t.Fatalf("default ResolveListenBrainzURL = %q", got)
	}
	if got := ResolveListenBrainzURL("http://listenbrainz.lan:8000/", "alice"); got != "http://listenbrainz.lan:8000/1/user/alice/listens?count=25" {
		t.Fatalf("self-hosted ResolveListenBrainzURL = %q", got)
	}

	// 2. slskd fallback budget guard skips broad/wildcard tiers once responses exist and caps at 4 queries (#2658).
	spy := &spyBudgetSlskdClient{}
	w := NewWorker(Config{}, nil, nil, nil, spy, nil, nil, nil, nil, nil, nil)
	rel := domain.Release{
		MBID:         "11111111-1111-4111-8111-111111111111",
		ArtistCredit: "Bogdan Raczynski",
		Title:        "Boku mo Wakaran",
		ReleaseDate:  "1999",
		Tracks:       []domain.TrackManifest{{DiscNumber: 1, Position: 1, Title: "Untitled"}},
	}
	cache := make(map[string]slskd.Search)
	var failed []string
	_, _, _, _ = w.tryAcquireRelease(context.Background(), ReleaseAcquirePayload{}, rel, "", spy, judge.DefaultQualityProfile(), &failed, cache, HygieneConfig{})
	if len(spy.queries) > 4 {
		t.Fatalf("expected <= 4 slskd queries executed, got %d (%v)", len(spy.queries), spy.queries)
	}
	for _, q := range spy.queries {
		if strings.Contains(q, "*") {
			t.Fatalf("expected wildcard query skipped when normal query got responses, ran %q", q)
		}
	}

	// 3. Cross-release file reuse copies & re-tags owned file into target release folder without modifying source (#2640).
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	srcDir := filepath.Join(musicRoot, "Artist", "Single")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(srcDir, "01 - Track.flac")
	if err := os.WriteFile(srcFile, []byte("fLaCcopy"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	wCopy := NewWorker(Config{
		MusicRoot:   musicRoot,
		StagingRoot: stagingRoot,
		PathRules:   tagger.DefaultPathRulesConfig(),
	}, nil, nil, nil, nil, nil, tagger.New(guard, &stubUpgradeTagBackend{}), guard, nil, nil, nil)

	targetRel := domain.Release{
		MBID:         "33333333-3333-4333-8333-333333333333",
		ArtistCredit: "Artist",
		Title:        "Compilation Album",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, RecordingMBID: "44444444-4444-4444-8444-444444444444", Title: "Song", ArtistCredit: "Artist"},
		},
	}
	copied, err := wCopy.copyExistingTracksIntoRelease(context.Background(), targetRel, []string{srcFile}, HygieneConfig{})
	if err != nil || len(copied) != 1 || copied[0] == srcFile {
		t.Fatalf("copyExistingTracksIntoRelease = (%v, %v)", copied, err)
	}
	if _, err := os.Stat(srcFile); err != nil {
		t.Fatalf("expected original source preserved at %s: %v", srcFile, err)
	}
	if _, err := os.Stat(copied[0]); err != nil {
		t.Fatalf("expected copied target at %s: %v", copied[0], err)
	}
}
