// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// fakeClock is a hand-driven clock for the on-demand backoff gate.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Now()} }

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// Item 3: on-demand callers must not hammer a failing backend.
func TestOnDemandFailuresAreRateLimitedByBackoff(t *testing.T) {
	cm, fs := newFakeCM(t, nil)
	clk := newFakeClock()
	accelbyte.SetClockForTest(cm, clk.now)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var calls atomic.Int32
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		calls.Add(1)
		return nil, errors.New("iam down")
	})
	get := func() {
		t.Helper()
		if tok, err := cm.GetToken(context.Background()); err != nil || tok != "old" {
			t.Fatalf("GetToken = %q, %v; want old token", tok, err)
		}
	}

	get() // first failure: starts the 30s backoff
	for i := 0; i < 8; i++ {
		get() // gated: no refresh fn call
	}
	if c := calls.Load(); c != 1 {
		t.Fatalf("refresh fn calls = %d during backoff, want 1", c)
	}

	clk.advance(29 * time.Second)
	get()
	if c := calls.Load(); c != 1 {
		t.Fatalf("refresh fn calls = %d at 29s, want 1", c)
	}
	clk.advance(2 * time.Second) // 31s: gate open
	get()
	if c := calls.Load(); c != 2 {
		t.Fatalf("refresh fn calls = %d after 30s backoff, want 2", c)
	}
	clk.advance(59 * time.Second) // second failure doubled the backoff to 60s
	get()
	if c := calls.Load(); c != 2 {
		t.Fatalf("refresh fn calls = %d inside doubled backoff, want 2", c)
	}
	clk.advance(2 * time.Second)
	get()
	if c := calls.Load(); c != 3 {
		t.Fatalf("refresh fn calls = %d, want 3", c)
	}

	// 3 failures (not 11): the proactive tick delay is 120s, schedule unchanged.
	fs.fire()
	d := fs.delays()
	if got := d[len(d)-1]; got != 240*time.Second { // tick itself is failure #4 -> 240s
		t.Fatalf("next tick delay = %v, want 240s (4 counted failures)", got)
	}
}

func TestBackoffGateDoesNotBlockForcedOrExpiredPaths(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	clk := newFakeClock()
	accelbyte.SetClockForTest(cm, clk.now)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		calls.Add(1)
		if fail.Load() {
			return nil, errors.New("iam down")
		}
		return freshToken("new"), nil
	})
	_, _ = cm.GetToken(context.Background()) // failure, backoff running
	if c := calls.Load(); c != 1 {
		t.Fatalf("calls = %d, want 1", c)
	}

	// OnTokenRejected is forced: it refreshes even inside the backoff window.
	fail.Store(false)
	if err := cm.OnTokenRejected(context.Background(), "old"); err != nil {
		t.Fatal(err)
	}
	if c := calls.Load(); c != 2 {
		t.Fatalf("calls = %d, want forced refresh to run", c)
	}
	if tok, _ := cm.GetToken(context.Background()); tok != "new" {
		t.Fatalf("token = %q, want new", tok)
	}

	// A hard-expired token still errors during backoff, without calling the refresh fn.
	fail.Store(true)
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "dead", RefreshToken: "rt", IssuedAt: time.Now().Add(-200 * time.Second), ExpiresIn: 100})
	_, _ = cm.GetToken(context.Background()) // one failing attempt (gate was reset by StoreToken)
	before := calls.Load()
	if _, err := cm.GetToken(context.Background()); err == nil {
		t.Fatal("expected expiry error")
	}
	if calls.Load() != before {
		t.Fatal("refresh fn called during backoff for an expired token")
	}
}

func TestSuccessResetsBackoff(t *testing.T) {
	cm, fs := newFakeCM(t, nil)
	clk := newFakeClock()
	accelbyte.SetClockForTest(cm, clk.now)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var fail atomic.Bool
	fail.Store(true)
	var calls atomic.Int32
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		calls.Add(1)
		if fail.Load() {
			return nil, errors.New("down")
		}
		return duePast80("again", "rt"), nil // stays due
	})
	_, _ = cm.GetToken(context.Background())
	_, _ = cm.GetToken(context.Background())
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1 (gated)", calls.Load())
	}
	fail.Store(false)
	clk.advance(31 * time.Second)
	_, _ = cm.GetToken(context.Background()) // succeeds, gate and failures reset
	_, _ = cm.GetToken(context.Background()) // token still due, gate is open: refreshes again
	if c := calls.Load(); c != 3 {
		t.Fatalf("calls = %d, want 3 (success reopens the gate)", c)
	}
	fs.fire()
	d := fs.delays()
	if got := d[len(d)-1]; got != 10*time.Second {
		t.Fatalf("next tick delay = %v, want normal 10s after success", got)
	}
}

