// Package mb implements the rate-limited MusicBrainz HTTP client, search caches,
// pseudo-release alias resolver, and deterministic pressing selector.
package mb

import (
	"container/list"
	"sync"
	"time"
)

type cacheEntry[K comparable, V any] struct {
	key       K
	val       V
	expiresAt time.Time
}

// Cache is a thread-safe in-memory TTL cache with optional LRU capacity eviction.
type Cache[K comparable, V any] struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	now        func() time.Time
	items      map[K]*list.Element
	order      *list.List
}

// NewCache creates a Cache with the given entry TTL and capacity cap (0 means unbounded).
func NewCache[K comparable, V any](ttl time.Duration, maxEntries int, now func() time.Time) *Cache[K, V] {
	if now == nil {
		now = time.Now
	}
	return &Cache[K, V]{
		ttl:        ttl,
		maxEntries: maxEntries,
		now:        now,
		items:      make(map[K]*list.Element),
		order:      list.New(),
	}
}

// Get returns the cached value if present and unexpired, promoting it for LRU eviction.
func (c *Cache[K, V]) Get(key K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.items[key]
	if !ok {
		var zero V
		return zero, false
	}

	entry := elem.Value.(*cacheEntry[K, V])
	if c.ttl > 0 && !c.now().Before(entry.expiresAt) {
		c.order.Remove(elem)
		delete(c.items, key)
		var zero V
		return zero, false
	}

	c.order.MoveToFront(elem)
	return entry.val, true
}

// Set inserts or updates key with a fresh TTL, evicting expired or oldest entries if full.
func (c *Cache[K, V]) Set(key K, val V) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var exp time.Time
	if c.ttl > 0 {
		exp = c.now().Add(c.ttl)
	}

	if elem, ok := c.items[key]; ok {
		entry := elem.Value.(*cacheEntry[K, V])
		entry.val = val
		entry.expiresAt = exp
		c.order.MoveToFront(elem)
		return
	}

	if c.maxEntries > 0 && c.order.Len() >= c.maxEntries {
		c.evictLocked()
	}

	entry := &cacheEntry[K, V]{key: key, val: val, expiresAt: exp}
	c.items[key] = c.order.PushFront(entry)
}

// Delete removes key from the cache.
func (c *Cache[K, V]) Delete(key K) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if elem, ok := c.items[key]; ok {
		c.order.Remove(elem)
		delete(c.items, key)
	}
	c.mu.Unlock()
}

// Len returns the number of entries currently stored in the cache.
func (c *Cache[K, V]) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	n := len(c.items)
	c.mu.Unlock()
	return n
}

// Range calls fn for each unexpired entry until fn returns false.
func (c *Cache[K, V]) Range(fn func(K, V) bool) {
	if c == nil || fn == nil {
		return
	}
	now := c.now()
	type kv struct {
		k K
		v V
	}
	c.mu.Lock()
	snapshot := make([]kv, 0, len(c.items))
	for elem := c.order.Front(); elem != nil; elem = elem.Next() {
		entry := elem.Value.(*cacheEntry[K, V])
		if c.ttl > 0 && !now.Before(entry.expiresAt) {
			continue
		}
		snapshot = append(snapshot, kv{k: entry.key, v: entry.val})
	}
	c.mu.Unlock()
	for _, item := range snapshot {
		if !fn(item.k, item.v) {
			return
		}
	}
}

// Clear removes all entries from the cache.
func (c *Cache[K, V]) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.items)
	c.order.Init()
	c.mu.Unlock()
}

func (c *Cache[K, V]) evictLocked() {
	now := c.now()
	// Sweep expired entries from the tail before evicting live ones.
	for elem := c.order.Back(); elem != nil; {
		prev := elem.Prev()
		entry := elem.Value.(*cacheEntry[K, V])
		if c.ttl > 0 && !now.Before(entry.expiresAt) {
			c.order.Remove(elem)
			delete(c.items, entry.key)
		}
		elem = prev
	}

	for c.order.Len() >= c.maxEntries {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		entry := oldest.Value.(*cacheEntry[K, V])
		c.order.Remove(oldest)
		delete(c.items, entry.key)
	}
}
