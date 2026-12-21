// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
)

// fakeScheduler records scheduled callbacks; tests fire them by hand.
type fakeScheduler struct {
	mu      sync.Mutex
	entries []*fakeEntry
}

type fakeEntry struct {
	delay     time.Duration
	fn        func()
	cancelled atomic.Bool
}

func (e *fakeEntry) Cancel() { e.cancelled.Store(true) }

func (s *fakeScheduler) ScheduleOnce(delay time.Duration, fn func()) accelbyte.SchedulerHandle {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := &fakeEntry{delay: delay, fn: fn}
	s.entries = append(s.entries, e)
	return e
}

func (s *fakeScheduler) Cancel(h accelbyte.SchedulerHandle) { h.Cancel() }

// delays returns the delay of every scheduled entry in order.
func (s *fakeScheduler) delays() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]time.Duration, len(s.entries))
	for i, e := range s.entries {
		out[i] = e.delay
	}
	return out
}

// fire runs the newest non-cancelled entry (synchronously) and reports whether one existed.
func (s *fakeScheduler) fire() bool {
	s.mu.Lock()
	var e *fakeEntry
	for i := len(s.entries) - 1; i >= 0; i-- {
		if !s.entries[i].cancelled.Load() {
			e = s.entries[i]
			break
		}
	}
	s.mu.Unlock()
	if e == nil {
		return false
	}
	e.cancelled.Store(true)
	e.fn()
	return true
}

func (s *fakeScheduler) pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.entries {
		if !e.cancelled.Load() {
			n++
		}
	}
	return n
}

func newFakeCM(t *testing.T, storage accelbyte.TokenStorage) (*accelbyte.DefaultCredentialManager, *fakeScheduler) {
	t.Helper()
	fs := &fakeScheduler{}
	cm := accelbyte.NewDefaultCredentialManager(fs, storage, nil)
	t.Cleanup(cm.Stop)
	return cm, fs
}

// duePast80 returns a token past the refresh threshold but not expired.
func duePast80(access, refresh string) *accelbyte.TokenData {
	return &accelbyte.TokenData{
		AccessToken:  access,
		RefreshToken: refresh,
		IssuedAt:     time.Now().Add(-85 * time.Second),
		ExpiresIn:    100,
	}
}

// listenerLog collects listener calls.
type listenerLog struct {
	mu    sync.Mutex
	calls []*accelbyte.TokenData
}

func (l *listenerLog) fn(tok *accelbyte.TokenData) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, tok)
}

func (l *listenerLog) snapshot() []*accelbyte.TokenData {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*accelbyte.TokenData(nil), l.calls...)
}

func TestRefreshReceivesStoredRefreshToken(t *testing.T) {
	cases := []struct{ name, stored, want string }{
		{"with refresh token", "rt-1", "rt-1"},
		{"client credentials, none", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cm, _ := newFakeCM(t, nil)
			_ = cm.StoreToken(duePast80("old", tc.stored))
			var got atomic.Value
			cm.SetRefreshFunc(func(_ context.Context, rt string) (*accelbyte.TokenData, error) {
				got.Store(rt)
				return freshToken("new"), nil
			})
			if _, err := cm.GetToken(context.Background()); err != nil {
				t.Fatal(err)
			}
			if g, _ := got.Load().(string); g != tc.want {
				t.Fatalf("refresh token passed = %q, want %q", g, tc.want)
			}
		})
	}
}

func TestRefreshSuccessStoresAndNotifiesOnce(t *testing.T) {
	storage := auth.NewInMemoryTokenStorage()
	cm, _ := newFakeCM(t, storage)
	_ = cm.StoreToken(duePast80("old", "rt-old"))
	var ll listenerLog
	cm.AddTokenListener("l", ll.fn)
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		// No refresh token in the response: the old one must be kept.
		return &accelbyte.TokenData{AccessToken: "new", ExpiresIn: 3600}, nil
	})

	tok, err := cm.GetToken(context.Background())
	if err != nil || tok != "new" {
		t.Fatalf("GetToken = %q, %v", tok, err)
	}
	calls := ll.snapshot()
	if len(calls) != 1 || calls[0] == nil || calls[0].AccessToken != "new" {
		t.Fatalf("listener calls = %+v, want exactly one with new token", calls)
	}
	if calls[0].RefreshToken != "rt-old" {
		t.Fatalf("listener refresh token = %q, want previous rt-old", calls[0].RefreshToken)
	}
	if calls[0].IssuedAt.IsZero() {
		t.Fatal("IssuedAt not defaulted")
	}
	saved, err := storage.Load("default")
	if err != nil || saved == nil || saved.AccessToken != "new" || saved.RefreshToken != "rt-old" {
		t.Fatalf("storage = %+v, %v", saved, err)
	}
}

