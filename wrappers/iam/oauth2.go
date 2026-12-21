// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	iamsvc "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
	models "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2/models"
)

// oauth2API is the slice of *iamsvc.Oauth2Resource the wrapper uses: canonical operations only.
type oauth2API interface {
	GrantToken(ctx context.Context, in *iamsvc.Oauth2GrantTokenRequest) (*iamsvc.Oauth2GrantTokenResult, error)
	GrantByPlatform(ctx context.Context, in *iamsvc.Oauth2GrantByPlatformRequest) (*iamsvc.Oauth2GrantByPlatformResult, error)
	Logout(ctx context.Context, in *iamsvc.Oauth2LogoutRequest) error
	RevokeToken(ctx context.Context, in *iamsvc.Oauth2RevokeTokenRequest) error
	GenerateTokenForHeadlessAccount(ctx context.Context, in *iamsvc.Oauth2GenerateTokenForHeadlessAccountRequest) (*iamsvc.Oauth2GenerateTokenForHeadlessAccountResult, error)
	VerifyMfaCode(ctx context.Context, in *iamsvc.Oauth2VerifyMfaCodeRequest) (*iamsvc.Oauth2VerifyMfaCodeResult, error)
	AuthenticateWithLink(ctx context.Context, in *iamsvc.Oauth2AuthenticateWithLinkRequest) (*iamsvc.Oauth2AuthenticateWithLinkResult, error)
	LoginSimultaneous(ctx context.Context, in *iamsvc.Oauth2LoginSimultaneousRequest) (*iamsvc.Oauth2LoginSimultaneousResult, error)
	ExchangeToken(ctx context.Context, in *iamsvc.Oauth2ExchangeTokenRequest) (*iamsvc.Oauth2ExchangeTokenResult, error)
}

// OAuth2Wrapper performs logins and keeps the session refreshed. Methods are safe for
// concurrent use; logins are serialised and idempotent per identity (see login).
//
// The store phase of Login and Logout run while holding the wrapper's mutex and the
// credential manager delivers token events to listeners synchronously in the calling
// goroutine, so a token listener registered by a caller must not call Login* or Logout
// (it would deadlock).
type OAuth2Wrapper struct {
	creds accelbyte.CredentialManager
	api   oauth2API

	log accelbyte.Logger // optional; set by New

	queue    queueAPI                                            // login-queue ticket calls; nil = queue unsupported (ErrLoginQueue)
	onQueue  func(QueueUpdate)                                   // optional progress callback
	nsFn     func() string                                       // namespace of queue tickets
	sleep    func(context.Context, time.Duration) error          // poll wait; replaced in tests
	validate func(ctx context.Context, accessToken string) error // JWT RS256 check before StoreToken; nil = off
	epoch    atomic.Int64                                        // session epoch, bumped by Logout

	clientCreds func() (id, secret string) // client id/secret of the SDK config, part of every identity key; nil = none

	mu sync.Mutex // serialises the store phase of a login and logout

	curMu    sync.Mutex
	current  *accelbyte.TokenData // the session's latest token; nil without a session. Guarded by curMu.
	identity string               // identity key of the login that produced the session; "" = none. Guarded by curMu.

	flightMu sync.Mutex
	flight   *loginFlight // login in flight, nil when idle. Guarded by flightMu.

	deviceID func() string // device id for LoginWithDeviceID: the client's DeviceIdProvider
}

func newOAuth2Wrapper(creds accelbyte.CredentialManager, api oauth2API) *OAuth2Wrapper {
	return &OAuth2Wrapper{creds: creds, api: api}
}

// setCurrent records tok (nil clears) unconditionally. The wrapper's own state is the
// source of truth for what Logout revokes: it is written synchronously by login, by the
// refresh guard and by Logout, never by a token listener.
func (o *OAuth2Wrapper) setCurrent(tok *accelbyte.TokenData) {
	o.curMu.Lock()
	defer o.curMu.Unlock()
	o.current = tok
}

