// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
)

func TestNewClientDefaultCredentialManagerIsReal(t *testing.T) {
	c := accelbyte.NewClient()
	if _, ok := c.Credentials().(*accelbyte.DefaultCredentialManager); !ok {
		t.Fatalf("default CredentialManager = %T, want *DefaultCredentialManager", c.Credentials())
	}
	if _, err := c.Credentials().GetToken(context.Background()); err == nil {
		t.Fatal("GetToken before login should fail")
	}
	err := c.Credentials().StoreToken(&accelbyte.TokenData{AccessToken: "tok", ExpiresIn: 3600, IssuedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Credentials().GetToken(context.Background())
	if err != nil || got != "tok" {
		t.Fatalf("GetToken = %q, %v", got, err)
	}
}

func TestNewClientDefaultCredentialManagerUsesTokenStorage(t *testing.T) {
	st := auth.NewInMemoryTokenStorage()
	_ = st.Save("default", &accelbyte.TokenData{AccessToken: "persisted", ExpiresIn: 3600, IssuedAt: time.Now()})
	c := accelbyte.NewClient(accelbyte.WithTokenStorage(st))
	got, err := c.Credentials().GetToken(context.Background())
	if err != nil || got != "persisted" {
		t.Fatalf("GetToken = %q, %v; want restored token", got, err)
	}
}

func TestNewClientInjectedCredentialManagerWins(t *testing.T) {
	cm := auth.NewDefaultCredentialManager(nil, nil, nil)
	c := accelbyte.NewClient(accelbyte.WithCredentialManager(cm))
	if c.Credentials() != accelbyte.CredentialManager(cm) {
		t.Fatal("injected manager not used")
	}
}