func TestCancelledRefreshDoesNotCountAsFailure(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	clk := newFakeClock()
	accelbyte.SetClockForTest(cm, clk.now)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var calls atomic.Int32
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		calls.Add(1)
		return nil, context.Canceled
	})
	_, _ = cm.GetToken(context.Background())
	_, _ = cm.GetToken(context.Background())
	if c := calls.Load(); c != 2 {
		t.Fatalf("calls = %d, want 2: a cancelled attempt must not start a backoff", c)
	}
}

// recLogger records Warn messages.
type recLogger struct {
	mu    sync.Mutex
	warns []string
}

func (l *recLogger) Warn(msg string, _ ...accelbyte.LogField) {
	l.mu.Lock()
	l.warns = append(l.warns, msg)
	l.mu.Unlock()
}
func (l *recLogger) Info(string, ...accelbyte.LogField)  {}
func (l *recLogger) Debug(string, ...accelbyte.LogField) {}
func (l *recLogger) Error(string, ...accelbyte.LogField) {}
func (l *recLogger) Trace(string, ...accelbyte.LogField) {}
func (l *recLogger) count() int                          { l.mu.Lock(); defer l.mu.Unlock(); return len(l.warns) }

// Item 9: only an external StoreToken warns about a missing IssuedAt.
func TestZeroIssuedAtWarnsOnStoreTokenNotOnRefresh(t *testing.T) {
	lg := &recLogger{}
	cm := accelbyte.NewDefaultCredentialManager(&fakeScheduler{}, nil, lg)
	t.Cleanup(cm.Stop)
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "x", RefreshToken: "rt", ExpiresIn: 100}) // IssuedAt zero
	if lg.count() != 1 {
		t.Fatalf("warns after StoreToken = %d, want 1", lg.count())
	}
	_ = cm.StoreToken(duePast80("old", "rt"))
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		return &accelbyte.TokenData{AccessToken: "new", ExpiresIn: 3600}, nil // no IssuedAt
	})
	tok, err := cm.GetToken(context.Background())
	if err != nil || tok != "new" {
		t.Fatalf("GetToken = %q, %v", tok, err)
	}
	if lg.count() != 1 {
		t.Fatalf("warns after refresh = %d, want still 1 (refresh defaults IssuedAt silently)", lg.count())
	}
}

// Settings-Spec §7: token_refresh_threshold and the backoff base/cap reach the default manager.
func TestClientTokenRefreshSettings(t *testing.T) {
	var refreshed atomic.Int32
	c := accelbyte.NewClient(accelbyte.WithTokenRefreshSettings(accelbyte.TokenRefreshSettings{Threshold: 0.3}))
	defer c.Credentials().ClearToken()
	c.Credentials().SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		refreshed.Add(1)
		return &accelbyte.TokenData{AccessToken: "new", RefreshToken: "r", ExpiresIn: 1000, IssuedAt: time.Now()}, nil
	})
	// 40% of the lifetime consumed: past the 0.3 threshold, below the 0.8 default.
	_ = c.Credentials().StoreToken(&accelbyte.TokenData{AccessToken: "old", RefreshToken: "r", ExpiresIn: 1000, IssuedAt: time.Now().Add(-400 * time.Second)})
	tok, err := c.Credentials().GetToken(context.Background())
	if err != nil || tok != "new" || refreshed.Load() != 1 {
		t.Fatalf("threshold 0.3 must refresh a token 40%% through its life: tok=%q err=%v refreshes=%d", tok, err, refreshed.Load())
	}
}

func TestBackoffDelayWithCustomBaseAndCap(t *testing.T) {
	if got := accelbyte.BackoffDelayWith(1, time.Second, 5*time.Second); got != time.Second {
		t.Fatalf("1 failure = %v, want 1s", got)
	}
	if got := accelbyte.BackoffDelayWith(10, time.Second, 5*time.Second); got != 5*time.Second {
		t.Fatalf("10 failures = %v, want cap 5s", got)
	}
	if got := accelbyte.BackoffDelayWith(2, 0, 0); got != 60*time.Second {
		t.Fatalf("defaults 2 failures = %v, want 60s", got)
	}
}
