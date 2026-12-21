// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package scheduler_test

import (
	"sync/atomic"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/scheduler"
)

func TestRecurringScheduleCancelAndDispose(t *testing.T) {
	s := scheduler.NewDefaultScheduler().(accelbyte.RecurringScheduler)
	var n, m atomic.Int32
	h := s.Schedule(5*time.Millisecond, func() { n.Add(1) })
	s.Schedule(5*time.Millisecond, func() { m.Add(1) })
	deadline := time.Now().Add(3 * time.Second)
	for (n.Load() < 3 || m.Load() < 3) && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if n.Load() < 3 || m.Load() < 3 {
		t.Fatalf("recurring task did not repeat: %d %d", n.Load(), m.Load())
	}
	h.Cancel()
	h.Cancel() // idempotent
	n0 := n.Load()
	s.Dispose()
	m0 := m.Load()
	time.Sleep(40 * time.Millisecond)
	if n.Load() > n0+1 || m.Load() > m0+1 {
		t.Fatalf("tasks still running: %d->%d %d->%d", n0, n.Load(), m0, m.Load())
	}
	s.Schedule(time.Millisecond, func() { n.Add(100) })
	time.Sleep(20 * time.Millisecond)
	if n.Load() >= 100 {
		t.Fatal("Schedule after Dispose must not run")
	}
}

func TestRecurringPanicDoesNotStopSeries(t *testing.T) {
	var panics, runs atomic.Int32
	s := scheduler.NewDefaultSchedulerWithPanicHandler(func(error) { panics.Add(1) }).(accelbyte.RecurringScheduler)
	defer s.Dispose()
	s.Schedule(5*time.Millisecond, func() {
		runs.Add(1)
		panic("boom")
	})
	deadline := time.Now().Add(3 * time.Second)
	for (runs.Load() < 3 || panics.Load() < 3) && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if runs.Load() < 3 || panics.Load() < 3 {
		t.Fatalf("series must survive panics: runs=%d panics=%d", runs.Load(), panics.Load())
	}
}
