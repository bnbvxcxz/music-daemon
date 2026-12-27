package app

import (
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"golang.org/x/sync/singleflight"
)

// ttlEntry holds a caller-synchronized cached value with creation timestamp,
// validity flag, and optional mutation sequence number.
type ttlEntry[T any] struct {
	val      T
	cachedAt time.Time
	valid    bool
	seq      uint64
}

func (e *ttlEntry[T]) get(ttl time.Duration, now time.Time) (T, bool) {
	if !e.valid || e.cachedAt.IsZero() || now.Sub(e.cachedAt) >= ttl {
		var zero T
		return zero, false
	}
	return e.val, true
}

func (e *ttlEntry[T]) getWithSeq(ttl time.Duration, seq uint64, now time.Time) (T, bool) {
	if !e.valid || e.cachedAt.IsZero() || e.seq != seq || now.Sub(e.cachedAt) >= ttl {
		var zero T
		return zero, false
	}
	return e.val, true
}

func (e *ttlEntry[T]) set(val T, now time.Time) {
	e.val = val
	e.cachedAt = now
	e.valid = true
}

func (e *ttlEntry[T]) setWithSeq(val T, seq uint64, now time.Time) {
	e.val = val
	e.cachedAt = now
	e.seq = seq
	e.valid = true
}

func (e *ttlEntry[T]) invalidate() {
	var zero T
	e.val = zero
	e.cachedAt = time.Time{}
	e.valid = false
	e.seq = 0
}

type dupSnapshot struct {
	groups []scanner.DuplicateGroup
	cross  []scanner.DuplicateGroup
}

type binDiagSnapshot struct {
	infos []BinaryVersionInfo
	ytdlp string
}

type catalogCache struct {
	searches *mb.Cache[string, SearchView]
	artists  *mb.Cache[string, ArtistDetailView]

	mu             sync.RWMutex
	labels         map[string]LabelView
	labelSF        singleflight.Group
	loadingAt      map[string]time.Time
	match          map[string]cachedMatchSearch
	relSyncRunning map[string]bool
	relSyncChecked map[string]time.Time
	relCache       map[string]cachedReleaseMeta
}

func newCatalogCache() catalogCache {
	return catalogCache{
		searches:  mb.NewCache[string, SearchView](remoteCacheTTL, remoteCacheCapacity, time.Now),
		artists:   mb.NewCache[string, ArtistDetailView](remoteCacheTTL, remoteCacheCapacity, time.Now),
		labels:    make(map[string]LabelView),
		loadingAt: make(map[string]time.Time),
	}
}

func (c *catalogCache) invalidate(mbids ...string) {
	c.mu.Lock()
	if len(mbids) == 0 {
		if c.relCache != nil {
			clear(c.relCache)
		}
		if c.labels != nil {
			clear(c.labels)
		}
		if c.match != nil {
			clear(c.match)
		}
	} else {
		for _, id := range mbids {
			if norm := domain.NormalizeMBID(id); norm != "" {
				if c.relCache != nil {
					delete(c.relCache, norm)
				}
				if c.labels != nil {
					delete(c.labels, norm)
				}
			}
		}
	}
	c.mu.Unlock()
	if c.searches != nil {
		c.searches.Clear()
	}
	if c.artists != nil {
		if len(mbids) == 0 {
			c.artists.Clear()
		} else {
			for _, id := range mbids {
				if norm := domain.NormalizeMBID(id); norm != "" {
					c.artists.Delete(norm)
				}
			}
		}
	}
}

func (c *catalogCache) setLoadingNow(key string, now time.Time) {
	if c.loadingAt == nil {
		c.loadingAt = make(map[string]time.Time)
	}
	for k, ts := range c.loadingAt {
		if now.Sub(ts) > 10*time.Minute {
			delete(c.loadingAt, k)
		}
	}
	c.loadingAt[key] = now
}

func (c *catalogCache) clearLoading(key string) {
	if c.loadingAt != nil {
		delete(c.loadingAt, key)
	}
}

func (c *catalogCache) isLoading(key string, now time.Time) bool {
	t, ok := c.loadingAt[key]
	return ok && now.Sub(t) < 2*time.Minute
}

func (c *catalogCache) putRelCacheLocked(mbid string, meta cachedReleaseMeta, now time.Time) {
	if c.relCache == nil {
		c.relCache = make(map[string]cachedReleaseMeta)
	}
	if len(c.relCache) >= maxRelCacheEntries {
		for k, v := range c.relCache {
			if now.Sub(v.CheckedAt) >= releaseCacheTTL {
				delete(c.relCache, k)
			}
		}
		pruneStateMap(c.relCache, maxRelCacheEntries-1, mbid)
	}
	c.relCache[mbid] = meta
}

type librarySnapshotCache struct {
	mu            sync.RWMutex
	snapshot      *librarySnapshot
	footer        ttlEntry[FooterStatus]
	stats         ttlEntry[StatsView]
	smartCounts   map[string]int
	healthCounts  ttlEntry[healthTabCounts]
	healthSF      singleflight.Group
	sidecars      map[string]sidecarCacheEntry
	missingCovers ttlEntry[int]
	belowCutoff   ttlEntry[int]
}

func (c *librarySnapshotCache) invalidateSnapshot() {
	c.mu.Lock()
	c.snapshot = nil
	c.mu.Unlock()
}

type settingsCache struct {
	mu         sync.Mutex
	settings   ttlEntry[SettingsView]
	coverArt   ttlEntry[coverart.Config]
	downloader ttlEntry[DownloaderConfig]
	directory  ttlEntry[DirectoryConfig]
}

func (c *settingsCache) invalidate() {
	c.mu.Lock()
	c.settings.invalidate()
	c.coverArt.invalidate()
	c.downloader.invalidate()
	c.directory.invalidate()
	c.mu.Unlock()
}

type diagnosticsCache struct {
	mu          sync.RWMutex
	dup         ttlEntry[dupSnapshot]
	dupRunning  bool
	dupLastErr  string
	scanRunning bool
	lastScanAt  time.Time
	lastScanErr string
	binDiag     ttlEntry[binDiagSnapshot]
}

func (c *diagnosticsCache) invalidateDups() {
	c.mu.Lock()
	c.dup.invalidate()
	c.mu.Unlock()
}
