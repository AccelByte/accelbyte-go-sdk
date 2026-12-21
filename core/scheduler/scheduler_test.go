// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package scheduler_test

import (
	"sync/atomic"
	"testing"
	"time"

	sdksched "github.com/AccelByte/accelbyte-go-sdk/core/v2/scheduler"
)

func TestScheduleOnceFires(t *testing.T) {
	s := sdksched.NewDefaultScheduler()
	var fired atomic.Bool
	h := s.ScheduleOnce(10*time.Millisecond, func() { fired.Store(true) })
	_ = h
	time.Sleep(50 * time.Millisecond)
	if !fired.Load() {
		t.Fatal("function should have fired")
	}
}

func TestScheduleOnceCancelPrevents(t *testing.T) {
	s := sdksched.NewDefaultScheduler()
	var fired atomic.Bool
	h := s.ScheduleOnce(100*time.Millisecond, func() { fired.Store(true) })
	h.Cancel()
	time.Sleep(200 * time.Millisecond)
	if fired.Load() {
		t.Fatal("cancelled function must not fire")
	}
}

func TestSchedulerCancelViaScheduler(t *testing.T) {
	s := sdksched.NewDefaultScheduler()
	var fired atomic.Bool
	h := s.ScheduleOnce(100*time.Millisecond, func() { fired.Store(true) })
	s.Cancel(h)
	time.Sleep(200 * time.Millisecond)
	if fired.Load() {
		t.Fatal("cancelled function must not fire")
	}
}
