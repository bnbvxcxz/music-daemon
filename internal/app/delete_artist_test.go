package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestDeleteArtistRemovesArtistAndWritableLocalTracks(t *testing.T) {
	ctx := context.Background()
	st := openTestPostgres(t)

	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	roDir := filepath.Join(root, "readonly")
	stagingDir := filepath.Join(root, "staging")
	for _, d := range []string{musicDir, roDir, stagingDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writablePath := filepath.Join(musicDir, "Bladee", "Eversince", "01.flac")
	if err := os.MkdirAll(filepath.Dir(writablePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(writablePath, []byte("fake-flac-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	roPath := filepath.Join(roDir, "Bladee", "Archive", "01.flac")
	if err := os.MkdirAll(filepath.Dir(roPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roPath, []byte("ro-flac-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	const artistMBID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	if err := st.Artists().UpsertArtist(ctx, artistMBID, "Bladee", true); err != nil {
		t.Fatalf("UpsertArtist: %v", err)
	}
	tracks := []store.ScannedTrackInput{
		{
			Path:         writablePath,
			ArtistCredit: "Bladee",
			AlbumArtist:  "Bladee",
			AlbumTitle:   "Eversince",
			TrackTitle:   "Who Goes There",
			DiscNumber:   1,
			TrackNumber:  1,
			DurationMS:   180000,
			SizeBytes:    14,
			Format:       "flac",
			ReadOnly:     false,
		},
		{
			Path:         roPath,
			ArtistCredit: "Bladee",
			AlbumArtist:  "Bladee",
			AlbumTitle:   "Archive",
			TrackTitle:   "RO Track",
			DiscNumber:   1,
			TrackNumber:  1,
			DurationMS:   180000,
			SizeBytes:    12,
			Format:       "flac",
			ReadOnly:     true,
		},
	}
	if err := st.Tracks().PersistScannedTracks(ctx, tracks); err != nil {
		t.Fatalf("PersistScannedTracks: %v", err)
	}
	if err := st.Tracks().PersistScannedTrackMeta(ctx, tracks); err != nil {
		t.Fatalf("PersistScannedTrackMeta: %v", err)
	}
	if err := st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
		t.Fatalf("RefreshLibrarySummaries: %v", err)
	}

	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, []string{roDir})
	b := NewStoreBackend(ctx, st, nil, nil, guard)
	if err := st.State().Set(ctx, "staging_root", stagingDir); err != nil {
		t.Fatalf("State.Set staging_root: %v", err)
	}

	if err := b.DeleteArtist(ctx, artistMBID); err != nil {
		t.Fatalf("DeleteArtist: %v", err)
	}

	// Artist row must be deleted.
	if _, ok, err := st.Artists().GetArtist(ctx, artistMBID); err != nil {
		t.Fatalf("GetArtist: %v", err)
	} else if ok {
		t.Fatalf("expected artist %s to be deleted", artistMBID)
	}

	// Writable track file and DB row must be removed.
	if _, err := os.Stat(writablePath); !os.IsNotExist(err) {
		t.Fatalf("expected writable track file to be removed, stat err=%v", err)
	}
	// Read-only track file must remain untouched.
	if _, err := os.Stat(roPath); err != nil {
		t.Fatalf("expected read-only track file to remain untouched, err=%v", err)
	}
	remaining, err := st.Tracks().ListTracksByArtistNames(ctx, []string{"Bladee"})
	if err != nil {
		t.Fatalf("ListTracksByArtistNames: %v", err)
	}
	if len(remaining) != 1 || remaining[0].Path != roPath {
		t.Fatalf("expected only read-only track to remain, got %+v", remaining)
	}
}
