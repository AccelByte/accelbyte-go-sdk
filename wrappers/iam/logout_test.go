// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
)

func assertNoToken(t *testing.T, cm accelbyte.CredentialManager) {
	t.Helper()
	if got, err := cm.GetToken(context.Background()); err == nil {
		t.Fatalf("expected no token, got %q", got)
	}
}

func lastCall(t *testing.T, f *fakeAPI) string {
	t.Helper()
	calls := f.callList()
	if len(calls) == 0 {
		t.Fatal("no calls recorded")
	}
	return calls[len(calls)-1]
}

func TestLogoutOrderAndClear(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"grant:password", "logout", "revoke:rt-1", "revoke:at-1"}
	if got := f.callList(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %v want %v", got, want)
	}
	assertNoToken(t, cm)
}

func TestLogoutServerErrorsStillClear(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	f.logoutErr = errors.New("boom")
	f.revokeErr = errors.New("boom")
	if err := o.Logout(context.Background()); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if got := f.callList(); len(got) != 4 {
		t.Fatalf("all three server calls expected, got %v", got)
	}
	assertNoToken(t, cm)
}

func TestLogoutClientTokenRevokesAccessTokenOnly(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	f.grantFn = func(*grantReq) (*userResp, error) { return userTok("ct", ""), nil }
	if _, err := o.LoginClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"grant:client_credentials", "revoke:ct"}
	if got := f.callList(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %v want %v", got, want)
	}
	assertNoToken(t, cm)
}

func TestLogoutWithoutSessionIsNoop(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.callList()) != 0 {
		t.Fatalf("calls %v", f.callList())
	}
}

func TestLogoutCancelledCtxStillRevokes(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := o.Logout(ctx); err != nil {
		t.Fatalf("Logout must return nil, got %v", err)
	}
	want := []string{"grant:password", "logout", "revoke:rt-1", "revoke:at-1"}
	if got := f.callList(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %v want %v", got, want)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, e := range f.serverCtxErrs {
		if e != nil {
			t.Fatalf("server call %d ran on a cancelled ctx: %v", i, e)
		}
		if !f.serverCtxDeadline[i] {
			t.Fatalf("server call %d has no timeout", i)
		}
	}
	assertNoToken(t, cm)
}

// spyCM records the refresh functions installed on the manager.
type spyCM struct {
	*auth.DefaultCredentialManager
	mu   sync.Mutex
	sets []accelbyte.RefreshFunc
}

func (s *spyCM) SetRefreshFunc(fn accelbyte.RefreshFunc) {
	s.mu.Lock()
	s.sets = append(s.sets, fn)
	s.mu.Unlock()
	s.DefaultCredentialManager.SetRefreshFunc(fn)
}

func (s *spyCM) last() accelbyte.RefreshFunc {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sets) == 0 {
		return nil
	}
	return s.sets[len(s.sets)-1]
}

func newSpyWrapper(t *testing.T) (*OAuth2Wrapper, *fakeAPI, *spyCM) {
	t.Helper()
	cm := &spyCM{DefaultCredentialManager: auth.NewDefaultCredentialManager(nil, nil, nil)}
	f := &fakeAPI{}
	return newOAuth2Wrapper(cm, f), f, cm
}

func TestLogoutDetachesRefreshFunc(t *testing.T) {
	o, f, cm := newSpyWrapper(t)
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	installed := cm.last()
	if installed == nil {
		t.Fatal("login must install a refresh function")
	}
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cm.last() != nil {
		t.Fatal("Logout must detach the refresh function (SetRefreshFunc(nil))")
	}
	// the stale function the old session installed is dead too (epoch guard)
	before := len(f.grantList())
	if _, err := installed(context.Background(), "rt-1"); !errors.Is(err, errSessionEnded) {
		t.Fatalf("stale refresh func: %v", err)
	}
	if len(f.grantList()) != before {
		t.Fatal("stale refresh func called the grant")
	}
}