// setSession records tok as current together with the identity key of the login that
// produced it.
func (o *OAuth2Wrapper) setSession(tok *accelbyte.TokenData, key string) {
	o.curMu.Lock()
	defer o.curMu.Unlock()
	o.current = tok
	o.identity = key
}

func (o *OAuth2Wrapper) currentToken() *accelbyte.TokenData {
	o.curMu.Lock()
	defer o.curMu.Unlock()
	return o.current
}

// LoginOption customises one login call. Every Login* method takes them as a trailing
// variadic parameter, so existing call sites compile unchanged.
type LoginOption func(*loginOpts)

type loginOpts struct{ force bool }

// WithForce skips the held-token shortcut: the login always runs a grant. It still waits
// for a login already in flight (it never joins one) and replaces the session.
func WithForce() LoginOption { return func(l *loginOpts) { l.force = true } }

// loginSpec describes one login for the shared entry (login).
type loginSpec struct {
	key     string                                                  // identity key
	grant   func(ctx context.Context) (*accelbyte.TokenData, error) // runs the grant; no locks held
	refresh func(tok *accelbyte.TokenData) accelbyte.RefreshFunc    // refresh function for the session, nil = none
}

// LoginWithPassword logs a user in with username and password.
func (o *OAuth2Wrapper) LoginWithPassword(ctx context.Context, username, password string, opts ...LoginOption) (*accelbyte.TokenData, error) {
	return o.userLogin(ctx, &iamsvc.Oauth2GrantTokenRequest{
		GrantType: "password", Username: &username, Password: &password,
	}, o.identityKey("password", username, password), opts)
}

// LoginClient logs in with the client credentials from the SDK config.
func (o *OAuth2Wrapper) LoginClient(ctx context.Context, opts ...LoginOption) (*accelbyte.TokenData, error) {
	grant := func(ctx context.Context) (*accelbyte.TokenData, error) {
		return o.grantToken(ctx, &iamsvc.Oauth2GrantTokenRequest{GrantType: "client_credentials"})
	}
	return o.login(ctx, loginSpec{
		key:   o.identityKey("client_credentials"),
		grant: grant,
		// No refresh token exists for client credentials: refresh by repeating the grant.
		// Its errors stay unmapped (transient): there is no refresh token to be rejected.
		refresh: func(*accelbyte.TokenData) accelbyte.RefreshFunc {
			return func(ctx context.Context, _ string) (*accelbyte.TokenData, error) {
				return grant(ctx)
			}
		},
	}, opts)
}

// LoginWithRefreshToken logs in with an existing refresh token.
func (o *OAuth2Wrapper) LoginWithRefreshToken(ctx context.Context, refreshToken string, opts ...LoginOption) (*accelbyte.TokenData, error) {
	return o.userLogin(ctx, &iamsvc.Oauth2GrantTokenRequest{
		GrantType: "refresh_token", RefreshToken: &refreshToken,
	}, o.identityKey("refresh_token", refreshToken), opts)
}

// LoginWithStoredRefreshToken logs in with the refresh token the credential manager's TokenStorage
// holds (persisted by an earlier login). It fails with an auth error when nothing is stored or the
// credential manager keeps no storage. Same identity as LoginWithRefreshToken with that token.
func (o *OAuth2Wrapper) LoginWithStoredRefreshToken(ctx context.Context, opts ...LoginOption) (*accelbyte.TokenData, error) {
	loader, ok := o.creds.(accelbyte.StoredRefreshTokenLoader)
	if ok {
		if refreshToken, found := loader.LoadStoredRefreshToken(); found {
			return o.LoginWithRefreshToken(ctx, refreshToken, opts...)
		}
	}
	return nil, errNoStoredRefreshToken
}

