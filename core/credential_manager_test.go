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
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/scheduler"
)

func newCM(t *testing.T) *accelbyte.DefaultCredentialManager {
	t.Helper()
	cm := accelbyte.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), auth.NewNoOpTokenStorage(), nil)
	t.Cleanup(func() { cm.Stop() })
	return cm
}

func TestGetTokenFailsWithoutStoredToken(t *testing.T) {
	cm := newCM(t)
	_, err := cm.GetToken(context.Background())
	if err == nil {
		t.Fatal("expected error when no token stored")
	}
}

func TestStoreTokenAndGetToken(t *testing.T) {
	cm := newCM(t)
	td := &accelbyte.TokenData{
		AccessToken: "abc",
		IssuedAt:    time.Now(),
		ExpiresIn:   3600,
	}
	if err := cm.StoreToken(td); err != nil {
		t.Fatal(err)
	}
	tok, err := cm.GetToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tok != "abc" {
		t.Fatalf("expected abc, got %s", tok)
	}
}

func TestClearToken(t *testing.T) {
	cm := newCM(t)
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "x", ExpiresIn: 3600, IssuedAt: time.Now()})
	_ = cm.ClearToken()
	_, err := cm.GetToken(context.Background())
	if err == nil {
		t.Fatal("expected error after ClearToken")
	}
}

func TestStopDoesNotClearToken(t *testing.T) {
	cm := newCM(t)
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "alive", ExpiresIn: 3600, IssuedAt: time.Now()})
	cm.Stop()
	tok, err := cm.GetToken(context.Background())
	if err != nil {
		t.Fatalf("expected token after Stop, got error: %v", err)
	}
	if tok != "alive" {
		t.Fatalf("expected 'alive', got %s", tok)
	}
}

func TestAutoRefreshTriggeredAt80Percent(t *testing.T) {
	var refreshCalled atomic.Bool
	cm := newCM(t)

	issuedAt := time.Now().Add(-85 * time.Second)
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "old",
		IssuedAt:    issuedAt,
		ExpiresIn:   100,
	})

	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		refreshCalled.Store(true)
		return freshToken("new"), nil
	})

	tok, err := cm.GetToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tok != "new" {
		t.Fatalf("expected refreshed token 'new', got %s", tok)
	}
	if !refreshCalled.Load() {
		t.Fatal("refresh function was not called")
	}
}

func TestRefreshErrorPreservesOldToken(t *testing.T) {
	cm := newCM(t)
	issuedAt := time.Now().Add(-85 * time.Second)
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "old",
		IssuedAt:    issuedAt,
		ExpiresIn:   100,
	})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		return nil, errors.New("refresh failed")
	})
	tok, err := cm.GetToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tok != "old" {
		t.Fatalf("expected old token on refresh failure, got %s", tok)
	}
}

func TestConcurrentGetTokenOnlyRefreshesOnce(t *testing.T) {
	var refreshCount atomic.Int32

	cm := newCM(t)
	issuedAt := time.Now().Add(-85 * time.Second)
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "old",
		IssuedAt:    issuedAt,
		ExpiresIn:   100,
	})

	release := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		refreshCount.Add(1)
		<-release
		return freshToken("new"), nil
	})

	const goroutines = 10
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for range goroutines {
		go func() {
			defer wg.Done()
			tok, err := cm.GetToken(context.Background())
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if tok == "" {
				t.Errorf("got empty token")
			}
		}()
	}
	waitJoined(t, cm, goroutines-1) // all other callers parked on the shared refresh
	close(release)
	wg.Wait()

	if n := refreshCount.Load(); n != 1 {
		t.Fatalf("expected exactly 1 refresh call, got %d", n)
	}
}

// TestBackgroundTickDrivesRefresh proves the recursive scheduler tick path fires,
// not just the on-demand GetToken refresh. Uses a 50ms interval so the test is fast.
func TestBackgroundTickDrivesRefresh(t *testing.T) {
	t.Setenv("AB_TOKEN_REFRESH_INTERVAL", "50ms")

	var refreshCalled atomic.Bool
	done := make(chan struct{})

	cm := accelbyte.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), auth.NewNoOpTokenStorage(), nil)
	t.Cleanup(func() { cm.Stop() })

	// Token already past 80% threshold so maybeRefresh fires immediately on first tick.
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "old",
		IssuedAt:    time.Now().Add(-85 * time.Second),
		ExpiresIn:   100,
	})

	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		if refreshCalled.CompareAndSwap(false, true) {
			close(done)
		}
		return freshToken("new"), nil
	})

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("background tick did not trigger refresh within 500ms")
	}
}

