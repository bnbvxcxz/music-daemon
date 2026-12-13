// Package worker tests Chunk 2 identity gate, bitrate floor, album publish lock, and peer reputation.
package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type bitrateStubChecker struct {
	probe StreamProbe
}

func (c bitrateStubChecker) VerifyStream(context.Context, string) (StreamProbe, error) {
	return c.probe, nil
}

func TestChunk2BitrateFloorAndSilenceExemption(t *testing.T) {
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

func TestChunk2PostDownloadIdentityGate(t *testing.T) {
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

func TestChunk2AlbumPublishLockAndReputation(t *testing.T) {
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
