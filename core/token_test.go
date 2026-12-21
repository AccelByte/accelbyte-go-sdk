// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestErrRefreshTokenRejectedIs(t *testing.T) {
	wrapped := fmt.Errorf("x: %w", ErrRefreshTokenRejected)
	if !errors.Is(wrapped, ErrRefreshTokenRejected) {
		t.Fatal("errors.Is should match")
	}
}

func TestErrRefreshTokenRejectedAs(t *testing.T) {
	var e *Error
	if !errors.As(fmt.Errorf("x: %w", ErrRefreshTokenRejected), &e) {
		t.Fatal("errors.As should extract *Error")
	}
	if e.Kind != ErrorKindAuthError || e.Source != ErrorSourceAuth {
		t.Fatalf("unexpected kind/source: %v %v", e.Kind, e.Source)
	}
}

func TestTokenDataBansCopy(t *testing.T) {
	a := TokenData{Bans: []TokenBan{{Ban: "LOGIN", Enabled: true}}}
	b := a
	if len(b.Bans) != 1 || b.Bans[0].Ban != "LOGIN" {
		t.Fatalf("bans lost: %v", b.Bans)
	}
}

func TestNoOpCredentialManagerListeners(t *testing.T) {
	var cm CredentialManager = &noOpCredentialManager{}
	called := false
	cm.AddTokenListener("a", func(*TokenData) { called = true })
	cm.SetRefreshFunc(func(context.Context, string) (*TokenData, error) { return nil, nil })
	_ = cm.StoreToken(&TokenData{AccessToken: "t"})
	_ = cm.ClearToken()
	cm.RemoveTokenListener("a")
	if called {
		t.Fatal("no-op manager must never call listeners")
	}
}