func TestHardExpiredTokenWithNoRefreshFunc(t *testing.T) {
	cm := newCM(t)
	// Token fully expired: IssuedAt 200s ago, ExpiresIn 100s → elapsed > lifetime.
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "dead",
		IssuedAt:    time.Now().Add(-200 * time.Second),
		ExpiresIn:   100,
	})
	_, err := cm.GetToken(context.Background())
	if err == nil {
		t.Fatal("expected error for hard-expired token with no refreshFunc")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) || sdkErr.Kind != accelbyte.ErrorKindAuthError {
		t.Fatalf("expected ErrorKindAuthError, got %v", err)
	}
}

func TestHardExpiredTokenWithFailingRefreshFunc(t *testing.T) {
	cm := newCM(t)
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "dead",
		IssuedAt:    time.Now().Add(-200 * time.Second),
		ExpiresIn:   100,
	})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		return nil, errors.New("refresh failed")
	})
	_, err := cm.GetToken(context.Background())
	if err == nil {
		t.Fatal("expected error for hard-expired token after failing refresh")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) || sdkErr.Kind != accelbyte.ErrorKindAuthError {
		t.Fatalf("expected ErrorKindAuthError, got %v", err)
	}
}

func TestStoreTokenRejectsNil(t *testing.T) {
	cm := newCM(t)
	err := cm.StoreToken(nil)
	if err == nil {
		t.Fatal("expected error for nil token")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
}

func TestErrNoTokenIsSDKError(t *testing.T) {
	cm := newCM(t)
	_, err := cm.GetToken(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) || sdkErr.Kind != accelbyte.ErrorKindAuthError {
		t.Fatalf("expected ErrorKindAuthError for no-token case, got %v", err)
	}
}

// TestStopStoreTokenNoOrphanedTick verifies that calling Stop() then StoreToken() while
// a background tick is mid-flight does not spawn a second, un-cancellable tick chain.
// The generation counter in startScheduler/Stop prevents the orphan. Driven by a fake
// scheduler: the assertions are on scheduled entries, not on elapsed time.
func TestStopStoreTokenNoOrphanedTick(t *testing.T) {
	cm, fs := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("tok", "rt")) // past 80%: the tick attempts a refresh

	started := make(chan struct{})
	release := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		close(started)
		<-release
		return freshToken("fresh"), nil
	})

	tickDone := make(chan struct{})
	go func() { fs.fire(); close(tickDone) }() // runs the tick synchronously; blocks in the refresh
	<-started

	// Stop + immediately re-store a new token (logout -> login) while the tick is mid-flight.
	cm.Stop()
	_ = cm.StoreToken(freshToken("new"))
	if p := fs.pending(); p != 1 {
		t.Fatalf("pending ticks after restart = %d, want 1", p)
	}

	close(release)
	<-tickDone // the old tick finished; it must not re-arm its own (stale) chain

	if p := fs.pending(); p != 1 {
		t.Fatalf("pending ticks = %d, want exactly the new chain", p)
	}
	if n := len(fs.delays()); n != 2 {
		t.Fatalf("scheduled %d ticks in total, want 2 (initial + restart; stale tick must not re-arm)", n)
	}

	cm.Stop()
	if p := fs.pending(); p != 0 {
		t.Fatalf("pending ticks after final Stop = %d, want 0", p)
	}
}

// TestZeroExpiresInTreatedAsExpired verifies that a token with ExpiresIn==0 (zero-value,
// e.g. from a malformed login response) is treated as expired / needs-refresh rather than
// being served indefinitely (fail-closed, not fail-open).
func TestZeroExpiresInTreatedAsExpired(t *testing.T) {
	cm := newCM(t)
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "tok",
		IssuedAt:    time.Now(),
		ExpiresIn:   0, // zero-value — unknown lifetime
	})
	_, err := cm.GetToken(context.Background())
	if err == nil {
		t.Fatal("expected error for ExpiresIn==0 token with no refreshFunc")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) || sdkErr.Kind != accelbyte.ErrorKindAuthError {
		t.Fatalf("expected ErrorKindAuthError, got %v", err)
	}
}

// TestZeroExpiresInTriggersRefresh verifies that ExpiresIn==0 triggers the refreshFunc
// (needsRefresh returns true), and the refreshed token is served.
func TestZeroExpiresInTriggersRefresh(t *testing.T) {
	cm := newCM(t)
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "stale",
		IssuedAt:    time.Now(),
		ExpiresIn:   0,
	})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		return freshToken("fresh"), nil
	})
	tok, err := cm.GetToken(context.Background())
	if err != nil {
		t.Fatalf("expected refreshed token, got error: %v", err)
	}
	if tok != "fresh" {
		t.Fatalf("expected 'fresh', got %q", tok)
	}
}

