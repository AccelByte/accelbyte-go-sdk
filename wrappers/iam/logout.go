// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"errors"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	iamsvc "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2"
)

// errSessionEnded is returned by a refresh that was invalidated by Logout.
var errSessionEnded = errors.New("iam: session ended by logout")

// serverCallTimeout bounds the server-side logout and revoke calls.
const serverCallTimeout = 10 * time.Second

// Logout ends the session. It bumps the session epoch (under the same lock that guards
// the current token, so a concurrent refresh either is revoked by Logout or revokes its
// own token), detaches the refresh function, calls the server Logout (user tokens only), revokes the refresh and access tokens, and
// always clears the local token. Server errors are logged, never returned. The server
// calls run detached from ctx's cancellation (bounded by a 10s timeout) so a cancelled
// ctx still revokes the session. It returns nil always. Logout does not wait for a login's
// grant: a login in flight discards its result and returns errSessionEnded (it may wait for
// a login's store phase, which does not observe ctx).
//
// Do not call Logout from a token listener: the listener runs inside Logout's own
// ClearToken and the call would deadlock.
func (o *OAuth2Wrapper) Logout(ctx context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.curMu.Lock()
	o.epoch.Add(1)
	tok := o.current
	o.current = nil
	o.identity = ""
	o.curMu.Unlock()

	o.creds.SetRefreshFunc(nil)

	if tok != nil {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serverCallTimeout)
		defer cancel()
		// The server logout needs a user token; a client-credentials token has no user id.
		if tok.AccessToken != "" && tok.UserID != "" {
			if err := o.api.Logout(sctx, &iamsvc.Oauth2LogoutRequest{}); err != nil {
				o.warn("iam: server logout failed", err)
			}
		}
		if tok.RefreshToken != "" {
			if err := o.api.RevokeToken(sctx, &iamsvc.Oauth2RevokeTokenRequest{Token: tok.RefreshToken}); err != nil {
				o.warn("iam: refresh token revoke failed", err)
			}
		}
		// A client-credentials access token is only dead once revoked; for user sessions it is
		// defensive, since the server logout revokes it only when REVOKE_TOKEN_ON_LOGOUT_ENABLED.
		if tok.AccessToken != "" {
			if err := o.api.RevokeToken(sctx, &iamsvc.Oauth2RevokeTokenRequest{Token: tok.AccessToken}); err != nil {
				o.warn("iam: access token revoke failed", err)
			}
		}
	}

	if err := o.creds.ClearToken(); err != nil {
		o.warn("iam: clearing local token failed", err)
	}
	return nil
}

// guard wraps a refresh function with the session epoch check. A refresh that starts
// after Logout fails without calling the grant. A refresh that completes records its new
// token as current only while the epoch is unchanged (checked and set under curMu, so
// Logout either sees the token and revokes it, or the guard sees the new epoch and revokes
// it here); a result that completes after Logout is discarded and its new refresh token
// revoked, so a logged-out session cannot come back. A rejected refresh (the manager drops
// the session) clears the current token. The caller holds o.mu, so the epoch captured
// here is the login's.
func (o *OAuth2Wrapper) guard(fn accelbyte.RefreshFunc) accelbyte.RefreshFunc {
	epoch := o.epoch.Load()
	return func(ctx context.Context, refreshToken string) (*accelbyte.TokenData, error) {
		if o.epoch.Load() != epoch {
			return nil, errSessionEnded
		}
		t, err := fn(ctx, refreshToken)
		if err != nil {
			if errors.Is(err, accelbyte.ErrRefreshTokenRejected) {
				o.curMu.Lock()
				if o.epoch.Load() == epoch {
					o.current = nil
				}
				o.curMu.Unlock()
			}
			return nil, err
		}
		o.curMu.Lock()
		if o.epoch.Load() == epoch {
			o.current = t
			o.curMu.Unlock()
			return t, nil
		}
		o.curMu.Unlock()
		if t != nil && t.RefreshToken != "" {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serverCallTimeout)
			defer cancel()
			if rerr := o.api.RevokeToken(rctx, &iamsvc.Oauth2RevokeTokenRequest{Token: t.RefreshToken}); rerr != nil {
				o.warn("iam: revoking late refresh token failed", rerr)
			}
		}
		return nil, errSessionEnded
	}
}

func (o *OAuth2Wrapper) warn(msg string, err error) {
	if o.log != nil {
		o.log.Warn(msg, accelbyte.LogField{Key: "error", Value: err.Error()})
	}
}
