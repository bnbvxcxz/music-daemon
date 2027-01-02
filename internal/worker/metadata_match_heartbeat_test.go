package worker

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestMetadataMatchSkipHeartbeatLog(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	key := MetadataMatchAlbumKey("/music/Artist/Album/01.flac", "Album")
	b := &metadataMatchBatch{
		limit: 12,
		now:   now,
		cooldowns: map[string]MetadataMatchCooldownEntry{
			key: {Attempts: 1, CooldownUntil: now.Add(24 * time.Hour), UpdatedAt: now},
		},
	}
	b.evalGroup(context.Background(), &Worker{}, localAlbumGroup{
		key:    key,
		title:  "Album",
		artist: "Artist",
		tracks: []store.LibraryTrackRow{{ID: 1, Path: "/music/Artist/Album/01.flac"}},
	})
	b.evalGroup(context.Background(), &Worker{}, localAlbumGroup{
		key:        "/music/Artist/Dismissed/01.flac|dismissed",
		title:      "Dismissed",
		artist:     "Artist",
		allIgnored: true,
		tracks:     []store.LibraryTrackRow{{ID: 2, Path: "/music/Artist/Dismissed/01.flac", IgnoreMBMatching: true}},
	})
	if b.processed != 0 || b.sum.SkippedCooldown != 1 || b.sum.SkippedIgnored != 1 {
		t.Fatalf("unexpected batch state: processed=%d sum=%+v", b.processed, b.sum)
	}

	var buf bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(orig)

	(&Worker{}).recordMetadataMatchSummary(context.Background(), b.sum, now)
	got := buf.String()
	for _, want := range []string{"eligible=0", "cooldown=1", "dismissed=1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in heartbeat log, got %q", want, got)
		}
	}
}
