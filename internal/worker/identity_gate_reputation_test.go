// Package worker tests Chunk 2 identity gate, bitrate floor, album publish lock, and peer reputation.
package worker

import (
	"container/list"
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type bitrateStubChecker struct {
	probe StreamProbe
}

func (c bitrateStubChecker) VerifyStream(context.Context, string) (StreamProbe, error) {
	return c.probe, nil
}

func TestBitrateFloorAndSilenceExemption(t *testing.T) {
	dir := t.TempDir()
	lowFlac := filepath.Join(dir, "tiny.flac")
	if err := os.WriteFile(lowFlac, []byte("fLaC12345678"), 0o644); err != nil {
		t.Fatal(err)
	}
	v := &QuarantineValidator{Checker: bitrateStubChecker{probe: StreamProbe{
		HasAudioStream: true,
		DurationMS:     180000,
		Codec:          "flac",
		BitrateKbps:    24,
	}}}
	if _, err := v.ValidateWithContext(context.Background(), lowFlac, 180000, "Real Song"); !errors.Is(err, ErrImplausibleBitrate) {
		t.Fatalf("expected ErrImplausibleBitrate, got %v", err)
	}
	if _, err := v.ValidateWithContext(context.Background(), lowFlac, 180000, "Hidden Track [silence]"); err != nil {
		t.Fatalf("expected [silence] exemption to pass, got %v", err)
	}
}

func TestPostDownloadIdentityGate(t *testing.T) {
	rel := domain.Release{
		MBID:         "11111111-1111-4111-8111-111111111111",
		ArtistCredit: "Boris",
		Title:        "Pink",
	}
	tr := domain.TrackManifest{Position: 1, DiscNumber: 1, Title: "Farewell"}

	// Matching tags -> VERIFIED
	v, _ := VerifyStagedIdentity(rel, tr, tagger.AudioTags{
		AlbumArtist: "Boris",
		Artist:      "Boris",
		Album:       "Pink",
		Title:       "Farewell",
	})
	if v != IdentityVerified {
		t.Fatalf("expected VERIFIED, got %s", v)
	}

	// Conflicting artist & album -> CONFLICTED
	v, _ = VerifyStagedIdentity(rel, tr, tagger.AudioTags{
		AlbumArtist: "Completely Different Artist",
		Artist:      "Completely Different Artist",
		Album:       "Unrelated Album",
		Title:       "Wrong Track",
	})
	if v != IdentityConflicted {
		t.Fatalf("expected CONFLICTED, got %s", v)
	}

	// Ambiguous title with missing album -> AMBIGUOUS
	v, _ = VerifyStagedIdentity(rel, tr, tagger.AudioTags{
		Title: "Completely Unrelated Song Title",
	})
	if v != IdentityAmbiguous {
		t.Fatalf("expected AMBIGUOUS, got %s", v)
	}

	// Verify promoteStagedTrack quarantines conflicted staged file and refuses promotion.
	musicRoot := t.TempDir()
	stagingRoot := t.TempDir()
	quarantineRoot := t.TempDir()
	staged := filepath.Join(stagingRoot, "01 - Farewell.flac")
	if err := os.WriteFile(staged, []byte("fLaCaudio"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	tb := &memSeedTagger{
		tags: map[string]tagger.AudioTags{
			staged: {
				AlbumArtist: "Wrong Artist",
				Artist:      "Wrong Artist",
				Album:       "Wrong Album",
				Title:       "Wrong Track",
			},
		},
	}
	w := NewWorker(Config{
		MusicRoot:     musicRoot,
		StagingRoot:   stagingRoot,
		QuarantineDir: quarantineRoot,
	}, nil, nil, nil, nil, nil, tagger.New(guard, tb), guard, nil, nil, nil)

	if _, _, err := w.promoteStagedTrack(context.Background(), staged, rel, tr, "", false, nil); !errors.Is(err, ErrIdentityConflict) {
		t.Fatalf("expected ErrIdentityConflict from promoteStagedTrack, got %v", err)
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected conflicted staged file moved to quarantine, stat err=%v", err)
	}

	// Colliding titles inside the same release: reject track 1 when targeting track 2.
	colRel := domain.Release{
		MBID:         "11111111-1111-4111-8111-111111111111",
		Title:        "Boku mo Wakaran",
		ArtistCredit: "Bogdan Raczynski",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, ReleaseTrackMBID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Title: "[untitled]"},
			{DiscNumber: 1, Position: 2, ReleaseTrackMBID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Title: "[untitled]"},
		},
	}
	if gotV, _ := VerifyStagedIdentity(colRel, colRel.Tracks[1], tagger.AudioTags{
		Album:            "Boku mo Wakaran",
		Artist:           "Bogdan Raczynski",
		Title:            "[untitled]",
		TrackNumber:      1,
		DiscNumber:       1,
		ReleaseTrackMBID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
	}); gotV != IdentityConflicted {
		t.Fatalf("expected CONFLICTED for colliding ReleaseTrackMBID/track number, got %s", gotV)
	}
	if gotV, _ := VerifyStagedIdentity(colRel, colRel.Tracks[1], tagger.AudioTags{
		Album:       "Boku mo Wakaran",
		Artist:      "Bogdan Raczynski",
		Title:       "[untitled]",
		TrackNumber: 1,
		DiscNumber:  1,
	}); gotV != IdentityConflicted {
		t.Fatalf("expected CONFLICTED for colliding track position 1 when targeting 2, got %s", gotV)
	}
}

func TestAlbumPublishLockAndReputation(t *testing.T) {
	w := &Worker{}
	dir := filepath.Join(t.TempDir(), "Artist", "Album")
	var wg sync.WaitGroup
	inFlight := 0
	maxConcurrent := 0
	var checkMu sync.Mutex
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := w.lockAlbumDir(dir)
			checkMu.Lock()
			inFlight++
			if inFlight > maxConcurrent {
				maxConcurrent = inFlight
			}
			checkMu.Unlock()
			time.Sleep(5 * time.Millisecond)
			checkMu.Lock()
			inFlight--
			checkMu.Unlock()
			unlock()
		}()
	}
	wg.Wait()
	if maxConcurrent != 1 {
		t.Fatalf("expected per-album lock to serialize access (maxConcurrent=1), got %d", maxConcurrent)
	}

	// Nil-store safety for reputation helpers
	w.RecordRejectedSource(context.Background(), "k", "peer", "err", time.Hour)
	if w.IsSourceInCooldown(context.Background(), "k") {
		t.Fatalf("expected false with nil store")
	}
	w.RecordPeerOutcome(context.Background(), "peerA", false, true, "bad")
	if got := w.LoadCooldownPeers(context.Background()); len(got) != 0 {
		t.Fatalf("expected empty cooldown peers with nil store")
	}
}

