// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

func TestNewClientDefaults(t *testing.T) {
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://demo.accelbyte.io"),
		accelbyte.WithClientID("cid"),
		accelbyte.WithClientSecret("csecret"),
		accelbyte.WithNamespace("mygame"),
	)

	if client.Config().BaseURL() != "https://demo.accelbyte.io" {
		t.Fatalf("unexpected base URL: %s", client.Config().BaseURL())
	}
	if client.Config().ClientID() != "cid" {
		t.Fatal("unexpected client ID")
	}
	if client.HTTP() == nil {
		t.Fatal("HTTP client must not be nil")
	}
	if client.Credentials() == nil {
		t.Fatal("CredentialManager must not be nil")
	}
	if client.Log() == nil {
		t.Fatal("Logger must not be nil")
	}
	if client.Cache() == nil {
		t.Fatal("Cache must not be nil")
	}
	if client.Schedule() == nil {
		t.Fatal("Scheduler must not be nil")
	}
	if client.Retry() == nil {
		t.Fatal("HttpRetry must not be nil")
	}
}

func TestNewClientCustomHttpClient(t *testing.T) {
	custom := sdkhttp.NewDefaultClient()
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://x.io"),
		accelbyte.WithHttpClient(custom),
	)
	if client.HTTP() != custom {
		t.Fatal("custom HttpClient not set")
	}
}

func TestClientSatisfiesClientAccessor(t *testing.T) {
	// If Client does not satisfy http.ClientAccessor, this won't compile.
	client := accelbyte.NewClient(accelbyte.WithBaseURL("https://x.io"))
	var _ interface {
		BaseURL() string
		ClientID() string
		ClientSecret() string
		HTTPClient() accelbyte.HttpClient
		Credentials() accelbyte.CredentialManager
		Retry() accelbyte.HttpRetry
	} = client
}
