package app

import (
	"context"
	"testing"
	"time"
)

func TestBuildPageMetaRangeAndClamp(t *testing.T) {
	pg := BuildPageMeta(2, 25, 60)
	if pg.Start != 26 || pg.End != 50 || pg.TotalPages != 3 || !pg.HasPrev || !pg.HasNext {
		t.Fatalf("unexpected page 2 meta: %+v", pg)
	}
	last := BuildPageMeta(99, 25, 60)
	if last.Page != 3 || last.Start != 51 || last.End != 60 || last.HasNext {
		t.Fatalf("unexpected last page meta: %+v", last)
	}
	empty := BuildPageMeta(1, 50, 0)
	if empty.Start != 0 || empty.End != 0 || empty.TotalPages != 1 || empty.HasPrev || empty.HasNext {
		t.Fatalf("unexpected empty page meta: %+v", empty)
	}
}

func TestGroupCutoffTracksByAlbum(t *testing.T) {
	b := &StoreBackend{}
	tracks := []LibraryTrackRow{
		{
			TrackRow:    TrackRow{ID: 1, Title: "Track 1", AlbumTitle: "Album A", ArtistCredit: "Artist A", QualityLabel: "MP3 320k", Path: "/music/a/01.mp3", ReleaseMBID: "11111111-1111-4111-8111-111111111111"},
			AlbumArtist: "Artist A",
		},
		{
			TrackRow:    TrackRow{ID: 2, Title: "Track 2", AlbumTitle: "Album A", ArtistCredit: "Artist A", QualityLabel: "MP3 128k", Path: "/music/a/02.mp3", ReleaseMBID: "11111111-1111-4111-8111-111111111111"},
			AlbumArtist: "Artist A",
		},
		{
			TrackRow:    TrackRow{ID: 3, Title: "Track 3", AlbumTitle: "Album B", ArtistCredit: "Artist B", QualityLabel: "MP3 192k", Path: "/music/b/01.mp3"},
			AlbumArtist: "Artist B",
		},
	}
	groups := b.groupCutoffTracksByAlbum(tracks)
	if len(groups) != 2 {
		t.Fatalf("expected 2 album groups, got %d", len(groups))
	}
	if groups[0].AlbumTitle != "Album A" || groups[0].TrackCount != 2 || groups[0].LowestQuality != "MP3 128k" {
		t.Fatalf("unexpected first group: %+v", groups[0])
	}
	if len(groups[0].TrackIDs) != 2 {
		t.Fatalf("expected 2 track IDs in first group, got %d", len(groups[0].TrackIDs))
	}
}

func TestGetActivityCutoffCountParity(t *testing.T) {
	b := &StoreBackend{
		lib: librarySnapshotCache{
			belowCutoff: ttlEntry[int]{val: 18838, cachedAt: time.Now(), valid: true},
			snapshot: &librarySnapshot{
				allTracks: []LibraryTrackRow{
					{TrackRow: TrackRow{ID: 1, Title: "Low Track", AlbumTitle: "Alpha", ArtistCredit: "Beta", NeedsUpgrade: true, QualityLabel: "MP3 128k", Path: "/m/1.mp3"}},
					{TrackRow: TrackRow{ID: 2, Title: "Other Track", AlbumTitle: "Gamma", ArtistCredit: "Delta", NeedsUpgrade: true, QualityLabel: "MP3 192k", Path: "/m/2.mp3"}},
				},
			},
		},
	}
	ctx := context.Background()
	qView, err := b.GetActivity(ctx, "queue", "")
	if err != nil {
		t.Fatalf("GetActivity queue: %v", err)
	}
	cView, err := b.GetActivity(ctx, "cutoff", "")
	if err != nil {
		t.Fatalf("GetActivity cutoff: %v", err)
	}
	if qView.CutoffCount != 18838 || cView.CutoffCount != 18838 {
		t.Fatalf("expected CutoffCount=18838 on both queue and cutoff tabs, got queue=%d cutoff=%d", qView.CutoffCount, cView.CutoffCount)
	}
	fView, err := b.GetActivity(ctx, "cutoff", "alpha")
	if err != nil {
		t.Fatalf("GetActivity filtered cutoff: %v", err)
	}
	if fView.CutoffCount != 1 || len(fView.CutoffUnmet) != 1 || len(fView.CutoffAlbums) != 1 {
		t.Fatalf("expected filtered cutoff count=1, got count=%d tracks=%d albums=%d", fView.CutoffCount, len(fView.CutoffUnmet), len(fView.CutoffAlbums))
	}
}
