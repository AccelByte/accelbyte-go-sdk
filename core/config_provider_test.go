// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

type fakeConfigProvider struct{ accelbyte.ConfigProvider }

func (fakeConfigProvider) BaseURL() string      { return "https://fake.example" }
func (fakeConfigProvider) ClientID() string     { return "fake-cid" }
func (fakeConfigProvider) ClientSecret() string { return "fake-secret" }
func (fakeConfigProvider) Namespace() string    { return "fake-ns" }
func (fakeConfigProvider) PublisherNamespace() string { return "fake-pub" }

func TestClientConfigReturnsInjectedProvider(t *testing.T) {
	custom := fakeConfigProvider{}
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://real.example"),
		accelbyte.WithConfigProvider(custom),
	)

	got := client.Config()
	if got != accelbyte.ConfigProvider(custom) {
		t.Fatalf("Config() did not return injected provider: %#v", got)
	}
	if got.BaseURL() != "https://fake.example" || got.Namespace() != "fake-ns" {
		t.Fatalf("unexpected values from injected provider: %s / %s", got.BaseURL(), got.Namespace())
	}
}

func TestClientConfigDefaultsToConfigView(t *testing.T) {
	client := accelbyte.NewClient(accelbyte.WithBaseURL("https://real.example"))
	if got := client.Config().BaseURL(); got != "https://real.example" {
		t.Fatalf("default Config() BaseURL = %q, want https://real.example", got)
	}
}

func TestDispatchReadsThroughInjectedProvider(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	p := providerStub{base: srv.URL, id: "pid", secret: "psecret"}
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL("http://unused.invalid"),
		accelbyte.WithClientID("ignored"),
		accelbyte.WithConfigProvider(p),
	)
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET", Path: "/x", Auth: accelbyte.AuthBasic, ExpectedCodes: []int{200},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("pid:psecret"))
	if gotPath != "/x" || gotAuth != want {
		t.Fatalf("path=%q auth=%q, want /x and %q", gotPath, gotAuth, want)
	}
	if client.BaseURL() != srv.URL || client.ClientID() != "pid" {
		t.Fatalf("Client accessors ignore provider: %q %q", client.BaseURL(), client.ClientID())
	}
}

type providerStub struct {
	accelbyte.ConfigProvider
	base, id, secret string
}

func (p providerStub) BaseURL() string      { return p.base }
func (p providerStub) ClientID() string     { return p.id }
func (p providerStub) ClientSecret() string { return p.secret }
func (p providerStub) Namespace() string    { return "" }
func (p providerStub) PublisherNamespace() string { return "" }

func TestConfigViewEnvironmentSlots(t *testing.T) {
	c := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://default.example"),
		accelbyte.WithClientID("cid"),
		accelbyte.WithNamespace("game"),
		accelbyte.WithEnvironments(map[accelbyte.Environment]accelbyte.EnvironmentSettings{
			accelbyte.EnvironmentProduction: {BaseURL: "https://prod.example", PublisherNamespace: "pub"},
		}),
	)
	cfg := c.Config()
	if cfg.GetEnvironment() != accelbyte.EnvironmentDefault {
		t.Fatalf("env = %q", cfg.GetEnvironment())
	}
	if cfg.PublisherNamespace() != "game" {
		t.Fatalf("publisher_namespace must fall back to namespace, got %q", cfg.PublisherNamespace())
	}
	var heard accelbyte.Environment
	cfg.AddConfigListener("l", func(p accelbyte.ConfigProvider) { heard = p.GetEnvironment() })
	cfg.SetEnvironment(accelbyte.EnvironmentProduction)
	if heard != accelbyte.EnvironmentProduction {
		t.Fatalf("listener heard %q", heard)
	}
	if c.BaseURL() != "https://prod.example" || cfg.ClientID() != "cid" || cfg.Namespace() != "game" ||
		cfg.PublisherNamespace() != "pub" {
		t.Fatalf("slot merge wrong: %s %s %s %s", c.BaseURL(), cfg.ClientID(), cfg.Namespace(), cfg.PublisherNamespace())
	}
	cfg.RemoveConfigListener("l")
	heard = ""
	cfg.SetEnvironment(accelbyte.EnvironmentDefault)
	if heard != "" || c.BaseURL() != "https://default.example" {
		t.Fatalf("after remove/switch back: heard=%q base=%q", heard, c.BaseURL())
	}
}

func TestConfigViewSDKVersionAndOptions(t *testing.T) {
	cfg := accelbyte.NewClient(
		accelbyte.WithRedirectURI("https://r"), accelbyte.WithGameClientVersion("1.2.3"),
		accelbyte.WithEnvironment(accelbyte.EnvironmentQA),
	).Config()
	if cfg.SDKVersion() != accelbyte.Version || cfg.RedirectURI() != "https://r" ||
		cfg.GameClientVersion() != "1.2.3" || cfg.GetEnvironment() != accelbyte.EnvironmentQA {
		t.Fatalf("unexpected view: %s %s %s %s", cfg.SDKVersion(), cfg.RedirectURI(), cfg.GameClientVersion(), cfg.GetEnvironment())
	}
	if v := accelbyte.NewClient(accelbyte.WithSDKVersion("9")).Config().SDKVersion(); v != "9" {
		t.Fatalf("SDKVersion override = %q", v)
	}
}

func TestEnvironmentIntegrationSlot(t *testing.T) {
	if !accelbyte.EnvironmentIntegration.Valid() {
		t.Fatal("integration must be a valid slot")
	}
	if env, ok := accelbyte.ParseEnvironment("integration"); !ok || env != accelbyte.EnvironmentIntegration {
		t.Fatalf("ParseEnvironment(integration) = %q %v", env, ok)
	}
	c := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://default.example"),
		accelbyte.WithEnvironments(map[accelbyte.Environment]accelbyte.EnvironmentSettings{
			accelbyte.EnvironmentIntegration: {BaseURL: "https://integration.example"},
		}),
	)
	c.Config().SetEnvironment(accelbyte.EnvironmentIntegration)
	if c.Config().GetEnvironment() != accelbyte.EnvironmentIntegration || c.BaseURL() != "https://integration.example" {
		t.Fatalf("SetEnvironment(Integration): %q %q", c.Config().GetEnvironment(), c.BaseURL())
	}
}
