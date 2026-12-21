// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package iam is the handwritten IAM wrapper: it owns login, token refresh and logout
// on top of the canonical generated Oauth2Resource operations and the core
// CredentialManager.
package iam

import (
	"context"
	"strings"
	"sync"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	iamsvc "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
	lqsvc "github.com/AccelByte/accelbyte-go-sdk/services/loginqueue/v2"
)

// IamWrapper groups the IAM wrapper areas. Create it once per client and reuse it.
type IamWrapper struct {
	oauth2 *OAuth2Wrapper
}

// Option customises the wrapper created by New.
type Option func(*OAuth2Wrapper)

// WithQueueUpdate sets the OnQueueUpdate callback: it is called when a login is queued and
// after every poll with the position and estimated wait. Without it the wrapper polls silently.
// The callback runs on the login goroutine and must not call Login* or Logout.
func WithQueueUpdate(fn func(QueueUpdate)) Option {
	return func(o *OAuth2Wrapper) { o.onQueue = fn }
}

// WithJWTValidation turns client-side RS256 validation of login tokens on or off. It is on by
// default (Porting §19): every login fetches the IAM JWKS once and verifies the access token
// before it is stored. Token refresh never validates.
func WithJWTValidation(enabled bool) Option {
	return func(o *OAuth2Wrapper) {
		if !enabled {
			o.validate = nil
		}
	}
}

// New creates the IAM wrapper for sdk. Create it once per client: two wrappers on one
// client each keep their own session epoch.
func New(sdk *accelbyte.Client, opts ...Option) *IamWrapper {
	api := &sdkAPI{svc: iamsvc.New(sdk).Oauth2(), queue: lqsvc.New(sdk).Queue()}
	o := newOAuth2Wrapper(sdk.Credentials(), api)
	o.log = sdk.Log()
	o.queue = api
	o.nsFn = func() string { return sdk.Config().Namespace() }
	o.clientCreds = func() (string, string) { return sdk.ClientID(), sdk.ClientSecret() }
	o.validate = newJWTValidate(sdk)
	if provider := sdk.DeviceID(); provider != nil {
		o.deviceID = provider.GetDeviceId
	}
	// Every stored token (login of any grant, background refresh) carries its namespace into the
	// Namespace header; a dropped session (Logout, rejected refresh) reverts to the configured one.
	sdk.Credentials().AddTokenListener("iam-namespace-header", func(tok *accelbyte.TokenData) {
		if tok == nil {
			sdk.SetNamespaceHeader("")
			return
		}
		if tok.Namespace != "" {
			sdk.SetNamespaceHeader(tok.Namespace)
		}
	})
	for _, opt := range opts {
		opt(o)
	}
	return &IamWrapper{oauth2: o}
}

// OAuth2 returns the OAuth2 login wrapper.
func (w *IamWrapper) OAuth2() *OAuth2Wrapper { return w.oauth2 }

// jwksFetcher retrieves GET /iam/v3/oauth/jwks through Client.Dispatch, so the SDK headers
// (User-Agent), retry policy, hooks and logging apply. The call is unauthenticated on purpose: the
// keys validate the very token a login just obtained, before any token exists to authorise it, so
// the bearer-secured generated Oauth2Resource.GetJwks cannot be used here.
func jwksFetcher(sdk *accelbyte.Client) auth.JwksFetchFunc {
	return func(ctx context.Context) (int, []byte, error) {
		resp, err := sdk.Dispatch(ctx, &accelbyte.Request{
			Method:  "GET",
			Path:    "/iam/v3/oauth/jwks",
			Headers: map[string]string{"Accept": "application/json"},
			Auth:    accelbyte.AuthNone,
		})
		if err != nil {
			return 0, nil, err
		}
		return resp.StatusCode, resp.Body, nil
	}
}

// newJWTValidate builds the login-time validator. The JWKS endpoint is hardcoded to
// GET <BaseURL>/iam/v3/oauth/jwks (stable for every IAM token version). The key cache never
// expires (process lifetime) and refetches once on an unknown kid. A cache is kept per base
// URL so switching environments never mixes keys.
func newJWTValidate(sdk *accelbyte.Client) func(context.Context, string) error {
	var (
		mu    sync.Mutex
		byURL = map[string]*auth.JwtValidator{}
	)
	return func(ctx context.Context, accessToken string) error {
		base := strings.TrimRight(sdk.Config().BaseURL(), "/")
		mu.Lock()
		v := byURL[base]
		if v == nil {
			cache := auth.NewJwksCacheFunc(jwksFetcher(sdk), -1, sdk.Log())
			v = auth.NewJwtValidator(cache)
			byURL[base] = v
		}
		mu.Unlock()
		_, err := v.Validate(ctx, accessToken)
		return err
	}
}
