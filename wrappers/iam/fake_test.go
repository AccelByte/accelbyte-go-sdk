// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"sync"
	"time"

	iamsvc "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
	models "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2/models"
)

// fakeAPI is a recording oauth2API double.
type fakeAPI struct {
	mu     sync.Mutex
	calls  []string
	grants []*iamsvc.Oauth2GrantTokenRequest
	plats  []*iamsvc.Oauth2GrantByPlatformRequest

	// Requests of the other login operations, in call order. Their response is a token
	// "at-v3" / "rt-v3" unless v3Fn overrides it.
	headless []*iamsvc.Oauth2GenerateTokenForHeadlessAccountRequest
	mfa      []*iamsvc.Oauth2VerifyMfaCodeRequest
	link     []*iamsvc.Oauth2AuthenticateWithLinkRequest
	simul    []*iamsvc.Oauth2LoginSimultaneousRequest
	exchange []*iamsvc.Oauth2ExchangeTokenRequest
	v3Fn     func() (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error)

	// grantFn / platFn override the response; defaults return a valid token.
	grantFn func(in *iamsvc.Oauth2GrantTokenRequest) (*models.OauthmodelTokenWithDeviceCookieResponse, error)
	platFn  func(in *iamsvc.Oauth2GrantByPlatformRequest) (*models.OauthmodelTokenResponse, error)

	// logoutErr / revokeErr are returned by Logout / RevokeToken.
	logoutErr error
	revokeErr error

	// delay makes every call take that long; inFlight / maxInFlight count overlapping calls.
	delay       time.Duration
	inFlight    int
	maxInFlight int

	// serverCtxErrs records ctx.Err() seen by Logout / RevokeToken; serverCtxDeadline whether a deadline was set.
	serverCtxErrs     []error
	serverCtxDeadline []bool
}

// enter / exit track overlapping calls into the fake.
func (f *fakeAPI) enter() {
	f.mu.Lock()
	f.inFlight++
	if f.inFlight > f.maxInFlight {
		f.maxInFlight = f.inFlight
	}
	d := f.delay
	f.mu.Unlock()
	if d > 0 {
		time.Sleep(d)
	}
}

func (f *fakeAPI) exit() {
	f.mu.Lock()
	f.inFlight--
	f.mu.Unlock()
}

func (f *fakeAPI) maxOverlap() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.maxInFlight
}

func (f *fakeAPI) GrantToken(_ context.Context, in *iamsvc.Oauth2GrantTokenRequest) (*iamsvc.Oauth2GrantTokenResult, error) {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	cp := *in
	f.calls = append(f.calls, "grant:"+in.GrantType)
	f.grants = append(f.grants, &cp)
	fn := f.grantFn
	f.mu.Unlock()
	if fn != nil {
		tok, err := fn(&cp)
		if err != nil {
			return nil, err
		}
		return &iamsvc.Oauth2GrantTokenResult{OK: tok}, nil
	}
	return &iamsvc.Oauth2GrantTokenResult{OK: userTok("at-1", "rt-1")}, nil
}

func (f *fakeAPI) GrantByPlatform(_ context.Context, in *iamsvc.Oauth2GrantByPlatformRequest) (*iamsvc.Oauth2GrantByPlatformResult, error) {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	cp := *in
	f.calls = append(f.calls, "platform:"+in.PlatformId)
	f.plats = append(f.plats, &cp)
	fn := f.platFn
	f.mu.Unlock()
	if fn != nil {
		tok, err := fn(&cp)
		if err != nil {
			return nil, err
		}
		return &iamsvc.Oauth2GrantByPlatformResult{OK: tok}, nil
	}
	rt := "rt-p"
	return &iamsvc.Oauth2GrantByPlatformResult{OK: &models.OauthmodelTokenResponse{AccessToken: "at-p", RefreshToken: &rt, ExpiresIn: 100, Namespace: "ns"}}, nil
}

// v3Result is the response of the headless, mfa, link, simultaneous and exchange operations.
func (f *fakeAPI) v3Result() (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error) {
	f.mu.Lock()
	fn := f.v3Fn
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	rt := "rt-v3"
	return &models.OauthmodelTokenResponse{AccessToken: "at-v3", RefreshToken: &rt, ExpiresIn: 100, Namespace: "ns"}, nil, nil
}

