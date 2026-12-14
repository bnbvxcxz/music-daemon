package app

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestStoreBackendStateMapsBounded(t *testing.T) {
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.mu.Lock()
	for i := 0; i < remoteCacheCapacity+20; i++ {
		k := fmt.Sprintf("tag-%d", i)
		sb.searchState[k] = SearchView{Query: k}
		pruneStateMap(sb.searchState, remoteCacheCapacity, k)
	}
	sb.setLoadingNow("stale", time.Now().Add(-30*time.Minute))
	sb.setLoadingNow("fresh", time.Now())
	sb.mu.Unlock()

	sb.mu.RLock()
	if len(sb.searchState) > remoteCacheCapacity {
		t.Fatalf("searchState len %d > %d", len(sb.searchState), remoteCacheCapacity)
	}
	if _, ok := sb.loadingAt["stale"]; ok {
		t.Fatal("expected stale loadingAt entry to be pruned")
	}
	sb.mu.RUnlock()

	sb.relSyncMu.Lock()
	for i := 0; i < maxRelCacheEntries+20; i++ {
		k := fmt.Sprintf("mbid-%d", i)
		sb.putRelCacheLocked(k, cachedReleaseMeta{CheckedAt: time.Now()}, time.Now())
	}
	relLen := len(sb.relCache)
	sb.relSyncMu.Unlock()
	if relLen > maxRelCacheEntries {
		t.Fatalf("relCache len %d > %d", relLen, maxRelCacheEntries)
	}
}