// LoginWithAuthorizationCode logs in with an OAuth2 authorization code. An empty
// codeVerifier or redirectURI is omitted from the request.
func (o *OAuth2Wrapper) LoginWithAuthorizationCode(ctx context.Context, code, codeVerifier, redirectURI string, opts ...LoginOption) (*accelbyte.TokenData, error) {
	in := &iamsvc.Oauth2GrantTokenRequest{GrantType: "authorization_code", Code: &code}
	if codeVerifier != "" {
		in.CodeVerifier = &codeVerifier
	}
	if redirectURI != "" {
		in.RedirectUri = &redirectURI
	}
	return o.userLogin(ctx, in, o.identityKey("authorization_code", code, codeVerifier, redirectURI), opts)
}

// LoginWithPlatform logs in with a platform token (steam, psn, ...).
func (o *OAuth2Wrapper) LoginWithPlatform(ctx context.Context, platformID, platformToken string, opts ...LoginOption) (*accelbyte.TokenData, error) {
	return o.platformLogin(ctx, platformID, &platformToken, nil,
		o.identityKey("platform", platformID, platformToken, ""), opts)
}

// LoginWithDeviceID logs in through the "device" platform. The device id comes from the client's
// DeviceIdProvider, like in the other SDKs; no id is a config error (a made-up id would create a new
// anonymous account on every login).
func (o *OAuth2Wrapper) LoginWithDeviceID(ctx context.Context, opts ...LoginOption) (*accelbyte.TokenData, error) {
	deviceID := ""
	if o.deviceID != nil {
		deviceID = o.deviceID()
	}
	if deviceID == "" {
		return nil, errNoDeviceID
	}
	// server accepts exactly one of device_id and platform_token for the device platform
	return o.platformLogin(ctx, "device", nil, &deviceID,
		o.identityKey("platform", "device", deviceID, deviceID), opts)
}