func (f *fakeAPI) GenerateTokenForHeadlessAccount(_ context.Context, in *iamsvc.Oauth2GenerateTokenForHeadlessAccountRequest) (*iamsvc.Oauth2GenerateTokenForHeadlessAccountResult, error) {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	cp := *in
	f.calls = append(f.calls, "headless")
	f.headless = append(f.headless, &cp)
	f.mu.Unlock()
	ok, acc, err := f.v3Result()
	if err != nil {
		return nil, err
	}
	return &iamsvc.Oauth2GenerateTokenForHeadlessAccountResult{OK: ok, Accepted: acc}, nil
}

func (f *fakeAPI) VerifyMfaCode(_ context.Context, in *iamsvc.Oauth2VerifyMfaCodeRequest) (*iamsvc.Oauth2VerifyMfaCodeResult, error) {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	cp := *in
	f.calls = append(f.calls, "mfa")
	f.mfa = append(f.mfa, &cp)
	f.mu.Unlock()
	ok, acc, err := f.v3Result()
	if err != nil {
		return nil, err
	}
	return &iamsvc.Oauth2VerifyMfaCodeResult{OK: ok, Accepted: acc}, nil
}

func (f *fakeAPI) AuthenticateWithLink(_ context.Context, in *iamsvc.Oauth2AuthenticateWithLinkRequest) (*iamsvc.Oauth2AuthenticateWithLinkResult, error) {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	cp := *in
	f.calls = append(f.calls, "link")
	f.link = append(f.link, &cp)
	f.mu.Unlock()
	ok, acc, err := f.v3Result()
	if err != nil {
		return nil, err
	}
	return &iamsvc.Oauth2AuthenticateWithLinkResult{OK: ok, Accepted: acc}, nil
}

func (f *fakeAPI) LoginSimultaneous(_ context.Context, in *iamsvc.Oauth2LoginSimultaneousRequest) (*iamsvc.Oauth2LoginSimultaneousResult, error) {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	cp := *in
	f.calls = append(f.calls, "simultaneous")
	f.simul = append(f.simul, &cp)
	f.mu.Unlock()
	ok, acc, err := f.v3Result()
	if err != nil {
		return nil, err
	}
	return &iamsvc.Oauth2LoginSimultaneousResult{OK: ok, Accepted: acc}, nil
}

func (f *fakeAPI) ExchangeToken(_ context.Context, in *iamsvc.Oauth2ExchangeTokenRequest) (*iamsvc.Oauth2ExchangeTokenResult, error) {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	cp := *in
	f.calls = append(f.calls, "exchange")
	f.exchange = append(f.exchange, &cp)
	f.mu.Unlock()
	ok, acc, err := f.v3Result()
	if err != nil {
		return nil, err
	}
	return &iamsvc.Oauth2ExchangeTokenResult{OK: ok, Accepted: acc}, nil
}

func (f *fakeAPI) Logout(ctx context.Context, _ *iamsvc.Oauth2LogoutRequest) error {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordCtx(ctx)
	f.calls = append(f.calls, "logout")
	return f.logoutErr
}

func (f *fakeAPI) RevokeToken(ctx context.Context, in *iamsvc.Oauth2RevokeTokenRequest) error {
	f.enter()
	defer f.exit()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recordCtx(ctx)
	f.calls = append(f.calls, "revoke:"+in.Token)
	return f.revokeErr
}

// recordCtx notes the server-call context state; the caller holds f.mu.
func (f *fakeAPI) recordCtx(ctx context.Context) {
	f.serverCtxErrs = append(f.serverCtxErrs, ctx.Err())
	_, ok := ctx.Deadline()
	f.serverCtxDeadline = append(f.serverCtxDeadline, ok)
}

func (f *fakeAPI) callList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeAPI) grantList() []*iamsvc.Oauth2GrantTokenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*iamsvc.Oauth2GrantTokenRequest(nil), f.grants...)
}

func userTok(access, refresh string) *models.OauthmodelTokenWithDeviceCookieResponse {
	t := &models.OauthmodelTokenWithDeviceCookieResponse{AccessToken: access, ExpiresIn: 3600, Namespace: "ns", TokenType: "Bearer"}
	if refresh != "" {
		t.RefreshToken = &refresh
		uid := "user-1" // a user token; a client-credentials token (no refresh) has no user id
		t.UserId = &uid
	}
	return t
}
