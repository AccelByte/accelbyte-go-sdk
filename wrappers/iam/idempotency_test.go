// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

var bg = context.Background()

// countingGrants makes every grant return a distinct access token "at-<n>" and counts them.
func countingGrants(f *fakeAPI) *atomic.Int32 {
	var n atomic.Int32
	f.grantFn = func(*grantReq) (*userResp, error) {
		return userTok("at-"+string(rune('0'+n.Add(1))), "rt"), nil
	}
	return &n
}

// (a) second same-identity login while the token is valid: no grant, same token.
func TestIdempotentSameIdentityNoGrant(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	n := countingGrants(f)
	t1, err := o.LoginWithPassword(bg, "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	t2, err := o.LoginWithPassword(bg, "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 1 || t1 != t2 {
		t.Fatalf("grants=%d same=%v", n.Load(), t1 == t2)
	}
}

// (b) force always grants.
func TestIdempotentForceGrants(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	n := countingGrants(f)
	if _, err := o.LoginWithPassword(bg, "u", "p"); err != nil {
		t.Fatal(err)
	}
	tok, err := o.LoginWithPassword(bg, "u", "p", WithForce())
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 || tok.AccessToken != "at-2" {
		t.Fatalf("grants=%d tok=%s", n.Load(), tok.AccessToken)
	}
}

// (c) different identity grants, replaces the snapshot; the first identity then grants again.
func TestIdempotentDifferentIdentityReplacesSnapshot(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	n := countingGrants(f)
	if _, err := o.LoginWithPassword(bg, "a", "p"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.LoginWithPassword(bg, "b", "p"); err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Fatalf("grants=%d", n.Load())
	}
	if _, err := o.LoginWithPassword(bg, "b", "p"); err != nil || n.Load() != 2 {
		t.Fatalf("b again: grants=%d %v", n.Load(), err)
	}
	if _, err := o.LoginWithPassword(bg, "a", "p"); err != nil || n.Load() != 3 {
		t.Fatalf("a again: grants=%d %v", n.Load(), err)
	}
}

// (d) N concurrent same-key logins: exactly one grant, one shared token.
func TestIdempotentConcurrentSameKeyJoin(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	n := countingGrants(f)
	f.delay = 50 * time.Millisecond
	const N = 10
	toks := make([]*accelbyte.TokenData, N)
	var wg sync.WaitGroup
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := o.LoginWithPassword(bg, "u", "p")
			if err != nil {
				t.Error(err)
			}
			toks[i] = tok
		}()
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("grants=%d", n.Load())
	}
	for i := range toks {
		if toks[i] == nil || toks[i] != toks[0] {
			t.Fatalf("token %d differs", i)
		}
	}
}

// (e) two concurrent different-key logins: two grants, serialised, last one is the snapshot.
func TestLoginDifferentKeysSerialise(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	n := countingGrants(f)
	f.delay = 40 * time.Millisecond
	var wg sync.WaitGroup
	for _, u := range []string{"a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := o.LoginWithPassword(bg, u, "p"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n.Load() != 2 || f.maxOverlap() != 1 {
		t.Fatalf("grants=%d overlap=%d", n.Load(), f.maxOverlap())
	}
	// the later grant is the held snapshot: logging that identity in again does not grant.
	g := f.grantList()
	last := str(g[len(g)-1].Username)
	if _, err := o.LoginWithPassword(bg, last, "p"); err != nil || n.Load() != 2 {
		t.Fatalf("last identity %q should be held: grants=%d %v", last, n.Load(), err)
	}
}

// (f) a token within 30 s of expiry is not reused.
func TestIdempotentNearExpiryGrants(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	n := countingGrants(f)
	tok, err := o.LoginWithPassword(bg, "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	tok.ExpiresIn = 3600
	tok.IssuedAt = time.Now().Add(-3600*time.Second + 20*time.Second) // 20 s left
	if _, err := o.LoginWithPassword(bg, "u", "p"); err != nil || n.Load() != 2 {
		t.Fatalf("grants=%d %v", n.Load(), err)
	}
}

// (g) a failed login releases the slot; waiters share the error unchanged.
func TestLoginFailureReleasesSlot(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	boom := errors.New("boom")
	var calls atomic.Int32
	f.delay = 30 * time.Millisecond
	f.grantFn = func(*grantReq) (*userResp, error) {
		if calls.Add(1) == 1 {
			return nil, boom
		}
		return userTok("ok", "rt"), nil
	}
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = o.LoginWithPassword(bg, "u", "p") }()
	}
	wg.Wait()
	for i, e := range errs {
		if !errors.Is(e, boom) {
			t.Fatalf("joiner %d: %v", i, e)
		}
	}
	tok, err := o.LoginWithPassword(bg, "u", "p")
	if err != nil || tok.AccessToken != "ok" {
		t.Fatalf("next login: %v %v", tok, err)
	}
}

// A waiter's ctx cancellation abandons only its own wait.
func TestWaiterCancelAbandonsOnlyItself(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	f.delay = 100 * time.Millisecond
	leader := make(chan error, 1)
	go func() { _, err := o.LoginWithPassword(bg, "u", "p"); leader <- err }()
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(bg, 10*time.Millisecond)
	defer cancel()
	if _, err := o.LoginWithPassword(ctx, "u", "p"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter: %v", err)
	}
	if err := <-leader; err != nil {
		t.Fatalf("leader: %v", err)
	}
	if o.currentToken() == nil {
		t.Fatal("leader's login must still store")
	}
}

// (h) logout during an in-flight login: session-ended error, nothing stored.
func TestLogoutDuringLoginDiscardsToken(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	started, release := make(chan struct{}), make(chan struct{})
	f.grantFn = func(*grantReq) (*userResp, error) {
		close(started)
		<-release
		return userTok("late", "rt-late"), nil
	}
	out := make(chan error, 1)
	go func() { _, err := o.LoginWithPassword(bg, "u", "p"); out <- err }()
	<-started
	if err := o.Logout(bg); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-out; !errors.Is(err, errSessionEnded) {
		t.Fatalf("want errSessionEnded, got %v", err)
	}
	assertNoToken(t, cm)
	if o.currentToken() != nil {
		t.Fatal("current must stay empty")
	}
}

// (i) after logout the next login grants again.
func TestLoginAfterLogoutGrantsAgain(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	n := countingGrants(f)
	if _, err := o.LoginWithPassword(bg, "u", "p"); err != nil {
		t.Fatal(err)
	}
	if err := o.Logout(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := o.LoginWithPassword(bg, "u", "p"); err != nil || n.Load() != 2 {
		t.Fatalf("grants=%d %v", n.Load(), err)
	}
}

// Platform and client logins share the same entry.
func TestIdempotentPlatformAndClient(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	for i := 0; i < 2; i++ {
		if _, err := o.LoginWithPlatform(bg, "steam", "t"); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.plats) != 1 {
		t.Fatalf("platform grants=%d", len(f.plats))
	}
	if _, err := o.LoginWithDeviceID(bg); err != nil || len(f.plats) != 2 {
		t.Fatalf("device: %d %v", len(f.plats), err)
	}
	for i := 0; i < 2; i++ {
		if _, err := o.LoginClient(bg); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.grantList()) != 1 {
		t.Fatalf("client grants=%d", len(f.grantList()))
	}
}
