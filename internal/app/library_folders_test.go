package app

import (
	"context"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestPopulateLibraryFoldersFromDirCounts(t *testing.T) {
	guard := tagger.NewPathGuard([]string{"/music", "/staging"}, []string{"/music-ro"})
	b := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	b.SetDirectoryConfig(DirectoryConfig{
		MusicRoot:     "/music",
		StagingRoot:   "/staging",
		ReadOnlyRoots: []string{"/music-ro"},
	})

	dirs := []store.FolderDirCount{
		{Dir: "/music/Artist A/Album 1", TrackCount: 10, FirstTrackID: 1, SampleAlbum: "Album 1", SampleArtist: "Artist A"},
		{Dir: "/music/Artist A/Album 2", TrackCount: 8, FirstTrackID: 11, SampleAlbum: "Album 2", SampleArtist: "Artist A"},
		{Dir: "/music-ro/OST/Game", TrackCount: 25, FirstTrackID: 20, SampleAlbum: "Game OST", SampleArtist: "Composer"},
	}

	// 1. Root level shows both configured roots with aggregated counts and no thumbnails.
	var rootView LibraryView
	b.PopulateLibraryFoldersFromDirCounts(context.Background(), &rootView, LibraryQuery{Tab: "folders"}, dirs)
	if len(rootView.Folders) != 2 {
		t.Fatalf("expected 2 root folders, got %d (%+v)", len(rootView.Folders), rootView.Folders)
	}
	if len(rootView.FolderBreadcrumbs) != 1 || rootView.FolderBreadcrumbs[0].Name != "Roots" {
		t.Fatalf("unexpected root breadcrumbs: %+v", rootView.FolderBreadcrumbs)
	}
	for _, f := range rootView.Folders {
		if f.SampleCoverURL != "" {
			t.Fatalf("expected lightweight Folders without cover URL, got %q", f.SampleCoverURL)
		}
	}

	// 2. Nested drill-down into /music/Artist A shows Album 1 and Album 2 with breadcrumbs.
	var nestedView LibraryView
	b.PopulateLibraryFoldersFromDirCounts(context.Background(), &nestedView, LibraryQuery{Tab: "folders", FolderPath: "/music/Artist A"}, dirs)
	if len(nestedView.Folders) != 2 || nestedView.Folders[0].Name != "Album 1" || nestedView.Folders[1].Name != "Album 2" {
		t.Fatalf("unexpected nested folders: %+v", nestedView.Folders)
	}
	if len(nestedView.FolderBreadcrumbs) != 3 || nestedView.FolderBreadcrumbs[2].Path != "/music/Artist A" {
		t.Fatalf("unexpected nested breadcrumbs: %+v", nestedView.FolderBreadcrumbs)
	}

	// 3. Direct album dir renders album row without thumbnails.
	var albumView LibraryView
	b.PopulateLibraryFoldersFromDirCounts(context.Background(), &albumView, LibraryQuery{Tab: "folders", FolderPath: "/music/Artist A/Album 1"}, dirs)
	if len(albumView.Albums) != 1 || albumView.Albums[0].FirstTrackID != 1 || albumView.Albums[0].DetailURL != "/albums/local/1" {
		t.Fatalf("unexpected direct album view: %+v", albumView.Albums)
	}

	// 4. Path traversal escaping configured roots clamps back to root level.
	var escapeView LibraryView
	b.PopulateLibraryFoldersFromDirCounts(context.Background(), &escapeView, LibraryQuery{Tab: "folders", FolderPath: "/music/../../etc"}, dirs)
	if escapeView.Query.FolderPath != "" || len(escapeView.FolderBreadcrumbs) != 1 {
		t.Fatalf("expected path traversal clamped to root, got path=%q bc=%+v", escapeView.Query.FolderPath, escapeView.FolderBreadcrumbs)
	}
}
