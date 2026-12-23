package app

import (
	"context"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestStateGetExistsVsEmptyAndCacheInvalidation(t *testing.T) {
	// 1. Missing key returns exists=false.
	gotMissing, exists, err := stateGet[DirectoryConfig](context.Background(), nil, map[string]string{}, store.StateKeyDirectoryConfig)
	if err != nil || exists {
		t.Fatalf("expected missing key (exists=false, err=nil), got (%+v, %v, %v)", gotMissing, exists, err)
	}

	// 2. Explicitly stored empty slice returns exists=true with empty slice.
	preloaded := map[string]string{
		store.StateKeyDirectoryConfig: `{"music_root":"/music","staging_root":"/staging","read_only_roots":[]}`,
	}
	gotEmpty, exists, err := stateGet[DirectoryConfig](context.Background(), nil, preloaded, store.StateKeyDirectoryConfig)
	if err != nil || !exists {
		t.Fatalf("expected existing empty-slice key (exists=true, err=nil), got (%+v, %v, %v)", gotEmpty, exists, err)
	}
	if len(gotEmpty.ReadOnlyRoots) != 0 {
		t.Fatalf("expected empty ReadOnlyRoots, got %v", gotEmpty.ReadOnlyRoots)
	}

	// 3. stateSet invalidates settings cache flags on StoreBackend.
	b := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	b.settingsMu.Lock()
	b.dlCfgValid = true
	b.dirCfgValid = true
	b.coverArtValid = true
	b.settingsMu.Unlock()

	if err := stateSet(context.Background(), b, store.StateKeyDownloaderConfig, DownloaderConfig{}); err != nil {
		t.Fatalf("stateSet: %v", err)
	}
	b.settingsMu.Lock()
	if b.dlCfgValid || b.dirCfgValid || b.coverArtValid {
		b.settingsMu.Unlock()
		t.Fatalf("expected stateSet to invalidate all settings cache flags")
	}
	b.settingsMu.Unlock()
}
