package wallet

import (
	"context"
	"sync"
	"time"
)

// MemoryIdempotencyCache is an in-memory fast path for tests.
type MemoryIdempotencyCache struct {
	mu    sync.Mutex
	items map[string]memoryCacheItem
}

type memoryCacheItem struct {
	rec IdempotencyRecord
	exp time.Time
}

// NewMemoryIdempotencyCache returns an empty in-memory cache.
func NewMemoryIdempotencyCache() *MemoryIdempotencyCache {
	return &MemoryIdempotencyCache{items: make(map[string]memoryCacheItem)}
}

func cacheKey(scope, key string) string {
	return scope + "\x00" + key
}

// Get returns a cached record when present and not expired.
func (c *MemoryIdempotencyCache) Get(_ context.Context, scope, key string) (IdempotencyRecord, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.items[cacheKey(scope, key)]
	if !ok {
		return IdempotencyRecord{}, false, nil
	}
	if !item.exp.IsZero() && time.Now().After(item.exp) {
		delete(c.items, cacheKey(scope, key))
		return IdempotencyRecord{}, false, nil
	}
	return item.rec, true, nil
}

// Put stores a record with ttl. A zero ttl means no expiry.
func (c *MemoryIdempotencyCache) Put(_ context.Context, rec IdempotencyRecord, ttl time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	c.items[cacheKey(rec.Scope, rec.Key)] = memoryCacheItem{rec: rec, exp: exp}
	return nil
}

// Flush removes all entries (tests).
func (c *MemoryIdempotencyCache) Flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = make(map[string]memoryCacheItem)
}