// TestWaiterBoundedByOwnContextWhileRefreshRuns checks that a caller that joins an in-flight
// refresh stops waiting when its own ctx expires, without cancelling the shared refresh,
// which still completes and installs its token for later callers.
func TestWaiterBoundedByOwnContextWhileRefreshRuns(t *testing.T) {
	cm := newCM(t)
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "old",
		IssuedAt:    time.Now().Add(-85 * time.Second),
		ExpiresIn:   100,
	})

	started := make(chan struct{}, 1) // buffered: never drops the signal
	release := make(chan struct{})
	var finished atomic.Bool
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		finished.Store(true)
		return freshToken("new"), nil
	})

	leader := make(chan string, 1)
	go func() { tok, _ := cm.GetToken(context.Background()); leader <- tok }()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := cm.GetToken(ctx)
	if err == nil {
		t.Fatal("expected context error from short-deadline waiter")
	}
	if finished.Load() {
		t.Fatal("waiter returned only after the refresh finished; its own ctx did not bound the wait")
	}

	close(release) // the shared refresh was not cancelled by the waiter and still completes
	if tok := <-leader; tok != "new" {
		t.Fatalf("leader got %q, want new", tok)
	}
}

// TestZeroIssuedAtDefaultedToNow verifies that StoreToken defaults a zero IssuedAt to time.Now()
// rather than letting the token appear permanently expired (time.Since(zero) ≈ decades).
func TestZeroIssuedAtDefaultedToNow(t *testing.T) {
	cm := newCM(t)
	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "tok",
		// IssuedAt intentionally omitted (zero value)
		ExpiresIn: 3600,
	})
	tok, err := cm.GetToken(context.Background())
	if err != nil {
		t.Fatalf("expected token when IssuedAt zero-defaulted to now, got error: %v", err)
	}
	if tok != "tok" {
		t.Fatalf("expected 'tok', got %q", tok)
	}
}

// TestBackgroundTickContextBounded verifies that a hanging refreshFunc is cancelled after
// AB_TOKEN_REFRESH_TIMEOUT elapses, and the tick chain re-arms (with backoff) rather than
// wedging permanently.
func TestBackgroundTickContextBounded(t *testing.T) {
	t.Setenv("AB_TOKEN_REFRESH_TIMEOUT", "20ms")

	cm, fs := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("tok", "rt"))
	var ctxCancelled atomic.Bool
	cm.SetRefreshFunc(func(ctx context.Context, _ string) (*accelbyte.TokenData, error) {
		<-ctx.Done() // wait for the bounded timeout to fire
		ctxCancelled.Store(true)
		return nil, ctx.Err()
	})

	fs.fire() // returns only once the manager's timeout cancelled the refresh
	if !ctxCancelled.Load() {
		t.Fatal("refreshFunc ctx was not cancelled by manager timeout")
	}
	if p := fs.pending(); p != 1 {
		t.Fatalf("pending ticks = %d, want 1: chain must re-arm after a timed-out refresh", p)
	}
}

// TestEnvVarParsingFallsBackToDefault verifies that invalid, out-of-range, and empty values
// for the env-var knobs all fall back to documented defaults rather than producing undefined behavior.
// Tested indirectly: invalid threshold → token at 85% of 100s lifetime still refreshes (default 80%).
func TestEnvVarThresholdInvalidFallsToDefault(t *testing.T) {
	cases := []string{"", "not-a-number", "0", "1", "1.5", "-0.5"}
	for _, bad := range cases {
		t.Run("threshold="+bad, func(t *testing.T) {
			t.Setenv("AB_TOKEN_REFRESH_THRESHOLD", bad)
			var refreshCalled atomic.Bool
			cm := accelbyte.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), auth.NewNoOpTokenStorage(), nil)
			t.Cleanup(func() { cm.Stop() })

			// 85s elapsed of 100s lifetime → past 80% default threshold.
			_ = cm.StoreToken(&accelbyte.TokenData{
				AccessToken: "old",
				IssuedAt:    time.Now().Add(-85 * time.Second),
				ExpiresIn:   100,
			})
			cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
				refreshCalled.Store(true)
				return freshToken("new"), nil
			})
			tok, err := cm.GetToken(context.Background())
			if err != nil {
				t.Fatalf("GetToken error: %v", err)
			}
			if tok != "new" || !refreshCalled.Load() {
				t.Fatalf("expected refresh with default threshold; got token=%q refreshed=%v", tok, refreshCalled.Load())
			}
		})
	}
}