func TestISRCResolutionAndIdentityGate(t *testing.T) {
	rel := domain.Release{
		MBID:         "11111111-1111-4111-8111-111111111111",
		Title:        "Test LP",
		ArtistCredit: "Artist A",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, RecordingMBID: "aaaa1111-1111-4111-8111-111111111111", Title: "Track One", ISRCs: []string{"USRC17607839"}},
			{DiscNumber: 1, Position: 2, RecordingMBID: "bbbb2222-2222-4222-8222-222222222222", Title: "Track Two", ISRCs: []string{"US-RC1-76-07840"}},
			{DiscNumber: 1, Position: 3, RecordingMBID: "cccc3333-3333-4333-8333-333333333333", Title: "Dup A", ISRCs: []string{"GBAYE0601498"}},
			{DiscNumber: 1, Position: 4, RecordingMBID: "dddd4444-4444-4444-8444-444444444444", Title: "Dup B", ISRCs: []string{"GBAYE0601498"}},
		},
	}

	// Unique ISRC resolves cleanly (with hyphen normalization).
	got, ok := ResolveISRCInRelease(rel, "US-RC1-76-07839")
	if !ok || got.Position != 1 {
		t.Fatalf("expected track 1 for USRC17607839, got ok=%v track=%+v", ok, got)
	}
	// Double-claimed ISRC must be rejected.
	if _, ok := ResolveISRCInRelease(rel, "GBAYE0601498"); ok {
		t.Fatalf("expected double-claimed ISRC GBAYE0601498 to not resolve uniquely")
	}
	// Off-release ISRC must not resolve.
	if _, ok := ResolveISRCInRelease(rel, "JPP300000001"); ok {
		t.Fatalf("expected off-release ISRC to not resolve")
	}

	// VerifyStagedIdentity uses ISRC when RecordingMBID is absent.
	if v, _ := VerifyStagedIdentity(rel, rel.Tracks[0], tagger.AudioTags{
		ISRC: "USRC17607839",
	}); v != IdentityVerified {
		t.Fatalf("expected VERIFIED for matching ISRC, got %s", v)
	}
	// ISRC belonging to track 2 when targeting track 1 -> CONFLICTED.
	if v, _ := VerifyStagedIdentity(rel, rel.Tracks[0], tagger.AudioTags{
		ISRC: "USRC17607840",
	}); v != IdentityConflicted {
		t.Fatalf("expected CONFLICTED for ISRC belonging to another track, got %s", v)
	}
}

