// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	iamsvc "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
	models "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2/models"
)

type (
	grantReq = iamsvc.Oauth2GrantTokenRequest
	platReq  = iamsvc.Oauth2GrantByPlatformRequest
	userResp = models.OauthmodelTokenWithDeviceCookieResponse
)

func newTestWrapper(t *testing.T) (*OAuth2Wrapper, *fakeAPI, *auth.DefaultCredentialManager) {
	t.Helper()
	cm := auth.NewDefaultCredentialManager(nil, nil, nil)
	f := &fakeAPI{}
	o := newOAuth2Wrapper(cm, f)
	o.deviceID = func() string { return "dev-1" }
	return o, f, cm
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestLoginWithPassword(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	tok, err := o.LoginWithPassword(context.Background(), "bob", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.grantList()) != 1 || len(f.callList()) != 1 {
		t.Fatalf("calls: %v", f.callList())
	}
	g := f.grantList()[0]
	if g.GrantType != "password" || str(g.Username) != "bob" || str(g.Password) != "pw" {
		t.Fatalf("bad request: %+v", g)
	}
	if tok.AccessToken != "at-1" || tok.RefreshToken != "rt-1" {
		t.Fatalf("returned: %+v", tok)
	}
	got, err := cm.GetToken(context.Background())
	if err != nil || got != "at-1" {
		t.Fatalf("manager token %q %v", got, err)
	}
}

func TestLoginClient(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	f.grantFn = func(*grantReq) (*userResp, error) { return userTok("ct", ""), nil }
	if _, err := o.LoginClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	g := f.grantList()[0]
	if g.GrantType != "client_credentials" || g.Username != nil {
		t.Fatalf("bad request: %+v", g)
	}
	if got, _ := cm.GetToken(context.Background()); got != "ct" {
		t.Fatalf("token %q", got)
	}
}

func TestLoginWithRefreshToken(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	if _, err := o.LoginWithRefreshToken(context.Background(), "old-rt"); err != nil {
		t.Fatal(err)
	}
	g := f.grantList()[0]
	if g.GrantType != "refresh_token" || str(g.RefreshToken) != "old-rt" {
		t.Fatalf("bad request: %+v", g)
	}
}

func TestLoginWithAuthorizationCode(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	if _, err := o.LoginWithAuthorizationCode(context.Background(), "c", "v", "http://r"); err != nil {
		t.Fatal(err)
	}
	g := f.grantList()[0]
	if g.GrantType != "authorization_code" || str(g.Code) != "c" || str(g.CodeVerifier) != "v" || str(g.RedirectUri) != "http://r" {
		t.Fatalf("bad request: %+v", g)
	}
	if _, err := o.LoginWithAuthorizationCode(context.Background(), "c", "", ""); err != nil {
		t.Fatal(err)
	}
	g = f.grantList()[1]
	if g.CodeVerifier != nil || g.RedirectUri != nil {
		t.Fatalf("empty optionals must be omitted: %+v", g)
	}
}

func TestLoginWithPlatformAndDevice(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	if _, err := o.LoginWithPlatform(context.Background(), "steam", "ticket"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.LoginWithDeviceID(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.grantList()) != 0 || len(f.plats) != 2 {
		t.Fatalf("calls: %v", f.callList())
	}
	if f.plats[0].PlatformId != "steam" || str(f.plats[0].PlatformToken) != "ticket" {
		t.Fatalf("platform: %+v", f.plats[0])
	}
	if f.plats[1].PlatformId != "device" || f.plats[1].PlatformToken != nil || str(f.plats[1].DeviceId) != "dev-1" {
		t.Fatalf("device: %+v", f.plats[1])
	}
}

// TestLoginV3Flows: each of the five flows calls its generated operation with the right fields,
// stores and returns the token, honours the held-token shortcut and WithForce, and wires the
// user-session refresh.
func TestLoginV3Flows(t *testing.T) {
	flows := map[string]struct {
		login func(o *OAuth2Wrapper, opts ...LoginOption) (*accelbyte.TokenData, error)
		check func(t *testing.T, f *fakeAPI)
	}{
		"headless": {
			func(o *OAuth2Wrapper, opts ...LoginOption) (*accelbyte.TokenData, error) {
				return o.GenerateTokenForHeadlessAccount(bg, "lt-1", opts...)
			},
			func(t *testing.T, f *fakeAPI) {
				if len(f.headless) == 0 || f.headless[0].LinkingToken != "lt-1" {
					t.Fatalf("headless: %+v", f.headless)
				}
			},
		},
		"mfa": {
			func(o *OAuth2Wrapper, opts ...LoginOption) (*accelbyte.TokenData, error) {
				return o.VerifyMfaCode(bg, "123456", "authenticator", "mt-1", true, opts...)
			},
			func(t *testing.T, f *fakeAPI) {
				if len(f.mfa) == 0 || f.mfa[0].Code != "123456" || f.mfa[0].Factor != "authenticator" ||
					f.mfa[0].MfaToken != "mt-1" || !f.mfa[0].RememberDevice {
					t.Fatalf("mfa: %+v", f.mfa)
				}
			},
		},
		"link": {
			func(o *OAuth2Wrapper, opts ...LoginOption) (*accelbyte.TokenData, error) {
				return o.AuthenticateWithLink(bg, "lt-1", "bob", "pw", opts...)
			},
			func(t *testing.T, f *fakeAPI) {
				if len(f.link) == 0 || f.link[0].LinkingToken != "lt-1" || f.link[0].Username != "bob" ||
					f.link[0].Password != "pw" || f.link[0].ClientId != "cid" {
					t.Fatalf("link: %+v", f.link)
				}
			},
		},
		"simultaneous": {
			func(o *OAuth2Wrapper, opts ...LoginOption) (*accelbyte.TokenData, error) {
				return o.LoginSimultaneous(bg, "steam", "st-1", "psn", "pt-1", opts...)
			},
			func(t *testing.T, f *fakeAPI) {
				if len(f.simul) == 0 || f.simul[0].NativePlatform != "steam" || f.simul[0].NativePlatformTicket != "st-1" ||
					str(f.simul[0].SimultaneousPlatform) != "psn" || str(f.simul[0].SimultaneousTicket) != "pt-1" {
					t.Fatalf("simultaneous: %+v", f.simul)
				}
			},
		},
		"exchange": {
			func(o *OAuth2Wrapper, opts ...LoginOption) (*accelbyte.TokenData, error) {
				return o.ExchangeToken(bg, "code-1", opts...)
			},
			func(t *testing.T, f *fakeAPI) {
				if len(f.exchange) == 0 || f.exchange[0].Code != "code-1" {
					t.Fatalf("exchange: %+v", f.exchange)
				}
			},
		},
	}
	for name, fl := range flows {
		t.Run(name, func(t *testing.T) {
			o, f, cm := newTestWrapper(t)
			o.clientCreds = func() (string, string) { return "cid", "sec" }
			tok, err := fl.login(o)
			if err != nil {
				t.Fatal(err)
			}
			fl.check(t, f)
			if tok.AccessToken != "at-v3" || tok.RefreshToken != "rt-v3" {
				t.Fatalf("token: %+v", tok)
			}
			if got, _ := cm.GetToken(bg); got != "at-v3" || o.currentToken() != tok {
				t.Fatalf("stored %q, current %v", got, o.currentToken())
			}
			// same identity: held token, no second call; WithForce: a second call
			if again, err := fl.login(o); err != nil || again != tok || len(f.callList()) != 1 {
				t.Fatalf("held: %v calls=%v", err, f.callList())
			}
			if _, err := fl.login(o, WithForce()); err != nil || len(f.callList()) != 2 {
				t.Fatalf("force: %v calls=%v", err, f.callList())
			}
			// user-session refresh: a refresh_token grant with the refresh token of the login
			f.grantFn = func(*grantReq) (*userResp, error) { return userTok("at-2", "rt-2"), nil }
			expire(t, cm, o.currentToken())
			if got, err := cm.GetToken(bg); err != nil || got != "at-2" {
				t.Fatalf("refresh: %q %v", got, err)
			}
			if gs := f.grantList(); len(gs) != 1 || gs[0].GrantType != "refresh_token" || str(gs[0].RefreshToken) != "rt-v3" {
				t.Fatalf("refresh request: %+v", gs)
			}
		})
	}
}

// Every flow has its own identity: another flow, or another credential, is a new grant.
func TestLoginV3FlowsHaveDistinctIdentities(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	steps := []func() error{
		func() error { _, err := o.GenerateTokenForHeadlessAccount(bg, "x"); return err },
		func() error { _, err := o.ExchangeToken(bg, "x"); return err },
		func() error { _, err := o.AuthenticateWithLink(bg, "x", "u", "p"); return err },
		func() error { _, err := o.AuthenticateWithLink(bg, "x", "u", "other"); return err },
		func() error { _, err := o.VerifyMfaCode(bg, "1", "f", "m", false); return err },
		func() error { _, err := o.VerifyMfaCode(bg, "1", "f", "m", true); return err },
		func() error { _, err := o.LoginSimultaneous(bg, "a", "b", "", ""); return err },
		func() error { _, err := o.LoginSimultaneous(bg, "a", "b", "c", ""); return err },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatal(err)
		}
		if n := len(f.callList()); n != i+1 {
			t.Fatalf("step %d: %d calls, want a new grant: %v", i, n, f.callList())
		}
	}
}

func TestLoginV3FlowsWithoutTokenAreErrLoginQueue(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	f.v3Fn = func() (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error) {
		return nil, nil, nil
	}
	if tok, err := o.ExchangeToken(bg, "c"); !errors.Is(err, ErrLoginQueue) || tok != nil {
		t.Fatalf("got %v, %v", tok, err)
	}
	if _, gerr := cm.GetToken(bg); gerr == nil {
		t.Fatal("token must not be stored")
	}
}

func TestLoginQueue(t *testing.T) {
	for name, resp := range map[string]*userResp{
		"blank": {AccessToken: ""}, "whitespace": {AccessToken: "  \t"}, "nil": nil,
	} {
		t.Run(name, func(t *testing.T) {
			o, f, cm := newTestWrapper(t)
			f.grantFn = func(*grantReq) (*userResp, error) { return resp, nil }
			tok, err := o.LoginWithPassword(context.Background(), "u", "p")
			if !errors.Is(err, ErrLoginQueue) || tok != nil {
				t.Fatalf("got %v, %v", tok, err)
			}
			if _, gerr := cm.GetToken(context.Background()); gerr == nil {
				t.Fatal("token must not be stored")
			}
		})
	}
	o, f, _ := newTestWrapper(t)
	f.platFn = func(*platReq) (*models.OauthmodelTokenResponse, error) { return nil, nil }
	if _, err := o.LoginWithDeviceID(context.Background()); !errors.Is(err, ErrLoginQueue) {
		t.Fatalf("platform nil: %v", err)
	}
	var e *accelbyte.Error
	if !errors.As(ErrLoginQueue, &e) || e.Kind != accelbyte.ErrorKindAuthError ||
		e.Message != "login queue is not supported: grant returned no access token" {
		t.Fatalf("ErrLoginQueue shape: %v", ErrLoginQueue)
	}
}

// expire replaces the stored token with an already-expired copy so GetToken refreshes.
func expire(t *testing.T, cm *auth.DefaultCredentialManager, tok *accelbyte.TokenData) {
	t.Helper()
	c := *tok
	c.ExpiresIn = 1
	c.IssuedAt = time.Now().Add(-time.Hour)
	if err := cm.StoreToken(&c); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshFuncUserUsesRefreshGrant(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	tok, err := o.LoginWithPassword(context.Background(), "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	f.grantFn = func(*grantReq) (*userResp, error) { return userTok("at-2", "rt-2"), nil }
	expire(t, cm, tok)
	got, err := cm.GetToken(context.Background())
	if err != nil || got != "at-2" {
		t.Fatalf("got %q %v", got, err)
	}
	gs := f.grantList()
	last := gs[len(gs)-1]
	if last.GrantType != "refresh_token" || str(last.RefreshToken) != "rt-1" {
		t.Fatalf("refresh request: %+v", last)
	}
}

func TestNoRefreshTokenMeansNoRefreshFunc(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	f.grantFn = func(*grantReq) (*userResp, error) { return userTok("at-1", ""), nil }
	tok, err := o.LoginWithPassword(context.Background(), "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.grantList())
	expire(t, cm, tok)
	_, _ = cm.GetToken(context.Background())
	if len(f.grantList()) != before {
		t.Fatal("no refresh function expected without a refresh token")
	}
}

func TestRefreshFuncClientRerunsClientCredentials(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	n := 0
	f.grantFn = func(*grantReq) (*userResp, error) {
		n++
		return userTok(fmt.Sprintf("ct-%d", n), ""), nil
	}
	tok, err := o.LoginClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	expire(t, cm, tok)
	got, err := cm.GetToken(context.Background())
	if err != nil || got != "ct-2" {
		t.Fatalf("got %q %v", got, err)
	}
	for _, g := range f.grantList() {
		if g.GrantType != "client_credentials" {
			t.Fatalf("unexpected grant %q", g.GrantType)
		}
	}
}

func TestRefresh401DropsSession(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	tok, _ := o.LoginWithPassword(context.Background(), "u", "p")
	f.grantFn = func(*grantReq) (*userResp, error) {
		return nil, &accelbyte.Error{Kind: accelbyte.ErrorKindAuthError, Message: "invalid_grant", Response: &accelbyte.ResponseInfo{StatusCode: 401}}
	}
	// OnTokenRejected surfaces the refresh error (GetToken only logs it).
	err := cm.OnTokenRejected(context.Background(), tok.AccessToken)
	if !errors.Is(err, accelbyte.ErrRefreshTokenRejected) {
		t.Fatalf("want rejected, got %v", err)
	}
	if _, err := cm.GetToken(context.Background()); err == nil || !strings.Contains(err.Error(), "no token") {
		t.Fatalf("session must be dropped, got %v", err)
	}
}

func TestRefresh400IsRejected(t *testing.T) {
	err := mapRefreshError(&accelbyte.Error{Response: &accelbyte.ResponseInfo{StatusCode: 400}})
	if !errors.Is(err, accelbyte.ErrRefreshTokenRejected) {
		t.Fatalf("got %v", err)
	}
	other := errors.New("net down")
	if got := mapRefreshError(other); got != other {
		t.Fatalf("transient must pass through, got %v", got)
	}
}

func TestRefresh500KeepsToken(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	tok, _ := o.LoginWithPassword(context.Background(), "u", "p")
	f.grantFn = func(*grantReq) (*userResp, error) {
		return nil, &accelbyte.Error{Kind: accelbyte.ErrorKindServerError, Message: "boom", Response: &accelbyte.ResponseInfo{StatusCode: 500}}
	}
	err := cm.OnTokenRejected(context.Background(), tok.AccessToken)
	if err == nil || errors.Is(err, accelbyte.ErrRefreshTokenRejected) {
		t.Fatalf("want transient error, got %v", err)
	}
	// the session survives: the token is still stored and usable
	got, err := cm.GetToken(context.Background())
	if err != nil || got != "at-1" {
		t.Fatalf("token must be kept: %q %v", got, err)
	}
}

func TestConcurrentLoginsDoNotInterleave(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	f.grantFn = func(*grantReq) (*userResp, error) {
		mu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		return userTok("a", "r"), nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if maxInFlight != 1 {
		t.Fatalf("logins overlapped: %d in flight", maxInFlight)
	}
}

func TestCurrentTokenTracksLoginAndRefresh(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	tok, err := o.LoginWithPassword(context.Background(), "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	if c := o.currentToken(); c == nil || c.RefreshToken != "rt-1" {
		t.Fatalf("after login: %+v", c)
	}
	f.grantFn = func(*grantReq) (*userResp, error) { return userTok("at-2", "rt-2"), nil }
	expire(t, cm, tok)
	if _, err := cm.GetToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := o.currentToken(); c == nil || c.RefreshToken != "rt-2" {
		t.Fatalf("after refresh: %+v", c)
	}
}

func TestLoginWithDeviceIDWithoutAnIdIsAConfigError(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	o.deviceID = func() string { return "" }
	_, err := o.LoginWithDeviceID(context.Background())
	var e *accelbyte.Error
	if !errors.As(err, &e) || e.Kind != accelbyte.ErrorKindConfigError {
		t.Fatalf("want config error, got %v", err)
	}
	if len(f.callList()) != 0 {
		t.Fatalf("no server call expected: %v", f.callList())
	}
	o.deviceID = nil
	if _, err := o.LoginWithDeviceID(context.Background()); err == nil {
		t.Fatal("no provider must fail too")
	}
}

func TestLoginWithDeviceIDSetsDeviceId(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	if _, err := o.LoginWithDeviceID(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := o.LoginWithPlatform(context.Background(), "steam", "ticket"); err != nil {
		t.Fatal(err)
	}
	if str(f.plats[0].DeviceId) != "dev-1" {
		t.Fatalf("device request: %+v", f.plats[0])
	}
	if f.plats[1].DeviceId != nil {
		t.Fatalf("non-device platform must not set DeviceId: %+v", f.plats[1])
	}
}

func TestRefreshFuncPlatformLoginUsesRefreshGrant(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	tok, err := o.LoginWithPlatform(context.Background(), "steam", "ticket")
	if err != nil {
		t.Fatal(err)
	}
	f.grantFn = func(*grantReq) (*userResp, error) { return userTok("at-2", "rt-2"), nil }
	expire(t, cm, tok)
	got, err := cm.GetToken(context.Background())
	if err != nil || got != "at-2" {
		t.Fatalf("got %q %v", got, err)
	}
	gs := f.grantList()
	if len(gs) != 1 || gs[0].GrantType != "refresh_token" || str(gs[0].RefreshToken) != "rt-p" {
		t.Fatalf("refresh request: %+v", gs)
	}
}

func TestClientRefreshErrorsAreNotRejections(t *testing.T) {
	for _, code := range []int{400, 401} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			o, f, cm := newTestWrapper(t)
			f.grantFn = func(*grantReq) (*userResp, error) { return userTok("ct", ""), nil }
			if _, err := o.LoginClient(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.grantFn = func(*grantReq) (*userResp, error) {
				return nil, &accelbyte.Error{Kind: accelbyte.ErrorKindAuthError, Response: &accelbyte.ResponseInfo{StatusCode: code}}
			}
			err := cm.OnTokenRejected(context.Background(), "ct")
			if err == nil || errors.Is(err, accelbyte.ErrRefreshTokenRejected) {
				t.Fatalf("client refresh error must stay transient, got %v", err)
			}
			if got, gerr := cm.GetToken(context.Background()); gerr != nil || got != "ct" {
				t.Fatalf("session must survive: %q %v", got, gerr)
			}
			if c := o.currentToken(); c == nil {
				t.Fatal("current must be kept")
			}
		})
	}
}

func TestUserRefreshRejectionClearsCurrent(t *testing.T) {
	o, f, cm := newTestWrapper(t)
	if _, err := o.LoginWithPassword(context.Background(), "u", "p"); err != nil {
		t.Fatal(err)
	}
	f.grantFn = func(*grantReq) (*userResp, error) {
		return nil, &accelbyte.Error{Kind: accelbyte.ErrorKindAuthError, Response: &accelbyte.ResponseInfo{StatusCode: 401}}
	}
	if err := cm.OnTokenRejected(context.Background(), "at-1"); !errors.Is(err, accelbyte.ErrRefreshTokenRejected) {
		t.Fatalf("want rejected, got %v", err)
	}
	if c := o.currentToken(); c != nil {
		t.Fatalf("current must be cleared, got %+v", c)
	}
	before := len(f.callList())
	if err := o.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.callList(); len(got) != before {
		t.Fatalf("Logout must not call the server for a dropped session: %v", got)
	}
}

func TestNewTwiceDoesNotPanic(t *testing.T) {
	cm := auth.NewDefaultCredentialManager(nil, nil, nil)
	c := accelbyte.NewClient(accelbyte.WithCredentialManager(cm))
	New(c)
	w2 := New(c) // must not panic
	if w2.OAuth2() == nil {
		t.Fatal("nil oauth2 wrapper")
	}
}

// memStorage is a TokenStorage that keeps one token per key in memory.
type memStorage struct {
	mu     sync.Mutex
	tokens map[string]*accelbyte.TokenData
}

func (s *memStorage) Save(key string, tok *accelbyte.TokenData) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokens == nil {
		s.tokens = map[string]*accelbyte.TokenData{}
	}
	s.tokens[key] = tok
	return nil
}

func (s *memStorage) Load(key string) (*accelbyte.TokenData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokens[key], nil
}

func (s *memStorage) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, key)
	return nil
}

func TestLoginWithStoredRefreshToken(t *testing.T) {
	storage := &memStorage{tokens: map[string]*accelbyte.TokenData{
		"default": {AccessToken: "old-at", RefreshToken: "stored-rt"},
	}}
	cm := auth.NewDefaultCredentialManager(nil, storage, nil)
	f := &fakeAPI{}
	o := newOAuth2Wrapper(cm, f)

	if _, err := o.LoginWithStoredRefreshToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	grants := f.grantList()
	if len(grants) != 1 || grants[0].GrantType != "refresh_token" || str(grants[0].RefreshToken) != "stored-rt" {
		t.Fatalf("grants: %+v", grants)
	}
}

func TestLoginWithStoredRefreshTokenFailsWhenNothingIsStored(t *testing.T) {
	o, f, _ := newTestWrapper(t)
	_, err := o.LoginWithStoredRefreshToken(context.Background())
	var e *accelbyte.Error
	if !errors.As(err, &e) || e.Kind != accelbyte.ErrorKindAuthError {
		t.Fatalf("want auth error, got %v", err)
	}
	if len(f.callList()) != 0 {
		t.Fatalf("no server call expected: %v", f.callList())
	}
}
