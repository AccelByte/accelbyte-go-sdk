// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached in time")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestInMemoryCacheManager(t *testing.T) {
	c := accelbyte.NewInMemoryCacheManager()
	now := time.Now()
	accelbyte.SetCacheManagerNowForTest(c, func() time.Time { return now })

	if v, ok := c.Get("missing"); ok || v != nil {
		t.Fatal("missing key must be (nil,false), not an error")
	}
	c.Set("forever", []byte("a"), 0) // ttl 0 = no expiration
	c.Set("short", []byte("b"), time.Minute)
	if !c.Has("forever") || !c.Has("short") || c.Size() != 2 {
		t.Fatalf("size=%d", c.Size())
	}
	buf, _ := c.Get("forever")
	buf[0] = 'z' // a returned copy must not alias storage
	if v, _ := c.Get("forever"); string(v) != "a" {
		t.Fatalf("stored value aliased: %q", v)
	}
	now = now.Add(2 * time.Minute)
	if c.Has("short") || c.Size() != 1 {
		t.Fatal("expired entry must be gone and not counted")
	}
	if !c.Has("forever") {
		t.Fatal("ttl=0 entry must never expire")
	}
	c.Remove("forever")
	c.Set("x", []byte("1"), 0)
	c.Clear()
	if c.Size() != 0 || c.Has("x") {
		t.Fatal("Clear must empty the cache")
	}
}

func TestClientCacheManagerDefaultsToNoOp(t *testing.T) {
	cm := accelbyte.NewClient().CacheManager()
	cm.Set("k", []byte("v"), 0)
	if cm.Has("k") || cm.Size() != 0 {
		t.Fatal("default CacheManager must discard")
	}
	mem := accelbyte.NewInMemoryCacheManager()
	if accelbyte.NewClient(accelbyte.WithCacheManager(mem)).CacheManager() != accelbyte.CacheManager(mem) {
		t.Fatal("WithCacheManager ignored")
	}
}

func TestDefaultSchedulerRecurringAndDispose(t *testing.T) {
	s := accelbyte.NewDefaultSchedulerForTest()
	rs, ok := s.(accelbyte.RecurringScheduler)
	if !ok {
		t.Fatal("inline default scheduler must be a RecurringScheduler")
	}
	var n atomic.Int32
	h := rs.Schedule(5*time.Millisecond, func() { n.Add(1) })
	waitFor(t, func() bool { return n.Load() >= 3 })
	h.Cancel()
	h.Cancel() // idempotent
	stopped := n.Load()
	time.Sleep(30 * time.Millisecond)
	if n.Load() > stopped+1 {
		t.Fatalf("handle kept firing after Cancel: %d -> %d", stopped, n.Load())
	}

	var m atomic.Int32
	rs.Schedule(5*time.Millisecond, func() { m.Add(1) })
	s.ScheduleOnce(time.Hour, func() { m.Add(1000) })
	waitFor(t, func() bool { return m.Load() >= 1 })
	rs.Dispose()
	at := m.Load()
	time.Sleep(30 * time.Millisecond)
	if m.Load() > at+1 {
		t.Fatalf("Dispose must stop every task: %d -> %d", at, m.Load())
	}
	rs.Schedule(time.Millisecond, func() { m.Add(1000) }) // after Dispose: born cancelled
	time.Sleep(20 * time.Millisecond)
	if m.Load() >= 1000 {
		t.Fatal("task scheduled after Dispose must not run")
	}
}

// onceOnly implements Scheduler but not RecurringScheduler.
type onceOnly struct{ inner accelbyte.Scheduler }

func (o onceOnly) ScheduleOnce(d time.Duration, fn func()) accelbyte.SchedulerHandle {
	return o.inner.ScheduleOnce(d, fn)
}
func (o onceOnly) Cancel(h accelbyte.SchedulerHandle) { h.Cancel() }

func TestScheduleRecurringFallsBackToScheduleOnce(t *testing.T) {
	s := onceOnly{accelbyte.NewDefaultSchedulerForTest()}
	var n atomic.Int32
	h := accelbyte.ScheduleRecurring(s, 5*time.Millisecond, func() { n.Add(1) })
	waitFor(t, func() bool { return n.Load() >= 3 })
	h.Cancel()
	at := n.Load()
	time.Sleep(30 * time.Millisecond)
	if n.Load() > at+1 {
		t.Fatalf("chain kept firing after Cancel: %d -> %d", at, n.Load())
	}
}

func TestLogLevelString(t *testing.T) {
	if accelbyte.LogLevelOff.String() != "OFF" || accelbyte.LogLevelWarn.String() != "WARN" {
		t.Fatal("LogLevel names")
	}
}