func TestRefreshKeepsNewRefreshTokenWhenProvided(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt-old"))
	var ll listenerLog
	cm.AddTokenListener("l", ll.fn)
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		tk := freshToken("new")
		tk.RefreshToken = "rt-new"
		return tk, nil
	})
	if _, err := cm.GetToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := ll.snapshot(); len(c) != 1 || c[0].RefreshToken != "rt-new" {
		t.Fatalf("listener calls = %+v", c)
	}
}

func TestNilTokenWithoutErrorIsTransient(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) { return nil, nil })
	tok, err := cm.GetToken(context.Background())
	if err != nil || tok != "old" {
		t.Fatalf("GetToken = %q, %v; want old token kept", tok, err)
	}
}

func TestConcurrentGetTokenSingleFlight(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))

	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return freshToken("new"), nil
	})

	const n = 20
	var wg sync.WaitGroup
	results := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tok, err := cm.GetToken(context.Background())
			if err != nil {
				t.Errorf("GetToken: %v", err)
			}
			results[i] = tok
		}(i)
	}
	<-started
	waitJoined(t, cm, n-1) // every other caller is parked on the in-flight refresh
	close(release)
	wg.Wait()

	if c := calls.Load(); c != 1 {
		t.Fatalf("refresh fn called %d times, want 1", c)
	}
	for i, r := range results {
		if r != "new" {
			t.Fatalf("caller %d got %q, want new", i, r)
		}
	}
}

func TestSharedRefreshOutcomeReachesAllWaiters(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	release := make(chan struct{})
	started := make(chan struct{})
	var calls atomic.Int32
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return nil, errors.New("boom")
	})
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := cm.GetToken(context.Background())
			if err != nil || tok != "old" {
				t.Errorf("GetToken = %q, %v; want old token", tok, err)
			}
		}()
	}
	<-started
	waitJoined(t, cm, 4)
	close(release)
	wg.Wait()
	if c := calls.Load(); c != 1 {
		t.Fatalf("refresh fn called %d times, want 1", c)
	}
}

func TestRefreshTokenRejectedDropsSession(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"plain", accelbyte.ErrRefreshTokenRejected},
		{"wrapped", fmt.Errorf("grant failed: %w", accelbyte.ErrRefreshTokenRejected)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			storage := auth.NewInMemoryTokenStorage()
			cm, fs := newFakeCM(t, storage)
			_ = cm.StoreToken(duePast80("old", "rt"))
			var ll listenerLog
			cm.AddTokenListener("l", ll.fn)
			cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) { return nil, tc.err })

			_, err := cm.GetToken(context.Background())
			var sdkErr *accelbyte.Error
			if !errors.As(err, &sdkErr) || sdkErr.Kind != accelbyte.ErrorKindAuthError {
				t.Fatalf("GetToken err = %v, want auth error (no token)", err)
			}
			if saved, _ := storage.Load("default"); saved != nil {
				t.Fatalf("storage still holds %+v", saved)
			}
			if c := ll.snapshot(); len(c) != 1 || c[0] != nil {
				t.Fatalf("listener calls = %+v, want one nil", c)
			}
			if p := fs.pending(); p != 0 {
				t.Fatalf("%d scheduler entries still pending, want schedule stopped", p)
			}
		})
	}
}

func TestStoreTokenAfterRejectionRestartsSchedule(t *testing.T) {
	cm, fs := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		return nil, accelbyte.ErrRefreshTokenRejected
	})
	_, _ = cm.GetToken(context.Background())
	_ = cm.StoreToken(freshToken("again"))
	if p := fs.pending(); p != 1 {
		t.Fatalf("pending ticks = %d, want 1 after re-login", p)
	}
}

