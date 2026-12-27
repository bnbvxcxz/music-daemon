package slskd

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultSearchCacheTTL        = 10 * time.Minute
	defaultSearchCacheMaxEntries = 128
)

type searchCacheEntry struct {
	res       Search
	expiresAt time.Time
}

// SearchCache is a bounded, TTL-based in-memory cache for normalized slskd search responses.
type SearchCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	now        func() time.Time
	entries    map[string]searchCacheEntry
	order      []string
}

// NormalizeSearchQuery canonicalizes a Soulseek search query for cache lookup.
func NormalizeSearchQuery(q string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(q))), " ")
}

// SearchCacheKey builds a cache key combining the normalized query and result-shaping SearchOptions.
func SearchCacheKey(searchText string, opts SearchOptions) string {
	q := NormalizeSearchQuery(searchText)
	if q == "" {
		return ""
	}
	return fmt.Sprintf("%s|fl=%d|fr=%t|mq=%d|ms=%d|mc=%d|rl=%d",
		q,
		opts.FileLimit,
		opts.FilterResponses,
		opts.MaximumPeerQueueLength,
		opts.MinimumPeerUploadSpeed,
		opts.MinimumResponseFileCount,
		opts.ResponseLimit,
	)
}

// NewSearchCache creates a bounded TTL cache for slskd search responses.
func NewSearchCache(ttl time.Duration, maxEntries int, now func() time.Time) *SearchCache {
	if ttl <= 0 {
		ttl = defaultSearchCacheTTL
	}
	if maxEntries <= 0 {
		maxEntries = defaultSearchCacheMaxEntries
	}
	if now == nil {
		now = time.Now
	}
	return &SearchCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		now:        now,
		entries:    make(map[string]searchCacheEntry, maxEntries),
		order:      make([]string, 0, maxEntries),
	}
}

// Get returns a cached search response if present and not expired.
func (sc *SearchCache) Get(query string) (Search, bool) {
	if sc == nil {
		return Search{}, false
	}
	key := NormalizeSearchQuery(query)
	if key == "" {
		return Search{}, false
	}
	now := sc.now()
	sc.mu.Lock()
	defer sc.mu.Unlock()
	ent, ok := sc.entries[key]
	if !ok {
		return Search{}, false
	}
	if !now.Before(ent.expiresAt) {
		delete(sc.entries, key)
		sc.removeOrderLocked(key)
		return Search{}, false
	}
	return cloneSearch(ent.res), true
}

// Set stores a search response under the normalized query key, evicting the oldest entry if full.
func (sc *SearchCache) Set(query string, res Search) {
	if sc == nil {
		return
	}
	key := NormalizeSearchQuery(query)
	if key == "" {
		return
	}
	now := sc.now()
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if _, exists := sc.entries[key]; exists {
		sc.removeOrderLocked(key)
	} else {
		sc.evictExpiredLocked(now)
		for len(sc.entries) >= sc.maxEntries && len(sc.order) > 0 {
			oldest := sc.order[0]
			sc.order = sc.order[1:]
			delete(sc.entries, oldest)
		}
	}
	sc.entries[key] = searchCacheEntry{
		res:       cloneSearch(res),
		expiresAt: now.Add(sc.ttl),
	}
	sc.order = append(sc.order, key)
}

// Invalidate removes a normalized query from the cache.
func (sc *SearchCache) Invalidate(query string) {
	if sc == nil {
		return
	}
	key := NormalizeSearchQuery(query)
	if key == "" {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	prefix := key + "|"
	for k := range sc.entries {
		if k == key || strings.HasPrefix(k, prefix) {
			delete(sc.entries, k)
			sc.removeOrderLocked(k)
		}
	}
}

// Clear removes all cached search entries.
func (sc *SearchCache) Clear() {
	if sc == nil {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.entries = make(map[string]searchCacheEntry, sc.maxEntries)
	sc.order = sc.order[:0]
}

func (sc *SearchCache) evictExpiredLocked(now time.Time) {
	if len(sc.entries) == 0 {
		return
	}
	kept := sc.order[:0]
	for _, k := range sc.order {
		ent, ok := sc.entries[k]
		if !ok || !now.Before(ent.expiresAt) {
			delete(sc.entries, k)
			continue
		}
		kept = append(kept, k)
	}
	sc.order = kept
}

func (sc *SearchCache) removeOrderLocked(key string) {
	for i, k := range sc.order {
		if k == key {
			sc.order = append(sc.order[:i], sc.order[i+1:]...)
			return
		}
	}
}

func cloneSearch(in Search) Search {
	out := in
	if in.Responses != nil {
		out.Responses = make([]SearchResponse, len(in.Responses))
		for i, r := range in.Responses {
			out.Responses[i] = r
			if r.Files != nil {
				out.Responses[i].Files = append([]SearchFile(nil), r.Files...)
			}
			if r.LockedFiles != nil {
				out.Responses[i].LockedFiles = append([]SearchFile(nil), r.LockedFiles...)
			}
		}
	}
	return out
}