func TestEnvVarIntervalInvalidFallsToDefault(t *testing.T) {
	cases := []string{"", "not-a-duration", "0", "-5s"}
	for _, bad := range cases {
		t.Run("interval="+bad, func(t *testing.T) {
			t.Setenv("AB_TOKEN_REFRESH_INTERVAL", bad)
			// Just confirm the manager starts without panic; default interval is 10s so
			// no tick fires in this test window — we only verify no crash/panic.
			cm := accelbyte.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), auth.NewNoOpTokenStorage(), nil)
			t.Cleanup(func() { cm.Stop() })
			_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "tok", IssuedAt: time.Now(), ExpiresIn: 3600})
			tok, err := cm.GetToken(context.Background())
			if err != nil || tok != "tok" {
				t.Fatalf("expected valid token; got tok=%q err=%v", tok, err)
			}
		})
	}
}

func TestEnvVarRefreshTimeoutInvalidFallsToDefault(t *testing.T) {
	cases := []string{"", "not-a-duration", "0", "-1s"}
	for _, bad := range cases {
		t.Run("timeout="+bad, func(t *testing.T) {
			t.Setenv("AB_TOKEN_REFRESH_TIMEOUT", bad)
			// Confirm manager starts and serves token; default 30s timeout means no
			// premature cancellation in a fast test.
			cm := accelbyte.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), auth.NewNoOpTokenStorage(), nil)
			t.Cleanup(func() { cm.Stop() })
			_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "tok", IssuedAt: time.Now(), ExpiresIn: 3600})
			tok, err := cm.GetToken(context.Background())
			if err != nil || tok != "tok" {
				t.Fatalf("expected valid token; got tok=%q err=%v", tok, err)
			}
		})
	}
}

// TestOnDemandRefreshContextBounded verifies that the on-demand refresh path in GetToken
// is bounded by envRefreshTimeout even when the caller passes context.Background().
// A hung refreshFunc is cancelled by the manager's own timeout, releasing refreshing=true
// so subsequent refresh attempts are not permanently wedged.
func TestOnDemandRefreshContextBounded(t *testing.T) {
	t.Setenv("AB_TOKEN_REFRESH_TIMEOUT", "50ms")

	refreshCancelled := make(chan struct{})

	cm := accelbyte.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), auth.NewNoOpTokenStorage(), nil)
	t.Cleanup(func() { cm.Stop() })
	clk := newFakeClock()
	accelbyte.SetClockForTest(cm, clk.now)

	_ = cm.StoreToken(&accelbyte.TokenData{
		AccessToken: "old",
		IssuedAt:    time.Now().Add(-85 * time.Second),
		ExpiresIn:   100,
	})

	var calls atomic.Int32
	cm.SetRefreshFunc(func(ctx context.Context, _ string) (*accelbyte.TokenData, error) {
		n := calls.Add(1)
		if n == 1 {
			// First call: hang until ctx is cancelled by the manager's timeout.
			<-ctx.Done()
			close(refreshCancelled)
			return nil, ctx.Err()
		}
		// Second call: provide a valid token.
		return freshToken("new"), nil
	})

	// First GetToken triggers on-demand refresh; manager cancels it after 50ms.
	_, _ = cm.GetToken(context.Background())

	select {
	case <-refreshCancelled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("refreshFunc was not cancelled by manager timeout")
	}

	// After the timeout the in-flight record is released; once the failure backoff is over a
	// second GetToken refreshes successfully.
	clk.advance(time.Minute)
	tok, err := cm.GetToken(context.Background())
	if err != nil {
		t.Fatalf("expected successful refresh after bounded timeout, got error: %v", err)
	}
	if tok != "new" {
		t.Fatalf("expected 'new', got %q", tok)
	}
}

// TestStorageRestoresSurvivedToken verifies that a token persisted in storage is
// loaded back by a newly constructed DefaultCredentialManager — the survive-restart path.
func TestStorageRestoresSurvivedToken(t *testing.T) {
	storage := auth.NewInMemoryTokenStorage()

	cm1 := accelbyte.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), storage, nil)
	t.Cleanup(func() { cm1.Stop() })
	_ = cm1.StoreToken(&accelbyte.TokenData{
		AccessToken: "persisted",
		IssuedAt:    time.Now(),
		ExpiresIn:   3600,
	})

	// Second manager constructed fresh, sharing the same storage.
	cm2 := accelbyte.NewDefaultCredentialManager(scheduler.NewDefaultScheduler(), storage, nil)
	t.Cleanup(func() { cm2.Stop() })

	tok, err := cm2.GetToken(context.Background())
	if err != nil {
		t.Fatalf("expected restored token, got error: %v", err)
	}
	if tok != "persisted" {
		t.Fatalf("expected 'persisted', got %q", tok)
	}
}

func freshToken(access string) *accelbyte.TokenData {
	return &accelbyte.TokenData{AccessToken: access, IssuedAt: time.Now(), ExpiresIn: 3600}
}