func TestLogoutRevokesNewestRefreshTokenAfterRefresh(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	tok, err := o.LoginWithPassword(context.Background(), "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	f.grantFn = func(*grantReq) (*userResp, error) { return userTok("at-2", "rt-2"), nil }
	expire(t, cm, tok)
	if got, err := cm.GetToken(context.Background()); err != nil || got != "at-2" {
		t.Fatalf("got %q %v", got, err)
	}
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.callList() {
		if c == "revoke:rt-1" {
			t.Fatalf("stale refresh token revoked: %v", f.callList())
		}
	}
	if c := lastCall(t, f); c != "revoke:at-2" {
		t.Fatalf("newest access token must be revoked last: %v", f.callList())
	}
	if got := f.callList(); got[len(got)-2] != "revoke:rt-2" {
		t.Fatalf("newest refresh token must be revoked: %v", got)
	}
}

// A refresh the guard accepted (so the wrapper recorded rt-2) must be revoked by Logout
// even if the manager never delivered it to a listener: wrapper state is the source of truth.
func TestLogoutRevokesTokenRecordedByGuard(t *testing.T) {
	o, f, cm := newSpyWrapper(t)
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	f.grantFn = func(*grantReq) (*userResp, error) { return userTok("at-2", "rt-2"), nil }
	// call the installed guard directly: core is bypassed, no listener event exists
	if _, err := cm.last()(context.Background(), "rt-1"); err != nil {
		t.Fatal(err)
	}
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := lastCall(t, f); c != "revoke:at-2" {
		t.Fatalf("calls %v", f.callList())
	}
	if got := f.callList(); got[len(got)-2] != "revoke:rt-2" {
		t.Fatalf("calls %v", got)
	}
}

func TestLogoutRacesInFlightRefresh(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	tok, err := o.LoginWithPassword(context.Background(), "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	f.grantFn = func(*grantReq) (*userResp, error) {
		close(started)
		<-release
		return userTok("at-2", "rt-2"), nil
	}
	expire(t, cm, tok)
	done := make(chan struct{})
	go func() {
		_, _ = cm.GetToken(context.Background())
		close(done)
	}()
	<-started
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done

	assertNoToken(t, cm)
	if c := lastCall(t, f); c != "revoke:rt-2" {
		t.Fatalf("late refresh token not revoked: %v", f.callList())
	}
	if c := o.currentToken(); c != nil {
		t.Fatalf("current token not cleared: %+v", c)
	}
}

// A refresh result that completes after Logout is neither recorded nor returned, and its
// new refresh token is revoked.
func TestGuardLateResultNotStored(t *testing.T) {
	o, f, cm := newSpyWrapper(t)
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	installed := cm.last()
	started, release := make(chan struct{}), make(chan struct{})
	f.grantFn = func(*grantReq) (*userResp, error) {
		close(started)
		<-release
		return userTok("at-2", "rt-2"), nil
	}
	type res struct {
		tok *accelbyte.TokenData
		err error
	}
	out := make(chan res, 1)
	go func() {
		tk, err := installed(context.Background(), "rt-1")
		out <- res{tk, err}
	}()
	<-started
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(release)
	r := <-out
	if r.tok != nil || !errors.Is(r.err, errSessionEnded) {
		t.Fatalf("late result must be discarded: %+v %v", r.tok, r.err)
	}
	if c := o.currentToken(); c != nil {
		t.Fatalf("late token recorded: %+v", c)
	}
	if c := lastCall(t, f); c != "revoke:rt-2" {
		t.Fatalf("late token not revoked: %v", f.callList())
	}
}

func TestLoginAfterLogoutWorksAndRefreshes(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.grantFn = func(in *grantReq) (*userResp, error) {
		if in.GrantType == "refresh_token" {
			return userTok("at-3", "rt-3"), nil
		}
		return userTok("at-2", "rt-2"), nil
	}
	tok, err := o.LoginWithPassword(context.Background(), "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := cm.GetToken(context.Background()); err != nil || got != "at-2" {
		t.Fatalf("got %q %v", got, err)
	}
	expire(t, cm, tok)
	if got, err := cm.GetToken(context.Background()); err != nil || got != "at-3" {
		t.Fatalf("refresh after relogin: %q %v", got, err)
	}
}

func TestLogoutThenLoginSerialised(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	f.delay = 2 * time.Millisecond
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); _ = o.Logout(context.Background()) }()
		go func() { defer wg.Done(); _, _ = o.LoginWithPassword(context.Background(), "u", "p") }()
	}
	wg.Wait()
	// Logout no longer waits for a login's grant (a login overtaken by Logout ends with
	// errSessionEnded), so login/logout calls may overlap; login-vs-login serialisation is
	// covered by TestConcurrentLoginsDoNotInterleave and TestLoginDifferentKeysSerialise.
	// deterministic end states
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	if got, err := cm.GetToken(context.Background()); err != nil || got != "at-1" {
		t.Fatalf("after final login: %q %v", got, err)
	}
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertNoToken(t, cm)
	if c := o.currentToken(); c != nil {
		t.Fatalf("current after logout: %+v", c)
	}
}
