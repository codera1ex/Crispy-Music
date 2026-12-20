/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"container/list"
	"errors"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	defaultLookupCacheTTL     = 4 * time.Minute
	defaultLookupCacheMaxSize = 256
)

type lookupCacheEntry struct {
	key       string
	value     any
	expiresAt time.Time
	element   *list.Element
}

// boundedTTLCache stores short-lived lookup results with bounded capacity and singleflight deduplication.
type boundedTTLCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	now        func() time.Time
	items      map[string]*lookupCacheEntry
	order      *list.List
	flight     singleflight.Group
}

func newBoundedTTLCache(ttl time.Duration, maxEntries int, clock func() time.Time) *boundedTTLCache {
	if ttl <= 0 {
		ttl = defaultLookupCacheTTL
	}
	if maxEntries <= 0 {
		maxEntries = defaultLookupCacheMaxSize
	}
	if clock == nil {
		clock = time.Now
	}
	return &boundedTTLCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		now:        clock,
		items:      make(map[string]*lookupCacheEntry, maxEntries),
		order:      list.New(),
	}
}

func (c *boundedTTLCache) get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.items[key]
	if !ok {
		return nil, false
	}
	if !c.now().Before(entry.expiresAt) {
		c.removeEntryLocked(entry)
		return nil, false
	}
	c.order.MoveToFront(entry.element)
	return entry.value, true
}

func (c *boundedTTLCache) set(key string, value any) {
	if key == "" || value == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	if existing, ok := c.items[key]; ok {
		existing.value = value
		existing.expiresAt = now.Add(c.ttl)
		c.order.MoveToFront(existing.element)
		return
	}

	c.evictExpiredLocked(now)
	for len(c.items) >= c.maxEntries {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		if e, ok := oldest.Value.(*lookupCacheEntry); ok {
			c.removeEntryLocked(e)
		} else {
			c.order.Remove(oldest)
		}
	}

	entry := &lookupCacheEntry{
		key:       key,
		value:     value,
		expiresAt: now.Add(c.ttl),
	}
	entry.element = c.order.PushFront(entry)
	c.items[key] = entry
}

func (c *boundedTTLCache) evictExpiredLocked(now time.Time) {
	for el := c.order.Back(); el != nil; {
		prev := el.Prev()
		entry, ok := el.Value.(*lookupCacheEntry)
		if ok && !now.Before(entry.expiresAt) {
			c.removeEntryLocked(entry)
		}
		el = prev
	}
}

func (c *boundedTTLCache) removeEntryLocked(entry *lookupCacheEntry) {
	if entry == nil {
		return
	}
	if entry.element != nil {
		c.order.Remove(entry.element)
	}
	delete(c.items, entry.key)
}

func (c *boundedTTLCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

type negativeCacheEntry struct {
	err error
}

func (c *boundedTTLCache) setWithTTL(key string, value any, ttl time.Duration) {
	if key == "" || value == nil || ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	if existing, ok := c.items[key]; ok {
		existing.value = value
		existing.expiresAt = now.Add(ttl)
		c.order.MoveToFront(existing.element)
		return
	}

	c.evictExpiredLocked(now)
	for len(c.items) >= c.maxEntries {
		oldest := c.order.Back()
		if oldest == nil {
			break
		}
		if e, ok := oldest.Value.(*lookupCacheEntry); ok {
			c.removeEntryLocked(e)
		} else {
			c.order.Remove(oldest)
		}
	}

	entry := &lookupCacheEntry{
		key:       key,
		value:     value,
		expiresAt: now.Add(ttl),
	}
	entry.element = c.order.PushFront(entry)
	c.items[key] = entry
}

// do fetches key from cache if fresh, otherwise coalesces concurrent lookups via singleflight.
func (c *boundedTTLCache) do(key string, fn func() (any, error)) (any, error) {
	return c.doWithNegativeTTL(key, 0, fn)
}

// doWithNegativeTTL is like do, but caches non-nil errors for negTTL when negTTL > 0.
func (c *boundedTTLCache) doWithNegativeTTL(key string, negTTL time.Duration, fn func() (any, error)) (any, error) {
	if key == "" {
		return fn()
	}
	if val, ok := c.get(key); ok {
		if neg, isNeg := val.(negativeCacheEntry); isNeg {
			return nil, neg.err
		}
		return val, nil
	}
	val, err, _ := c.flight.Do(key, func() (any, error) {
		if cached, ok := c.get(key); ok {
			if neg, isNeg := cached.(negativeCacheEntry); isNeg {
				return nil, neg.err
			}
			return cached, nil
		}
		res, fetchErr := fn()
		if fetchErr == nil && res != nil {
			c.set(key, res)
		} else if fetchErr != nil && negTTL > 0 && !errors.Is(fetchErr, ErrAPIRateLimited) && !errors.Is(fetchErr, ErrAPIRequestTimeout) && !errors.Is(fetchErr, ErrAPIUpstreamUnavailable) {
			c.setWithTTL(key, negativeCacheEntry{err: fetchErr}, negTTL)
		}
		return res, fetchErr
	})
	return val, err
}

var lookupCache = newBoundedTTLCache(defaultLookupCacheTTL, defaultLookupCacheMaxSize, nil)

// FlushLookupCache clears all entries from the bounded search/metadata lookup cache
// and returns the number of entries removed.
func FlushLookupCache() int {
	if lookupCache == nil {
		return 0
	}
	lookupCache.mu.Lock()
	defer lookupCache.mu.Unlock()
	count := len(lookupCache.items)
	clear(lookupCache.items)
	lookupCache.order.Init()
	return count
}
