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
)

// waitJoined blocks until want callers have joined an in-flight refresh. It is the barrier
// that proves callers really are parked on the shared call before the leader is released.
func waitJoined(t *testing.T, cm *accelbyte.DefaultCredentialManager, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for accelbyte.JoinedForTest(cm) < want {
		if time.Now().After(deadline) {
			t.Fatalf("only %d callers joined the in-flight refresh, want %d", accelbyte.JoinedForTest(cm), want)
		}
		time.Sleep(time.Millisecond)
	}
}

func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not finish within %v", what, d)
	}
}

// Item 1: a refresh commit racing ClearToken must be delivered to listeners in apply order,
// so the last thing a listener sees is the nil of the logout.
func TestListenerDeliveryFollowsApplyOrder(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))

	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var seen []string
	cm.AddTokenListener("l", func(tok *accelbyte.TokenData) {
		if tok != nil && tok.AccessToken == "T2" {
			close(entered)
			<-release // the commit is applied; its delivery is still running
		}
		mu.Lock()
		defer mu.Unlock()
		if tok == nil {
			seen = append(seen, "nil")
		} else {
			seen = append(seen, tok.AccessToken)
		}
	})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) { return freshToken("T2"), nil })

	got := make(chan struct{})
	go func() { _, _ = cm.GetToken(context.Background()); close(got) }()
	<-entered
	within(t, 2*time.Second, "ClearToken", func() { _ = cm.ClearToken() })
	close(release)
	<-got

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		s := append([]string(nil), seen...)
		mu.Unlock()
		if len(s) == 2 {
			if s[0] != "T2" || s[1] != "nil" {
				t.Fatalf("listener saw %v, want [T2 nil] (apply order)", s)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("listener saw %v, want [T2 nil]", s)
		}
		time.Sleep(time.Millisecond)
	}
}

// Item 1, stress form: whatever the interleaving, once both finished the listener ends on nil.
func TestListenerEndsOnNilWhenClearRacesRefresh(t *testing.T) {
	for i := 0; i < 200; i++ {
		cm, _ := newFakeCM(t, nil)
		_ = cm.StoreToken(duePast80("old", "rt"))
		var mu sync.Mutex
		var last *accelbyte.TokenData
		cm.AddTokenListener("l", func(tok *accelbyte.TokenData) { mu.Lock(); last = tok; mu.Unlock() })
		cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) { return freshToken("T2"), nil })

		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = cm.GetToken(context.Background()) }()
		go func() { defer wg.Done(); _ = cm.ClearToken() }()
		wg.Wait()
		// Settle: a final no-op store/clear cycle forces the drain to finish.
		deadline := time.Now().Add(2 * time.Second)
		for {
			mu.Lock()
			l := last
			mu.Unlock()
			if l == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("iter %d: listener's last value is %+v after ClearToken; token must stay cleared", i, l)
			}
			time.Sleep(time.Millisecond)
		}
		if _, err := cm.GetToken(context.Background()); err == nil {
			t.Fatalf("iter %d: manager holds a token after ClearToken", i)
		}
	}
}

// Item 2: the shared refresh must not die with the first caller's context.
func TestCancelledLeaderDoesNotFailJoiners(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	var fnCtxErr atomic.Value
	cm.SetRefreshFunc(func(ctx context.Context, _ string) (*accelbyte.TokenData, error) {
		calls.Add(1)
		close(started)
		<-release
		fnCtxErr.Store(ctx.Err() == nil)
		return freshToken("new"), nil
	})

	lctx, cancel := context.WithCancel(context.Background())
	leader := make(chan error, 1)
	go func() { _, err := cm.GetToken(lctx); leader <- err }()
	<-started
	cancel()
	if err := <-leader; err == nil {
		t.Fatal("cancelled leader should return its ctx error")
	}

	joiner := make(chan string, 1)
	go func() { tok, _ := cm.GetToken(context.Background()); joiner <- tok }()
	waitJoined(t, cm, 1)
	close(release)
	if tok := <-joiner; tok != "new" {
		t.Fatalf("joiner got %q, want new", tok)
	}
	if ok, _ := fnCtxErr.Load().(bool); !ok {
		t.Fatal("refresh fn context was cancelled with the leader's context")
	}
	if c := calls.Load(); c != 1 {
		t.Fatalf("refresh fn called %d times, want 1", c)
	}
}

