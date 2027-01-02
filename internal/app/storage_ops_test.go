package app

import (
	"testing"
)

func TestComputeStoragePercentAndStackedSegments(t *testing.T) {
	if got := ComputeStoragePercent(100, 0); got != 0 {
		t.Fatalf("expected 0%% when total is 0, got %v", got)
	}
	if got := ComputeStoragePercent(0, 100); got != 0 {
		t.Fatalf("expected 0%% when part is 0, got %v", got)
	}
	if got := ComputeStoragePercent(250, 1000); got != 25 {
		t.Fatalf("expected 25%%, got %v", got)
	}

	artists := []StorageArtistRow{
		{Name: "A1", TotalBytes: 500},
		{Name: "A2", TotalBytes: 300},
		{Name: "A3", TotalBytes: 200},
	}
	segs := BuildStackedStorageSegments(artists, 1000, 2)
	if len(segs) != 3 {
		t.Fatalf("expected 2 top + 1 Other segment, got %d", len(segs))
	}
	if segs[2].Label != "Other" || !segs[2].IsOther || segs[2].TotalBytes != 200 || segs[2].Percent != 20 {
		t.Fatalf("unexpected Other segment: %+v", segs[2])
	}
	if empty := BuildStackedStorageSegments(nil, 0, 15); len(empty) != 0 {
		t.Fatalf("expected empty segments for zero-byte library")
	}
}

func TestFilterAndSortStorageAlbums(t *testing.T) {
	albums := []StorageAlbumRow{
		{Title: "Big Played", TotalBytes: 700 << 20, TrackCount: 10, HasPlayCount: true, PlayCount: 5},
		{Title: "Big Unplayed", TotalBytes: 600 << 20, TrackCount: 12, HasPlayCount: true, PlayCount: 0},
		{Title: "Small Unplayed", TotalBytes: 100 << 20, TrackCount: 8, HasPlayCount: true, PlayCount: 0},
		{Title: "Small Played", TotalBytes: 50 << 20, TrackCount: 20, HasPlayCount: true, PlayCount: 50},
	}

	// Subsonic unconfigured: never_played and dead_weight fall back to "all".
	got, largeCnt, neverCnt, deadCnt := FilterAndSortStorageAlbums(albums, StorageQuery{Mode: "albums", Filter: "never_played", Sort: "size"}, false)
	if len(got) != 4 || largeCnt != 2 || neverCnt != 0 || deadCnt != 0 {
		t.Fatalf("unconfigured fallback failed: len=%d large=%d never=%d dead=%d", len(got), largeCnt, neverCnt, deadCnt)
	}

	// Large (> 500 MiB) filter.
	got, largeCnt, neverCnt, deadCnt = FilterAndSortStorageAlbums(albums, StorageQuery{Mode: "albums", Filter: "large", Sort: "size"}, true)
	if len(got) != 2 || largeCnt != 2 || neverCnt != 2 || deadCnt != 1 {
		t.Fatalf("large filter counts mismatch: len=%d large=%d never=%d dead=%d", len(got), largeCnt, neverCnt, deadCnt)
	}

	// Never played filter.
	got, _, _, _ = FilterAndSortStorageAlbums(albums, StorageQuery{Mode: "albums", Filter: "never_played", Sort: "size"}, true)
	if len(got) != 2 || got[0].Title != "Big Unplayed" || got[1].Title != "Small Unplayed" {
		t.Fatalf("never_played filter mismatch: %+v", got)
	}

	// Dead weight (0 Plays & > 500 MiB).
	got, _, _, _ = FilterAndSortStorageAlbums(albums, StorageQuery{Mode: "albums", Filter: "dead_weight", Sort: "size"}, true)
	if len(got) != 1 || got[0].Title != "Big Unplayed" {
		t.Fatalf("dead_weight filter mismatch: %+v", got)
	}

	// Sort by plays desc.
	got, _, _, _ = FilterAndSortStorageAlbums(albums, StorageQuery{Mode: "albums", Filter: "all", Sort: "plays"}, true)
	if got[0].Title != "Small Played" || got[0].PlayCount != 50 {
		t.Fatalf("sort by plays desc mismatch: first=%+v", got[0])
	}

	// Sort by tracks desc.
	got, _, _, _ = FilterAndSortStorageAlbums(albums, StorageQuery{Mode: "albums", Filter: "all", Sort: "tracks"}, true)
	if got[0].Title != "Small Played" || got[0].TrackCount != 20 {
		t.Fatalf("sort by tracks desc mismatch: first=%+v", got[0])
	}
}
