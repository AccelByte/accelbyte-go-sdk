// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"context"
	"sync"
	"time"
)

// This file holds the spec members that Logger, Cache and Scheduler gained after their
// first release. Adding methods to those interfaces would break every external
// implementation, so each member group is a separate optional interface: implementations
// shipped by this SDK provide all of them, third-party ones may adopt them at their own pace.

// LogLevel is a Debugger severity threshold (Swappable-Interfaces §4). Higher is quieter.
type LogLevel int

const (
	LogLevelTrace LogLevel = iota
	LogLevelDebug
	LogLevelInfo
	LogLevelWarn
	LogLevelError
	LogLevelOff
)

// String returns the level name used in log output.
func (l LogLevel) String() string {
	switch l {
	case LogLevelTrace:
		return "TRACE"
	case LogLevelDebug:
		return "DEBUG"
	case LogLevelInfo:
		return "INFO"
	case LogLevelWarn:
		return "WARN"
	case LogLevelError:
		return "ERROR"
	case LogLevelOff:
		return "OFF"
	}
	return "UNKNOWN"
}

// LevelController is implemented by a Logger that filters by severity: entries below Level
// are discarded without formatting or I/O.
type LevelController interface {
	SetLevel(level LogLevel)
	Level() LogLevel
}

// CacheInspector is implemented by a Cache that can report and empty its contents.
type CacheInspector interface {
	Clear(ctx context.Context) error
	Has(ctx context.Context, key string) (bool, error)
	Size(ctx context.Context) (int, error)
}

// RecurringScheduler is implemented by a Scheduler that can fire repeatedly and be shut
// down as a whole (Swappable-Interfaces §8 Schedule / Dispose).
type RecurringScheduler interface {
	// Schedule runs fn every interval until the handle is cancelled or Dispose is called.
	// The first run is one interval from now.
	Schedule(interval time.Duration, fn func()) SchedulerHandle
	// Dispose cancels every active handle (one-shot and recurring). Call on SDK shutdown.
	Dispose()
}

// ScheduleRecurring runs fn every interval on s. It uses s.Schedule when s is a
// RecurringScheduler and otherwise re-arms ScheduleOnce after each run, so it works with any
// Scheduler. The returned handle cancels the whole series.
func ScheduleRecurring(s Scheduler, interval time.Duration, fn func()) SchedulerHandle {
	if r, ok := s.(RecurringScheduler); ok {
		return r.Schedule(interval, fn)
	}
	h := &chainHandle{}
	var arm func()
	arm = func() {
		h.mu.Lock()
		if h.cancelled {
			h.mu.Unlock()
			return
		}
		h.cur = s.ScheduleOnce(interval, func() {
			fn()
			arm()
		})
		h.mu.Unlock()
	}
	arm()
	return h
}

// chainHandle cancels a ScheduleOnce re-arm chain.
type chainHandle struct {
	mu        sync.Mutex
	cur       SchedulerHandle
	cancelled bool
}

func (h *chainHandle) Cancel() {
	h.mu.Lock()
	h.cancelled = true
	cur := h.cur
	h.mu.Unlock()
	if cur != nil {
		cur.Cancel()
	}
}

// CacheManager is the spec ICacheManager: a concurrency-safe byte store with TTL
// (Swappable-Interfaces §6). It differs from Cache (typed values, JSON round trip) in shape,
// so both exist: Cache keeps its API, CacheManager follows the spec.
//
//   - Set with ttl <= 0 never expires.
//   - A missing or expired key is not an error: Get returns ok == false.
type CacheManager interface {
	Get(key string) (value []byte, ok bool)
	Set(key string, value []byte, ttl time.Duration)
	Remove(key string)
	Clear()
	Has(key string) bool
	Size() int
}

// NoOpCacheManager discards everything.
type NoOpCacheManager struct{}

func (NoOpCacheManager) Get(string) ([]byte, bool)         { return nil, false }
func (NoOpCacheManager) Set(string, []byte, time.Duration) {}
func (NoOpCacheManager) Remove(string)                     {}
func (NoOpCacheManager) Clear()                            {}
func (NoOpCacheManager) Has(string) bool                   { return false }
func (NoOpCacheManager) Size() int                         { return 0 }

// InMemoryCacheManager is a goroutine-safe in-process CacheManager. Expired entries are
// dropped lazily on access; Size counts live entries only.
type InMemoryCacheManager struct {
	mu      sync.Mutex
	entries map[string]cacheManagerEntry
	now     func() time.Time // replaced in tests
}

type cacheManagerEntry struct {
	value     []byte
	expiresAt time.Time // zero = never
}

// NewInMemoryCacheManager returns an empty in-memory CacheManager.
func NewInMemoryCacheManager() *InMemoryCacheManager {
	return &InMemoryCacheManager{entries: map[string]cacheManagerEntry{}, now: time.Now}
}

func (c *InMemoryCacheManager) live(key string) (cacheManagerEntry, bool) {
	e, ok := c.entries[key]
	if ok && !e.expiresAt.IsZero() && !c.now().Before(e.expiresAt) {
		delete(c.entries, key)
		return cacheManagerEntry{}, false
	}
	return e, ok
}

func (c *InMemoryCacheManager) Get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.live(key)
	if !ok {
		return nil, false
	}
	return append([]byte(nil), e.value...), true
}

func (c *InMemoryCacheManager) Set(key string, value []byte, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := cacheManagerEntry{value: append([]byte(nil), value...)}
	if ttl > 0 {
		e.expiresAt = c.now().Add(ttl)
	}
	c.entries[key] = e
}

func (c *InMemoryCacheManager) Remove(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

func (c *InMemoryCacheManager) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]cacheManagerEntry{}
}

func (c *InMemoryCacheManager) Has(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.live(key)
	return ok
}

func (c *InMemoryCacheManager) Size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k := range c.entries {
		if _, ok := c.live(k); ok {
			n++
		}
	}
	return n
}