func TestQuarantineHardeningHelpers(t *testing.T) {
	if got := parseFFmpegProgressUS("frame=0\nout_time_us=N/A\nout_time_us=1250000\nprogress=end\n"); got != 1250000 {
		t.Fatalf("parseFFmpegProgressUS = %d, want 1250000", got)
	}
	if got := parseFFmpegProgressUS("out_time_us=N/A\nprogress=end\n"); got != 0 {
		t.Fatalf("parseFFmpegProgressUS N/A = %d, want 0", got)
	}

	astatsOut := `
[Parsed_astats_3 @ 0x1] Overall
[Parsed_astats_3 @ 0x1] RMS level dB: -24.10
[Parsed_astats_7 @ 0x2] Overall
[Parsed_astats_7 @ 0x2] RMS level dB: -68.00
[Parsed_astats_10 @ 0x3] Overall
[Parsed_astats_10 @ 0x3] RMS level dB: -inf
`
	low, mid, high, ok := parseSinglePassAstatsRMS(astatsOut)
	if !ok || low != -24.10 || mid != -68.00 || high != -120 {
		t.Fatalf("parseSinglePassAstatsRMS = (%v, %v, %v, %v)", low, mid, high, ok)
	}

	// Verdict cache round-trip + LRU eviction.
	c := &streamVerdictCache{
		items: make(map[streamVerdictKey]*list.Element, 4),
		order: list.New(),
	}
	p := StreamProbe{HasAudioStream: true, DurationMS: 12000, Codec: "flac"}
	c.put("/tmp/a.flac", 100, 200, p, nil)
	gotP, hit, gotErr := c.get("/tmp/a.flac", 100, 200)
	if !hit || gotErr != nil || gotP.DurationMS != 12000 {
		t.Fatalf("verdict cache hit=%v err=%v probe=%+v", hit, gotErr, gotP)
	}
	if _, hit, _ := c.get("/tmp/a.flac", 101, 200); hit {
		t.Fatalf("expected cache miss on changed size")
	}

	// Missing ffmpeg/ffprobe binaries should be treated as unchecked (nil error), not ErrCorruptAudio.
	checked, err := runFFmpegDecodeSegment(context.Background(), "/nonexistent-ffmpeg-binary-xyz", "/tmp/nonexistent.flac", "", "")
	if checked || err != nil {
		t.Fatalf("expected unchecked (false, nil) for missing ffmpeg, got (%v, %v)", checked, err)
	}
	if _, pChecked, pErr := runFFprobeStream(context.Background(), "/nonexistent-ffprobe-binary-xyz", "/tmp/nonexistent.flac", false, 0); pChecked || pErr != nil {
		t.Fatalf("expected unchecked (false, nil) for missing ffprobe, got (%v, %v)", pChecked, pErr)
	}
}

func TestRecordCandidateFailureSinglePeerPenalty(t *testing.T) {
	var failureStepCalls int
	var quarIncArg int64
	state := &workerStubState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "slskd_peer_reputation") {
				failureStepCalls++
				if len(args) >= 3 {
					if v, ok := args[2].Value.(int64); ok {
						quarIncArg = v
					}
				}
				return []string{"failure_streak"}, [][]driver.Value{{int64(1)}}, nil
			}
			return []string{"id"}, nil, nil
		},
	}
	w := &Worker{st: openWorkerStubStore(t, state)}
	w.recordCandidateFailure(context.Background(), 42, "badpeer", "rel-mbid", errors.New("bad audio"), true)
	if failureStepCalls != 1 {
		t.Fatalf("RecordPeerFailureStep calls = %d, want 1", failureStepCalls)
	}
	if quarIncArg != 1 {
		t.Fatalf("quarInc = %d, want 1", quarIncArg)
	}
}

func TestSortScoredReleaseCandidatesUsesPeerSignals(t *testing.T) {
	cands := []scoredReleaseCandidate{
		{
			qRank:   1,
			verdict: judge.ReleaseVerdict{Fit: 1.0},
			folder:  slskd.FolderCandidate{Username: "slow-queued", HasFreeUploadSlot: false, QueueLength: 10, UploadSpeed: 500},
		},
		{
			qRank:   1,
			verdict: judge.ReleaseVerdict{Fit: 1.0},
			folder:  slskd.FolderCandidate{Username: "free-slow", HasFreeUploadSlot: true, QueueLength: 0, UploadSpeed: 100},
		},
		{
			qRank:   1,
			verdict: judge.ReleaseVerdict{Fit: 1.0},
			folder:  slskd.FolderCandidate{Username: "free-fast", HasFreeUploadSlot: true, QueueLength: 0, UploadSpeed: 2000},
		},
	}
	sortScoredReleaseCandidates(cands, map[string]int{
		"slow-queued": 1,
		"free-slow":   1,
		"free-fast":   1,
	})
	if cands[0].folder.Username != "free-fast" || cands[1].folder.Username != "free-slow" || cands[2].folder.Username != "slow-queued" {
		t.Fatalf("unexpected candidate order: %s, %s, %s", cands[0].folder.Username, cands[1].folder.Username, cands[2].folder.Username)
	}
}
