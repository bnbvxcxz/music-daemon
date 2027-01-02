package store

import (
	"context"
	"testing"
)

func TestStorageRollupsOrderingAndEmptyLibrary(t *testing.T) {
	ctx := context.Background()
	st := openTestPostgres(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	// Empty library edge case.
	totals, err := st.Tracks().GetStorageTotals(ctx)
	if err != nil {
		t.Fatalf("GetStorageTotals(empty): %v", err)
	}
	if totals.TotalBytes != 0 || totals.TrackCount != 0 || totals.AlbumCount != 0 || totals.ArtistCount != 0 {
		t.Fatalf("expected zero totals on empty library, got %+v", totals)
	}
	artists, err := st.Tracks().ListTopArtistsBySize(ctx, 20)
	if err != nil {
		t.Fatalf("ListTopArtistsBySize(empty): %v", err)
	}
	if len(artists) != 0 {
		t.Fatalf("expected 0 artists on empty library, got %d", len(artists))
	}
	albums, err := st.Tracks().ListTopAlbumsBySize(ctx, 20)
	if err != nil {
		t.Fatalf("ListTopAlbumsBySize(empty): %v", err)
	}
	if len(albums) != 0 {
		t.Fatalf("expected 0 albums on empty library, got %d", len(albums))
	}

	const (
		rgBig    = "33333333-3333-3333-3333-333333333333"
		rgSmall  = "44444444-4444-4444-4444-444444444444"
		relBig   = "11111111-1111-1111-1111-111111111111"
		relSmall = "22222222-2222-2222-2222-222222222222"
		artBig   = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	)

	// Seed referenced release_groups and releases to satisfy library_tracks_release_mbid_fkey.
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO release_groups (mbid, title) VALUES ($1, 'Big Album'), ($2, 'Small Album')`,
		rgBig, rgSmall); err != nil {
		t.Fatalf("insert release_groups: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO releases (mbid, release_group_mbid, title, artist_credit)
		VALUES ($1, $2, 'Big Album', 'Big Artist'), ($3, $4, 'Small Album', 'Small Artist')`,
		relBig, rgBig, relSmall, rgSmall); err != nil {
		t.Fatalf("insert releases: %v", err)
	}

	// Insert artist/album rows with distinct sizes and formats.
	rows := []struct {
		path, artist, artistMBID, album, relMBID, format string
		size                                             int64
		bitDepth, sampleRate, bitrate                    int
	}{
		{"/music/BigArtist/BigAlbum/01.flac", "Big Artist", artBig, "Big Album", relBig, "flac", 400 << 20, 24, 96000, 3200},
		{"/music/BigArtist/BigAlbum/02.flac", "Big Artist", artBig, "Big Album", relBig, "flac", 250 << 20, 24, 96000, 3100},
		{"/music/BigArtist/SideEP/01.mp3", "Big Artist", artBig, "Side EP", "", "mp3", 10 << 20, 0, 44100, 320},
		{"/music/SmallArtist/SmallAlbum/01.mp3", "Small Artist", "", "Small Album", relSmall, "mp3", 80 << 20, 0, 44100, 320},
		{"/music/ZeroArtist/ZeroAlbum/01.flac", "Zero Artist", "", "Zero Album", "", "flac", 0, 16, 44100, 0},
	}
	for i, r := range rows {
		var relArg any
		if r.relMBID != "" {
			relArg = r.relMBID
		}
		if _, err := st.DB().ExecContext(ctx, `
			INSERT INTO library_tracks (path, artist_credit, album_title, track_title, track_number, release_mbid, duration_ms)
			VALUES ($1, $2, $3, $4, $5, $6, 180000)`,
			r.path, r.artist, r.album, "Track", i+1, relArg); err != nil {
			t.Fatalf("insert track %s: %v", r.path, err)
		}
		if _, err := st.DB().ExecContext(ctx, `
			INSERT INTO library_track_meta (path, album_artist, album_artist_mbid, format, size_bytes, bit_depth, sample_rate, bitrate_kbps)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			r.path, r.artist, r.artistMBID, r.format, r.size, r.bitDepth, r.sampleRate, r.bitrate); err != nil {
			t.Fatalf("insert meta %s: %v", r.path, err)
		}
	}

	totals, err = st.Tracks().GetStorageTotals(ctx)
	if err != nil {
		t.Fatalf("GetStorageTotals: %v", err)
	}
	wantBytes := int64(740 << 20)
	if totals.TotalBytes != wantBytes || totals.TrackCount != 5 || totals.AlbumCount != 4 || totals.ArtistCount != 3 {
		t.Fatalf("unexpected totals: got %+v, want bytes=%d tracks=5 albums=4 artists=3", totals, wantBytes)
	}

	artists, err = st.Tracks().ListTopArtistsBySize(ctx, 10)
	if err != nil {
		t.Fatalf("ListTopArtistsBySize: %v", err)
	}
	if len(artists) != 3 {
		t.Fatalf("expected 3 artists, got %d", len(artists))
	}
	if artists[0].Name != "Big Artist" || artists[0].TotalBytes != 660<<20 || artists[0].AlbumCount != 2 || artists[0].TrackCount != 3 || artists[0].DominantFormat != "flac" || artists[0].ArtistMBID != artBig {
		t.Fatalf("unexpected top artist: %+v", artists[0])
	}
	if artists[1].Name != "Small Artist" || artists[1].TotalBytes != 80<<20 {
		t.Fatalf("unexpected second artist: %+v", artists[1])
	}
	if artists[2].Name != "Zero Artist" || artists[2].TotalBytes != 0 {
		t.Fatalf("unexpected third artist: %+v", artists[2])
	}

	albums, err = st.Tracks().ListTopAlbumsBySize(ctx, 10)
	if err != nil {
		t.Fatalf("ListTopAlbumsBySize: %v", err)
	}
	if len(albums) != 4 {
		t.Fatalf("expected 4 albums, got %d", len(albums))
	}
	if albums[0].Title != "Big Album" || albums[0].TotalBytes != 650<<20 || albums[0].TrackCount != 2 || albums[0].DirPath != "/music/BigArtist/BigAlbum" || albums[0].ReleaseMBID != relBig {
		t.Fatalf("unexpected top album: %+v", albums[0])
	}
	if albums[1].Title != "Small Album" || albums[1].TotalBytes != 80<<20 {
		t.Fatalf("unexpected second album: %+v", albums[1])
	}
}
