package app

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestStoreBackendStateMapsBounded(t *testing.T) {
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	for i := 0; i < remoteCacheCapacity+20; i++ {
		k := fmt.Sprintf("tag-%d", i)
		sb.cat.searches.Set(k, SearchView{Query: k})
	}
	sb.setLoadingNow("stale", time.Now().Add(-30*time.Minute))
	sb.setLoadingNow("fresh", time.Now())

	if sb.cat.searches.Len() > remoteCacheCapacity {
		t.Fatalf("searchCache len %d > %d", sb.cat.searches.Len(), remoteCacheCapacity)
	}
	sb.cat.mu.RLock()
	if _, ok := sb.cat.loadingAt["stale"]; ok {
		t.Fatal("expected stale loadingAt entry to be pruned")
	}
	sb.cat.mu.RUnlock()

	sb.cat.mu.Lock()
	for i := 0; i < maxRelCacheEntries+20; i++ {
		k := fmt.Sprintf("mbid-%d", i)
		sb.cat.putRelCacheLocked(k, cachedReleaseMeta{CheckedAt: time.Now()}, time.Now())
	}
	relLen := len(sb.cat.relCache)
	sb.cat.mu.Unlock()
	if relLen > maxRelCacheEntries {
		t.Fatalf("relCache len %d > %d", relLen, maxRelCacheEntries)
	}
}
