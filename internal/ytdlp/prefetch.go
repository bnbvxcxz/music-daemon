package ytdlp

import (
	"context"
	"strings"
	"sync"
	"time"
)

const (
	defaultPrefetchTTL        = 10 * time.Minute
	defaultPrefetchMaxEntries = 32
	defaultPrefetchCooldown   = 5 * time.Second
)

type prefetchEntry struct {
	results   []SearchResult
	expiresAt time.Time
}

// PrefetchCache is a small bounded cooldown cache for lookahead yt-dlp metadata prefetching.
type PrefetchCache struct {
	mu          sync.Mutex
	ttl         time.Duration
	maxEntries  int
	cooldown    time.Duration
	now         func() time.Time
	lastFetchAt time.Time
	entries     map[string]prefetchEntry
	order       []string
}

// NewPrefetchCache creates a bounded, cooldown-enforced cache for yt-dlp search metadata.
func NewPrefetchCache(ttl time.Duration, maxEntries int, cooldown time.Duration, now func() time.Time) *PrefetchCache {
	if ttl <= 0 {
		ttl = defaultPrefetchTTL
	}
	if maxEntries <= 0 {
		maxEntries = defaultPrefetchMaxEntries
	}
	if cooldown <= 0 {
		cooldown = defaultPrefetchCooldown
	}
	if now == nil {
		now = time.Now
	}
	return &PrefetchCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		cooldown:   cooldown,
		now:        now,
		entries:    make(map[string]prefetchEntry, maxEntries),
		order:      make([]string, 0, maxEntries),
	}
}

func normalizePrefetchKey(q string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(q))), " ")
}

// Get returns cached search results if present and not expired.
func (pc *PrefetchCache) Get(query string) ([]SearchResult, bool) {
	if pc == nil {
		return nil, false
	}
	key := normalizePrefetchKey(query)
	if key == "" {
		return nil, false
	}
	now := pc.now()
	pc.mu.Lock()
	defer pc.mu.Unlock()
	ent, ok := pc.entries[key]
	if !ok {
		return nil, false
	}
	if !now.Before(ent.expiresAt) {
		delete(pc.entries, key)
		pc.removeOrderLocked(key)
		return nil, false
	}
	return append([]SearchResult(nil), ent.results...), true
}

// Set stores search results under normalized query, evicting expired/oldest entries at capacity.
func (pc *PrefetchCache) Set(query string, results []SearchResult) {
	if pc == nil {
		return
	}
	key := normalizePrefetchKey(query)
	if key == "" {
		return
	}
	now := pc.now()
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if _, exists := pc.entries[key]; exists {
		pc.removeOrderLocked(key)
	} else {
		pc.evictExpiredLocked(now)
		for len(pc.entries) >= pc.maxEntries && len(pc.order) > 0 {
			oldest := pc.order[0]
			pc.order = pc.order[1:]
			delete(pc.entries, oldest)
		}
	}
	pc.entries[key] = prefetchEntry{
		results:   append([]SearchResult(nil), results...),
		expiresAt: now.Add(pc.ttl),
	}
	pc.order = append(pc.order, key)
}

func (pc *PrefetchCache) allowPrefetch() bool {
	if pc == nil {
		return false
	}
	now := pc.now()
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if !pc.lastFetchAt.IsZero() && now.Sub(pc.lastFetchAt) < pc.cooldown {
		return false
	}
	pc.lastFetchAt = now
	return true
}

func (pc *PrefetchCache) evictExpiredLocked(now time.Time) {
	if len(pc.entries) == 0 {
		return
	}
	kept := pc.order[:0]
	for _, k := range pc.order {
		ent, ok := pc.entries[k]
		if !ok || !now.Before(ent.expiresAt) {
			delete(pc.entries, k)
			continue
		}
		kept = append(kept, k)
	}
	pc.order = kept
}

func (pc *PrefetchCache) removeOrderLocked(key string) {
	for i, k := range pc.order {
		if k == key {
			pc.order = append(pc.order[:i], pc.order[i+1:]...)
			return
		}
	}
}

// IsRateLimited reports whether the client is currently in a YouTube rate-limit cooldown.
func (c *Client) IsRateLimited() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.limitedUntil.IsZero() && time.Now().Before(c.limitedUntil)
}

// PrefetchLookahead performs a strictly opt-in, rate-limited metadata prefetch for upcoming
// queued tracks when yt-dlp is configured as the primary acquisition source.
// It is a no-op when ytdlpPrimary is false, YouTube is rate-limited, or the prefetch cooldown has not elapsed.
func (c *Client) PrefetchLookahead(ctx context.Context, upcoming []QueryContext, ytdlpPrimary bool) int {
	if c == nil || !ytdlpPrimary || c.IsRateLimited() {
		return 0
	}
	prefetched := 0
	for _, qCtx := range upcoming {
		if ctx.Err() != nil || c.IsRateLimited() {
			break
		}
		queries, _ := BuildSearchQueries(qCtx)
		if len(queries) == 0 {
			continue
		}
		q := queries[0]
		if _, hit := c.prefetchCache.Get(q); hit {
			continue
		}
		if !c.prefetchCache.allowPrefetch() {
			break
		}
		if _, err := c.Search(ctx, q, defaultSearchLimit); err != nil {
			break
		}
		prefetched++
	}
	return prefetched
}
