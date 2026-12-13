package matcher

import (
	"context"
	"testing"
)

func BenchmarkIdentityKey(b *testing.B) {
	for b.Loop() {
		_ = IdentityKey("Artist Name", "Album Title", "1", "01", "Track Title")
	}
}

func BenchmarkSplitCreditedArtists(b *testing.B) {
	ctx := context.Background()
	for b.Loop() {
		_ = SplitCreditedArtists(ctx, "Artist One feat. Artist Two; Artist Three", nil, nil, nil)
	}
}

func BenchmarkPairTracksWithFiles(b *testing.B) {
	edges := make([][]PairEdge, 12)
	for i := range edges {
		edges[i] = []PairEdge{{TrackIndex: i, FileIndex: i, Score: 1.0}}
	}
	for b.Loop() {
		_ = PairTracksWithFiles(edges, 12)
	}
}

func BenchmarkIdentityKey250k(b *testing.B) {
	const n = 250000
	artists := make([]string, n)
	albums := make([]string, n)
	titles := make([]string, n)
	for i := 0; i < n; i++ {
		artists[i] = "Artist Name"
		albums[i] = "Album Title"
		titles[i] = "Track Title"
	}
	b.ResetTimer()
	for b.Loop() {
		for i := 0; i < n; i++ {
			_ = IdentityKey(artists[i], albums[i], "1", "01", titles[i])
		}
	}
}

func BenchmarkSplitCreditedArtists250k(b *testing.B) {
	const n = 250000
	ctx := context.Background()
	credits := make([]string, n)
	for i := 0; i < n; i++ {
		if i%3 == 0 {
			credits[i] = "Artist One feat. Artist Two; Artist Three"
		} else {
			credits[i] = "Solo Artist"
		}
	}
	b.ResetTimer()
	for b.Loop() {
		for i := 0; i < n; i++ {
			_ = SplitCreditedArtists(ctx, credits[i], nil, nil, nil)
		}
	}
}

func TestHotPathAllocationBudgets(t *testing.T) {
	allocsID := testing.AllocsPerRun(50, func() {
		_ = IdentityKey("Artist Name", "Album Title", "1", "01", "Track Title")
	})
	if allocsID > 45 {
		t.Fatalf("IdentityKey allocs = %v, want <= 45", allocsID)
	}
	ctx := context.Background()
	allocsSplit := testing.AllocsPerRun(50, func() {
		_ = SplitCreditedArtists(ctx, "Artist One; Artist Two", nil, nil, nil)
	})
	if allocsSplit > 55 {
		t.Fatalf("SplitCreditedArtists allocs = %v, want <= 55", allocsSplit)
	}
}