func TestTransientErrorKeepsOldTokenUntilHardExpiry(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		return nil, errors.New("network down")
	})
	for i := 0; i < 3; i++ {
		tok, err := cm.GetToken(context.Background())
		if err != nil || tok != "old" {
			t.Fatalf("attempt %d: %q, %v", i, tok, err)
		}
	}
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "dead", IssuedAt: time.Now().Add(-200 * time.Second), ExpiresIn: 100})
	if _, err := cm.GetToken(context.Background()); err == nil {
		t.Fatal("expected expiry error")
	}
}

func TestProactiveBackoff(t *testing.T) {
	cm, fs := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var fail atomic.Bool
	fail.Store(true)
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		if fail.Load() {
			return nil, errors.New("transient")
		}
		return freshToken("new"), nil
	})

	want := []time.Duration{
		30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second,
		480 * time.Second, 960 * time.Second, 1920 * time.Second, time.Hour, time.Hour,
	}
	for i, w := range want {
		if !fs.fire() {
			t.Fatalf("tick %d: nothing scheduled", i)
		}
		d := fs.delays()
		if got := d[len(d)-1]; got != w {
			t.Fatalf("tick %d: next delay = %v, want %v", i, got, w)
		}
	}

	fail.Store(false)
	fs.fire() // succeeds, resets
	d := fs.delays()
	if got := d[len(d)-1]; got != 10*time.Second {
		t.Fatalf("after success next delay = %v, want normal 10s", got)
	}
}

func TestBackoffNeverBelowNormalInterval(t *testing.T) {
	t.Setenv("AB_TOKEN_REFRESH_INTERVAL", "2h")
	cm, fs := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		return nil, errors.New("transient")
	})
	fs.fire()
	d := fs.delays()
	if got := d[len(d)-1]; got != 2*time.Hour {
		t.Fatalf("next delay = %v, want normal interval 2h (larger than backoff)", got)
	}
}

func TestStaleRefreshAfterClearTokenDiscarded(t *testing.T) {
	storage := auth.NewInMemoryTokenStorage()
	cm, _ := newFakeCM(t, storage)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var ll listenerLog
	cm.AddTokenListener("l", ll.fn)

	started := make(chan struct{})
	release := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		close(started)
		<-release
		return freshToken("late"), nil
	})
	done := make(chan error, 1)
	go func() { _, err := cm.GetToken(context.Background()); done <- err }()
	<-started
	if err := cm.ClearToken(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("GetToken should fail: token was cleared")
	}
	if _, err := cm.GetToken(context.Background()); err == nil {
		t.Fatal("token must stay cleared")
	}
	if saved, _ := storage.Load("default"); saved != nil {
		t.Fatalf("stale refresh resurrected storage entry: %+v", saved)
	}
	for _, c := range ll.snapshot() {
		if c != nil {
			t.Fatalf("listener got stale token %+v", c)
		}
	}
}

func TestSetRefreshFuncNilDiscardsInFlight(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var ll listenerLog
	cm.AddTokenListener("l", ll.fn)
	started := make(chan struct{})
	release := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		close(started)
		<-release
		return freshToken("late"), nil
	})
	done := make(chan string, 1)
	go func() { tok, _ := cm.GetToken(context.Background()); done <- tok }()
	<-started
	cm.SetRefreshFunc(nil)
	close(release)
	if tok := <-done; tok != "old" {
		t.Fatalf("GetToken = %q, want old (late result discarded)", tok)
	}
	if c := ll.snapshot(); len(c) != 0 {
		t.Fatalf("listener called: %+v", c)
	}
}

func TestStoreTokenDuringRefreshDiscardsRefreshResult(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	started := make(chan struct{})
	release := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		close(started)
		<-release
		return freshToken("from-old-session"), nil
	})
	done := make(chan struct{})
	go func() { _, _ = cm.GetToken(context.Background()); close(done) }()
	<-started
	_ = cm.StoreToken(freshToken("relogin"))
	close(release)
	<-done
	if tok, _ := cm.GetToken(context.Background()); tok != "relogin" {
		t.Fatalf("token = %q, want relogin", tok)
	}
}

