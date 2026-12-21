// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package scheduler

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

type handle struct {
	cancel context.CancelFunc
	s      *DefaultScheduler
}

// Cancel stops the task. It is idempotent.
func (h *handle) Cancel() {
	h.cancel()
	h.s.mu.Lock()
	delete(h.s.active, h)
	h.s.mu.Unlock()
}

// DefaultScheduler runs functions in background goroutines. It implements Scheduler and
// RecurringScheduler (Schedule, Dispose). It is safe for concurrent use.
//
// PanicHandler is called when a scheduled function panics. It receives the
// recovered value formatted as an error. Defaults to log.Printf if nil.
// Inject a logger-backed handler via NewDefaultSchedulerWithPanicHandler.
type DefaultScheduler struct {
	PanicHandler func(error)

	mu      sync.Mutex
	active  map[*handle]struct{}
	stopped bool
}

func NewDefaultScheduler() accelbyte.Scheduler { return &DefaultScheduler{} }

// NewDefaultSchedulerWithPanicHandler constructs a DefaultScheduler that forwards
// recovered panics to handler instead of the default log.Printf. Use this to
// route panic events through the SDK logger.
func NewDefaultSchedulerWithPanicHandler(handler func(error)) accelbyte.Scheduler {
	return &DefaultScheduler{PanicHandler: handler}
}

// start registers a handle; after Dispose it returns an already-cancelled one.
func (s *DefaultScheduler) start() (context.Context, *handle) {
	ctx, cancel := context.WithCancel(context.Background())
	h := &handle{cancel: cancel, s: s}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		cancel()
		return ctx, h
	}
	if s.active == nil {
		s.active = map[*handle]struct{}{}
	}
	s.active[h] = struct{}{}
	return ctx, h
}

// run calls fn, routing a panic to the handler so one bad task cannot kill the process.
func (s *DefaultScheduler) run(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			err := fmt.Errorf("scheduled function panicked: %v", r)
			if s.PanicHandler != nil {
				s.PanicHandler(err)
			} else {
				log.Printf("[accelbyte/scheduler] %v", err)
			}
		}
	}()
	fn()
}

func (s *DefaultScheduler) ScheduleOnce(delay time.Duration, fn func()) accelbyte.SchedulerHandle {
	ctx, h := s.start()
	go func() {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-t.C:
			s.run(fn)
			h.Cancel() // one-shot: finished, drop the registration
		case <-ctx.Done():
		}
	}()
	return h
}

// Schedule runs fn every interval until the handle is cancelled or Dispose is called.
// The first run is one interval from now. A run that outlasts the interval delays the next.
func (s *DefaultScheduler) Schedule(interval time.Duration, fn func()) accelbyte.SchedulerHandle {
	if interval <= 0 {
		interval = time.Millisecond
	}
	ctx, h := s.start()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				s.run(fn)
			case <-ctx.Done():
				return
			}
		}
	}()
	return h
}

func (s *DefaultScheduler) Cancel(h accelbyte.SchedulerHandle) { h.Cancel() }

// Dispose cancels every active task. Tasks scheduled afterwards are born cancelled.
func (s *DefaultScheduler) Dispose() {
	s.mu.Lock()
	s.stopped = true
	hs := make([]*handle, 0, len(s.active))
	for h := range s.active {
		hs = append(hs, h)
	}
	s.mu.Unlock()
	for _, h := range hs {
		h.Cancel()
	}
}

var _ accelbyte.RecurringScheduler = (*DefaultScheduler)(nil)