// GenerateTokenForHeadlessAccount logs in with the linking token of a headless account.
func (o *OAuth2Wrapper) GenerateTokenForHeadlessAccount(ctx context.Context, linkingToken string, opts ...LoginOption) (*accelbyte.TokenData, error) {
	in := &iamsvc.Oauth2GenerateTokenForHeadlessAccountRequest{LinkingToken: linkingToken}
	return o.tokenV3Login(ctx, o.identityKey("headless", linkingToken), func(ctx context.Context) (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error) {
		res, err := o.api.GenerateTokenForHeadlessAccount(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		return res.OK, res.Accepted, nil
	}, opts)
}

// VerifyMfaCode completes a login that asked for a second factor: code and factor from the user,
// mfaToken from the login that asked for it.
func (o *OAuth2Wrapper) VerifyMfaCode(ctx context.Context, code, factor, mfaToken string, rememberDevice bool, opts ...LoginOption) (*accelbyte.TokenData, error) {
	in := &iamsvc.Oauth2VerifyMfaCodeRequest{Code: code, Factor: factor, MfaToken: mfaToken, RememberDevice: rememberDevice}
	remember := "0"
	if rememberDevice {
		remember = "1"
	}
	return o.tokenV3Login(ctx, o.identityKey("mfa", code, factor, mfaToken, remember), func(ctx context.Context) (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error) {
		res, err := o.api.VerifyMfaCode(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		return res.OK, res.Accepted, nil
	}, opts)
}

// AuthenticateWithLink logs in with a linking token and the credentials of the account to link
// to. The client id of the SDK config is sent with the request.
func (o *OAuth2Wrapper) AuthenticateWithLink(ctx context.Context, linkingToken, username, password string, opts ...LoginOption) (*accelbyte.TokenData, error) {
	clientID := ""
	if o.clientCreds != nil {
		clientID, _ = o.clientCreds()
	}
	in := &iamsvc.Oauth2AuthenticateWithLinkRequest{ClientId: clientID, LinkingToken: linkingToken, Username: username, Password: password}
	return o.tokenV3Login(ctx, o.identityKey("authenticate_with_link", linkingToken, username, password), func(ctx context.Context) (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error) {
		res, err := o.api.AuthenticateWithLink(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		return res.OK, res.Accepted, nil
	}, opts)
}

// LoginSimultaneous logs in on a native platform and a second platform at once. An empty
// simultaneousPlatform or simultaneousTicket is omitted from the request.
func (o *OAuth2Wrapper) LoginSimultaneous(ctx context.Context, nativePlatform, nativePlatformTicket, simultaneousPlatform, simultaneousTicket string, opts ...LoginOption) (*accelbyte.TokenData, error) {
	in := &iamsvc.Oauth2LoginSimultaneousRequest{NativePlatform: nativePlatform, NativePlatformTicket: nativePlatformTicket}
	if simultaneousPlatform != "" {
		in.SimultaneousPlatform = &simultaneousPlatform
	}
	if simultaneousTicket != "" {
		in.SimultaneousTicket = &simultaneousTicket
	}
	return o.tokenV3Login(ctx, o.identityKey("simultaneous", nativePlatform, nativePlatformTicket, simultaneousPlatform, simultaneousTicket), func(ctx context.Context) (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error) {
		res, err := o.api.LoginSimultaneous(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		return res.OK, res.Accepted, nil
	}, opts)
}

// ExchangeToken logs in by exchanging a one-time code for a token.
func (o *OAuth2Wrapper) ExchangeToken(ctx context.Context, code string, opts ...LoginOption) (*accelbyte.TokenData, error) {
	in := &iamsvc.Oauth2ExchangeTokenRequest{Code: code}
	return o.tokenV3Login(ctx, o.identityKey("token_exchange", code), func(ctx context.Context) (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error) {
		res, err := o.api.ExchangeToken(ctx, in)
		if err != nil {
			return nil, nil, err
		}
		return res.OK, res.Accepted, nil
	}, opts)
}

func (o *OAuth2Wrapper) userLogin(ctx context.Context, in *iamsvc.Oauth2GrantTokenRequest, key string, opts []LoginOption) (*accelbyte.TokenData, error) {
	return o.login(ctx, loginSpec{
		key:     key,
		grant:   func(ctx context.Context) (*accelbyte.TokenData, error) { return o.grantToken(ctx, in) },
		refresh: o.userRefreshIfAny,
	}, opts)
}

func (o *OAuth2Wrapper) platformLogin(ctx context.Context, platformID string, platformToken, deviceID *string, key string, opts []LoginOption) (*accelbyte.TokenData, error) {
	in := &iamsvc.Oauth2GrantByPlatformRequest{
		PlatformId: platformID, PlatformToken: platformToken, DeviceId: deviceID,
	}
	return o.login(ctx, loginSpec{
		key: key,
		grant: func(ctx context.Context) (*accelbyte.TokenData, error) {
			res, err := o.api.GrantByPlatform(ctx, in)
			if err != nil {
				return nil, err
			}
			return o.tokenV3Result(ctx, res.OK, res.Accepted)
		},
		refresh: o.userRefreshIfAny,
	}, opts)
}

// tokenV3Login runs a user login whose operation answers a 200 token or a 202 queue ticket
// (call returns whichever was set).
func (o *OAuth2Wrapper) tokenV3Login(ctx context.Context, key string,
	call func(ctx context.Context) (*models.OauthmodelTokenResponse, *models.OauthmodelLoginQueueTicketResponse, error),
	opts []LoginOption,
) (*accelbyte.TokenData, error) {
	return o.login(ctx, loginSpec{
		key: key,
		grant: func(ctx context.Context) (*accelbyte.TokenData, error) {
			ok, accepted, err := call(ctx)
			if err != nil {
				return nil, err
			}
			return o.tokenV3Result(ctx, ok, accepted)
		},
		refresh: o.userRefreshIfAny,
	}, opts)
}

// tokenV3Result maps a 200 token, or waits out a 202 login-queue ticket; neither is ErrLoginQueue.
func (o *OAuth2Wrapper) tokenV3Result(ctx context.Context, ok *models.OauthmodelTokenResponse, accepted *models.OauthmodelLoginQueueTicketResponse) (*accelbyte.TokenData, error) {
	switch {
	case ok != nil && !blankToken(ok.AccessToken):
		return mapTokenResponse(ok), nil
	case accepted != nil && o.queue != nil:
		return o.waitInQueue(ctx, accepted)
	}
	return nil, ErrLoginQueue
}

// loginFlight is the login currently running. Joiners wait on done and then read tok/err.
type loginFlight struct {
	key  string
	done chan struct{}
	tok  *accelbyte.TokenData
	err  error
}

// login is the one shared entry of every login method (idempotency contract).
//
//   - Held-token shortcut: unless forced, a held token produced by a login with the same
//     identity key that is still valid with loginSkew to spare is returned without a grant.
//   - Same-key logins arriving while a flight runs join it and share its result.
//   - A different-key (or forced) login waits for the flight to finish, then re-evaluates.
//   - The first caller of a flight (the leader) runs the grant on its own goroutine with its
//     own ctx, so the grant is cancelled by the leader's ctx; joiners get that error unchanged.
//     A joiner's or waiter's ctx cancellation abandons only its own wait.
//   - The grant runs without holding o.mu; only the store phase takes it. Logout therefore
//     does not wait for a login: the epoch captured on entry is compared in the store phase,
//     and a login overtaken by Logout discards its token (its refresh token is revoked) and
//     returns errSessionEnded.
func (o *OAuth2Wrapper) login(ctx context.Context, spec loginSpec, opts []LoginOption) (*accelbyte.TokenData, error) {
	var lo loginOpts
	for _, opt := range opts {
		opt(&lo)
	}
	epoch := o.epoch.Load()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if o.epoch.Load() != epoch {
			return nil, errSessionEnded
		}
		o.flightMu.Lock()
		if f := o.flight; f != nil {
			o.flightMu.Unlock()
			select {
			case <-f.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if f.key == spec.key && !lo.force {
				return f.tok, f.err
			}
			continue
		}
		if !lo.force {
			if tok := o.heldFor(spec.key); tok != nil {
				o.flightMu.Unlock()
				return tok, nil
			}
		}
		f := &loginFlight{key: spec.key, done: make(chan struct{})}
		o.flight = f
		o.flightMu.Unlock()
		return o.lead(ctx, f, epoch, spec)
	}
}

// lead runs flight f to completion and releases the slot, also on failure or panic.
func (o *OAuth2Wrapper) lead(ctx context.Context, f *loginFlight, epoch int64, spec loginSpec) (tok *accelbyte.TokenData, err error) {
	finished := false
	defer func() {
		if !finished {
			err = fmt.Errorf("iam: login aborted: %v", recover())
		}
		f.tok, f.err = tok, err
		o.flightMu.Lock()
		o.flight = nil
		o.flightMu.Unlock()
		close(f.done)
		if !finished {
			panic(err)
		}
	}()
	tok, err = o.runLogin(ctx, epoch, spec)
	finished = true
	return tok, err
}

// runLogin grants, validates and stores. Only the store phase holds o.mu.
func (o *OAuth2Wrapper) runLogin(ctx context.Context, epoch int64, spec loginSpec) (*accelbyte.TokenData, error) {
	tok, err := spec.grant(ctx)
	if err != nil {
		return nil, err
	}
	// Spec section 19: every login validates the access token before it is stored. Refresh
	// results go straight to the credential manager and bypass this.
	if o.validate != nil {
		if err := o.validate(ctx, tok.AccessToken); err != nil {
			return nil, err
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.epoch.Load() != epoch {
		o.revokeLate(ctx, tok)
		return nil, errSessionEnded
	}
	return o.store(tok, spec.refresh(tok), spec.key)
}

// revokeLate best-effort revokes the refresh token of a login result that Logout overtook.
func (o *OAuth2Wrapper) revokeLate(ctx context.Context, tok *accelbyte.TokenData) {
	if tok == nil || tok.RefreshToken == "" {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serverCallTimeout)
	defer cancel()
	if err := o.api.RevokeToken(rctx, &iamsvc.Oauth2RevokeTokenRequest{Token: tok.RefreshToken}); err != nil {
		o.warn("iam: revoking discarded login token failed", err)
	}
}

// loginSkew is the safety margin of the held-token shortcut.
const loginSkew = 30 * time.Second

// heldFor returns the held token when it was produced by the login with identity key and is
// valid with loginSkew to spare; nil otherwise.
func (o *OAuth2Wrapper) heldFor(key string) *accelbyte.TokenData {
	o.curMu.Lock()
	defer o.curMu.Unlock()
	t := o.current
	if t == nil || o.identity != key || t.ExpiresIn <= 0 {
		return nil
	}
	if !time.Now().Add(loginSkew).Before(t.IssuedAt.Add(time.Duration(t.ExpiresIn) * time.Second)) {
		return nil
	}
	return t
}

// identityKey is the SHA-256 hex of the grant method and every credential-bearing parameter
// plus the client id/secret of the SDK config. Fields are length-prefixed so that no two
// different parameter lists share an input. Only the key is kept, never the secrets.
func (o *OAuth2Wrapper) identityKey(method string, params ...string) string {
	h := sha256.New()
	put := func(s string) {
		fmt.Fprintf(h, "%d:%s;", len(s), s)
	}
	put(method)
	var id, secret string
	if o.clientCreds != nil {
		id, secret = o.clientCreds()
	}
	put(id)
	put(secret)
	for _, p := range params {
		put(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// grantToken runs one GrantToken call and maps it. A 202 login-queue ticket is waited out
// (see waitInQueue); a missing access token without a ticket is ErrLoginQueue.
func (o *OAuth2Wrapper) grantToken(ctx context.Context, in *iamsvc.Oauth2GrantTokenRequest) (*accelbyte.TokenData, error) {
	res, err := o.api.GrantToken(ctx, in)
	if err != nil {
		return nil, err
	}
	switch {
	case res.OK != nil && !blankToken(res.OK.AccessToken):
		return mapTokenWithCookie(res.OK), nil
	case res.Accepted != nil && o.queue != nil:
		return o.waitInQueue(ctx, res.Accepted)
	}
	return nil, ErrLoginQueue
}

// userRefreshIfAny returns the user-session refresh function (a refresh_token grant),
// or nil when the token carries no refresh token.
func (o *OAuth2Wrapper) userRefreshIfAny(tok *accelbyte.TokenData) accelbyte.RefreshFunc {
	if tok.RefreshToken == "" {
		return nil
	}
	return func(ctx context.Context, refreshToken string) (*accelbyte.TokenData, error) {
		t, err := o.grantToken(ctx, &iamsvc.Oauth2GrantTokenRequest{
			GrantType: "refresh_token", RefreshToken: &refreshToken,
		})
		return t, mapRefreshError(err)
	}
}

// store installs the refresh function BEFORE storing the token (StoreToken schedules
// the proactive refresh). A nil refresh detaches any previous function. The caller
// holds o.mu.
func (o *OAuth2Wrapper) store(tok *accelbyte.TokenData, refresh accelbyte.RefreshFunc, key string) (*accelbyte.TokenData, error) {
	if refresh != nil {
		o.creds.SetRefreshFunc(o.guard(refresh))
	} else {
		o.creds.SetRefreshFunc(nil)
	}
	if err := o.creds.StoreToken(tok); err != nil {
		return nil, err
	}
	o.setSession(tok, key)
	return tok, nil
}

// mapRefreshError turns an HTTP 400 or 401 from a refresh grant into
// ErrRefreshTokenRejected. Every other error is transient and returned unchanged.
func mapRefreshError(err error) error {
	if err == nil {
		return nil
	}
	var e *accelbyte.Error
	if errors.As(err, &e) && e.Response != nil &&
		(e.Response.StatusCode == 400 || e.Response.StatusCode == 401) {
		return fmt.Errorf("iam: refresh grant rejected (HTTP %d): %w", e.Response.StatusCode, accelbyte.ErrRefreshTokenRejected)
	}
	return err
}
