// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package cache

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

type entry struct {
	data      []byte
	expiresAt time.Time
}

// InMemoryCache is a goroutine-safe in-process TTL cache.
type InMemoryCache struct {
	mu      sync.RWMutex
	entries map[string]entry
}

func NewInMemoryCache() accelbyte.Cache { return &InMemoryCache{entries: make(map[string]entry)} }

func (c *InMemoryCache) Set(_ context.Context, key string, val any, ttl time.Duration) error {
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := entry{data: b}
	if ttl > 0 { // ttl <= 0 means no expiration (Swappable-Interfaces §6)
		e.expiresAt = time.Now().Add(ttl)
	}
	c.entries[key] = e
	return nil
}

func (c *InMemoryCache) Get(_ context.Context, key string, dst any) error {
	c.mu.RLock()
	e, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok {
		return accelbyte.ErrCacheMiss
	}
	if e.expired(time.Now()) {
		c.mu.Lock()
		delete(c.entries, key)
		c.mu.Unlock()
		return accelbyte.ErrCacheMiss
	}
	return json.Unmarshal(e.data, dst)
}

func (c *InMemoryCache) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
	return nil
}

// NoOpCache discards all writes and always returns a cache miss on Get.
type NoOpCache struct{}

func NewNoOpCache() accelbyte.Cache { return &NoOpCache{} }

func (n *NoOpCache) Get(_ context.Context, _ string, _ any) error                  { return accelbyte.ErrCacheMiss }
func (n *NoOpCache) Set(_ context.Context, _ string, _ any, _ time.Duration) error { return nil }
func (n *NoOpCache) Delete(_ context.Context, _ string) error                      { return nil }

// Clear removes every entry.
func (c *InMemoryCache) Clear(_ context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]entry)
	return nil
}

// Has reports whether key holds a live (unexpired) entry.
func (c *InMemoryCache) Has(_ context.Context, key string) (bool, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.entries[key]
	return ok && !e.expired(time.Now()), nil
}

// Size counts live (unexpired) entries.
func (c *InMemoryCache) Size(_ context.Context) (int, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	now := time.Now()
	n := 0
	for _, e := range c.entries {
		if !e.expired(now) {
			n++
		}
	}
	return n, nil
}

func (n *NoOpCache) Clear(_ context.Context) error                 { return nil }
func (n *NoOpCache) Has(_ context.Context, _ string) (bool, error) { return false, nil }
func (n *NoOpCache) Size(_ context.Context) (int, error)           { return 0, nil }

var (
	_ accelbyte.CacheInspector = (*InMemoryCache)(nil)
	_ accelbyte.CacheInspector = (*NoOpCache)(nil)
)

// expired reports whether e has a deadline that is not after now.
func (e entry) expired(now time.Time) bool { return !e.expiresAt.IsZero() && now.After(e.expiresAt) }