func TestCancelledLeaderDoesNotFailOnTokenRejected(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "old", RefreshToken: "rt", IssuedAt: time.Now(), ExpiresIn: 1000})
	started := make(chan struct{})
	release := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		close(started)
		<-release
		return freshToken("new"), nil
	})

	lctx, cancel := context.WithCancel(context.Background())
	leader := make(chan error, 1)
	go func() { leader <- cm.OnTokenRejected(lctx, "old") }()
	<-started
	cancel()
	if err := <-leader; err == nil {
		t.Fatal("cancelled leader should return its ctx error")
	}

	joiner := make(chan error, 1)
	go func() { joiner <- cm.OnTokenRejected(context.Background(), "old") }()
	waitJoined(t, cm, 1)
	close(release)
	if err := <-joiner; err != nil {
		t.Fatalf("joiner OnTokenRejected = %v, want nil", err)
	}
	if tok, _ := cm.GetToken(context.Background()); tok != "new" {
		t.Fatalf("token = %q, want new", tok)
	}
}

// panicStorage panics in Save while armed.
type panicStorage struct {
	accelbyte.TokenStorage
	armed atomic.Bool
}

func (p *panicStorage) Save(key string, tok *accelbyte.TokenData) error {
	if p.armed.Load() {
		panic("storage exploded")
	}
	return p.TokenStorage.Save(key, tok)
}

// Item 4: a panic outside the refresh fn must not wedge the in-flight state.
func TestPanickingStorageSaveDoesNotWedgeRefresh(t *testing.T) {
	st := &panicStorage{TokenStorage: auth.NewInMemoryTokenStorage()}
	cm, _ := newFakeCM(t, st)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var calls atomic.Int32
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		n := calls.Add(1)
		return duePast80("new"+string(rune('0'+n)), "rt"), nil // stays due, so every GetToken refreshes
	})

	st.armed.Store(true)
	within(t, 3*time.Second, "GetToken with panicking storage", func() {
		if _, err := cm.GetToken(context.Background()); err != nil {
			t.Errorf("GetToken: %v", err)
		}
	})
	st.armed.Store(false)
	within(t, 3*time.Second, "GetToken after panic", func() {
		tok, err := cm.GetToken(context.Background())
		if err != nil || tok != "new2" {
			t.Errorf("GetToken = %q, %v; want fresh refresh (new2)", tok, err)
		}
	})
	if c := calls.Load(); c != 2 {
		t.Fatalf("refresh fn calls = %d, want 2 (first panicked in Save, second must run)", c)
	}
}

// Item 5: in-flight state is released before listeners run, so a listener may refresh.
func TestListenerMayCallRefreshPathsWithoutDeadlock(t *testing.T) {
	cm, _ := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	var calls atomic.Int32
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		if calls.Add(1) == 1 {
			return duePast80("n1", "rt"), nil // still due: the listener's calls must refresh again
		}
		return freshToken("n2"), nil
	})
	listenerDone := make(chan struct{})
	var once sync.Once
	cm.AddTokenListener("l", func(tok *accelbyte.TokenData) {
		if tok == nil || tok.AccessToken != "n1" {
			return
		}
		once.Do(func() {
			defer close(listenerDone)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := cm.OnTokenRejected(ctx, "n1"); err != nil {
				t.Errorf("OnTokenRejected from listener: %v", err)
			}
			if _, err := cm.GetToken(ctx); err != nil {
				t.Errorf("GetToken from listener: %v", err)
			}
		})
	})
	within(t, 5*time.Second, "GetToken", func() { _, _ = cm.GetToken(context.Background()) })
	select {
	case <-listenerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not finish")
	}
	if c := calls.Load(); c != 2 {
		t.Fatalf("refresh fn calls = %d, want 2", c)
	}
}

// Item 6: after SetRefreshFunc(nil) a refresh path must not wait on a stale in-flight call.
func TestNilRefreshFuncDoesNotJoinStaleInflight(t *testing.T) {
	cm, fs := newFakeCM(t, nil)
	_ = cm.StoreToken(duePast80("old", "rt"))
	started := make(chan struct{})
	release := make(chan struct{})
	cm.SetRefreshFunc(func(_ context.Context, _ string) (*accelbyte.TokenData, error) {
		close(started)
		<-release
		return nil, errors.New("late")
	})
	leader := make(chan struct{})
	go func() { _, _ = cm.GetToken(context.Background()); close(leader) }()
	<-started
	cm.SetRefreshFunc(nil)

	// The proactive tick goes through the same path and must return without waiting.
	within(t, 2*time.Second, "tick with nil refresh func", func() { fs.fire() })
	if n := accelbyte.JoinedForTest(cm); n != 0 {
		t.Fatalf("%d callers joined a stale in-flight call", n)
	}
	close(release)
	<-leader
}