func TestRefreshPanicIsTransient(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	clk := newFakeClock()
	accelbyte.SetClockForTest(cm, clk.now)
	_ = cm.StoreToken(duePast80("old", "rt"))
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) { panic("kaboom") })
	tok, err := cm.GetToken(context.Background())
	if err != nil || tok != "old" {
		t.Fatalf("GetToken = %q, %v", tok, err)
	}
	// Single-flight record must be released: a later refresh works once the backoff is over.
	clk.advance(time.Minute)
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) { return freshToken("new"), nil })
	if tok, _ := cm.GetToken(context.Background()); tok != "new" {
		t.Fatalf("token = %q, want new", tok)
	}
}

func TestListenersReplaceRemoveOrderAndPanic(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	var order []string
	var mu sync.Mutex
	rec := func(name string) func(*accelbyte.TokenData) {
		return func(*accelbyte.TokenData) { mu.Lock(); order = append(order, name); mu.Unlock() }
	}
	cm.AddTokenListener("a", rec("a1"))
	cm.AddTokenListener("boom", func(*accelbyte.TokenData) { panic("listener panic") })
	cm.AddTokenListener("c", rec("c"))
	cm.AddTokenListener("a", rec("a2")) // replaces a1, keeps position

	_ = cm.StoreToken(freshToken("x"))
	mu.Lock()
	got := fmt.Sprint(order)
	order = nil
	mu.Unlock()
	if got != "[a2 c]" {
		t.Fatalf("order = %s, want [a2 c] (panic must not break others)", got)
	}

	cm.RemoveTokenListener("a")
	cm.RemoveTokenListener("missing") // no-op
	_ = cm.ClearToken()
	mu.Lock()
	got = fmt.Sprint(order)
	mu.Unlock()
	if got != "[c]" {
		t.Fatalf("after remove order = %s, want [c]", got)
	}
}

func TestListenerGetsCopyAndNilOnClear(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	var ll listenerLog
	cm.AddTokenListener("l", ll.fn)
	in := freshToken("x")
	end := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	in.Bans = []accelbyte.TokenBan{{Ban: "ban1", EndDate: &end, Enabled: true}}
	_ = cm.StoreToken(in)
	_ = cm.ClearToken()

	c := ll.snapshot()
	if len(c) != 2 || c[0] == nil || c[0].AccessToken != "x" || c[1] != nil {
		t.Fatalf("calls = %+v, want [token, nil]", c)
	}
	c[0].AccessToken = "mutated"
	c[0].Bans[0].Ban = "mutated"
	*c[0].Bans[0].EndDate = time.Time{}
	if in.Bans[0].Ban != "ban1" || !in.Bans[0].EndDate.Equal(end) {
		t.Fatal("listener copy aliases the caller's Bans slice or its end dates")
	}
}

func TestListenerMayCallManagerWithoutDeadlock(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	done := make(chan struct{})
	cm.AddTokenListener("l", func(tok *accelbyte.TokenData) {
		if tok != nil {
			_, _ = cm.GetToken(context.Background())
			cm.RemoveTokenListener("l")
		}
	})
	go func() { _ = cm.StoreToken(freshToken("x")); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deadlock: listener re-entered the manager")
	}
}

func TestOnTokenRejected_MatchingTokenRefreshesOnce(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "old", RefreshToken: "rt", IssuedAt: time.Now(), ExpiresIn: 1000})
	var calls atomic.Int32
	release := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		calls.Add(1)
		<-release
		return freshToken("new"), nil
	})
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- cm.OnTokenRejected(context.Background(), "old")
		}()
	}
	waitJoined(t, cm, 9) // nine callers parked on the one in-flight call
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("refresh calls = %d, want 1", n)
	}
	if tok, _ := cm.GetToken(context.Background()); tok != "new" {
		t.Fatalf("token = %q, want new", tok)
	}
}

func TestOnTokenRejected_NonMatchingTokenDoesNotRefresh(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "current", RefreshToken: "rt", IssuedAt: time.Now(), ExpiresIn: 1000})
	var calls atomic.Int32
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		calls.Add(1)
		return freshToken("new"), nil
	})
	if err := cm.OnTokenRejected(context.Background(), "stale"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("refresh fn called for non-matching token")
	}
}

func TestOnTokenRejected_NoRefreshFuncErrors(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "old", IssuedAt: time.Now(), ExpiresIn: 1000})
	if err := cm.OnTokenRejected(context.Background(), "old"); err == nil {
		t.Fatal("want error without refresh function")
	}
}
