// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

// minimalClient satisfies the builder's needs without a real *accelbyte.Client.
type minimalClient struct {
	baseURL string
	hc      accelbyte.HttpClient
	creds   accelbyte.CredentialManager
	retry   accelbyte.HttpRetry
}

func (m *minimalClient) BaseURL() string                          { return m.baseURL }
func (m *minimalClient) ClientID() string                         { return "cid" }
func (m *minimalClient) ClientSecret() string                     { return "csecret" }
func (m *minimalClient) AppName() string                          { return "" }
func (m *minimalClient) HTTPClient() accelbyte.HttpClient         { return m.hc }
func (m *minimalClient) Credentials() accelbyte.CredentialManager { return m.creds }
func (m *minimalClient) Retry() accelbyte.HttpRetry               { return m.retry }

type staticCreds struct{ token string }

func (s *staticCreds) GetToken(_ context.Context) (string, error) { return s.token, nil }
func (s *staticCreds) StoreToken(_ *accelbyte.TokenData) error     { return nil }
func (s *staticCreds) SetRefreshFunc(_ accelbyte.RefreshFunc) {}
func (s *staticCreds) AddTokenListener(_ string, _ func(*accelbyte.TokenData)) {}
func (s *staticCreds) RemoveTokenListener(_ string) {}
func (s *staticCreds) ClearToken() error                            { return nil }

func TestBuilderGetSetsMethod(t *testing.T) {
	var gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{
		baseURL: srv.URL,
		hc:      sdkhttp.NewDefaultClient(),
		retry:   sdkhttp.NewNoRetry(),
	}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/test").Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotMethod != http.MethodGet {
		t.Fatalf("expected GET, got %s", gotMethod)
	}
}

func TestBuilderWithQueryParam(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("foo")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/test").
		WithQueryParam("foo", "bar").
		Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotQuery != "bar" {
		t.Fatalf("expected bar, got %s", gotQuery)
	}
}

func TestBuilderWithPathParam(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/users/{userId}").
		WithPathParam("userId", "abc123").
		Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotPath != "/users/abc123" {
		t.Fatalf("expected /users/abc123, got %s", gotPath)
	}
}

func TestBuilderWithJSONBody(t *testing.T) {
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodPost, "/test").
		WithJSONBody(map[string]string{"name": "alice"}).
		Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotBody["name"] != "alice" {
		t.Fatalf("expected alice, got %v", gotBody)
	}
}

func TestBuilderWithBearerToken(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{
		baseURL: srv.URL,
		hc:      sdkhttp.NewDefaultClient(),
		retry:   sdkhttp.NewNoRetry(),
		creds:   &staticCreds{token: "my-token"},
	}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/test").
		WithBearerToken().
		Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotAuth != "Bearer my-token" {
		t.Fatalf("expected Bearer my-token, got %s", gotAuth)
	}
}

func TestBuilderWithBasicAuth(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodPost, "/token").
		WithBasicAuth().
		Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(gotAuth, "Basic ") {
		t.Fatalf("expected Basic auth header, got %s", gotAuth)
	}
}

func TestBuilderRetriesOn500(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(500)
	}))
	defer srv.Close()

	mc := &minimalClient{
		baseURL: srv.URL,
		hc:      sdkhttp.NewDefaultClient(),
		retry:   sdkhttp.NewLinearRetry(2, time.Millisecond),
	}
	resp, _ := sdkhttp.NewBuilder(mc, http.MethodGet, "/test").Execute(context.Background())
	if resp != nil {
		resp.Body.Close()
	}
	if calls != 3 { // 1 initial + 2 retries
		t.Fatalf("expected 3 calls (1 + 2 retries), got %d", calls)
	}
}

func TestBuilderWithFormParam(t *testing.T) {
	var gotForm string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.FormValue("grant_type")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodPost, "/token").
		WithFormParam("grant_type", "password").
		Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotForm != "password" {
		t.Fatalf("expected password, got %s", gotForm)
	}
}

func TestBuilderNon2xxReturnsError(t *testing.T) {
	for _, code := range []int{400, 401, 404, 429, 500, 503} {
		t.Run(fmt.Sprintf("status_%d", code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
			}))
			defer srv.Close()

			mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
			resp, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/test").Execute(context.Background())
			if err == nil {
				if resp != nil {
					resp.Body.Close()
				}
				t.Fatalf("status %d: expected error, got nil", code)
			}
			if resp != nil {
				t.Fatalf("status %d: expected nil response, got %v", code, resp)
			}
		})
	}
}

func TestBuilderBearerWithNilCredentialsReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()

	// creds intentionally left nil
	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	_, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/secure").
		WithBearerToken().
		Execute(context.Background())
	if err == nil {
		t.Fatal("expected error when Credentials() is nil and WithBearerToken() is set")
	}
}

func TestBuilderBasicAuthWithEmptyCredentialsReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()

	// minimalClient always returns "cid"/"csecret"; use a bare clientIDSecret-less stub.
	mc := &emptyCredsClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	_, err := sdkhttp.NewBuilder(mc, http.MethodPost, "/token").
		WithBasicAuth().
		Execute(context.Background())
	if err == nil {
		t.Fatal("expected error when ClientID/ClientSecret are empty and WithBasicAuth() is set")
	}
}

// emptyCredsClient is a ClientAccessor with empty ClientID/ClientSecret for testing.
type emptyCredsClient struct {
	baseURL string
	hc      accelbyte.HttpClient
	retry   accelbyte.HttpRetry
}

func (e *emptyCredsClient) BaseURL() string                          { return e.baseURL }
func (e *emptyCredsClient) ClientID() string                         { return "" }
func (e *emptyCredsClient) ClientSecret() string                     { return "" }
func (e *emptyCredsClient) AppName() string                          { return "" }
func (e *emptyCredsClient) HTTPClient() accelbyte.HttpClient         { return e.hc }
func (e *emptyCredsClient) Credentials() accelbyte.CredentialManager { return nil }
func (e *emptyCredsClient) Retry() accelbyte.HttpRetry               { return e.retry }

func TestBuilderDefaultUserAgent(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/test").Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(gotUA, "accelbyte-go-sdk/") {
		t.Fatalf("expected default SDK User-Agent, got %q", gotUA)
	}
}

func TestBuilderCallerUserAgentPreserved(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	resp, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/test").
		WithHeader("User-Agent", "custom/1.0").
		Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotUA != "custom/1.0" {
		t.Fatalf("caller User-Agent overwritten: got %q", gotUA)
	}
}

func TestBuilderAuthHeaderRedactedInError(t *testing.T) {
	// Authorization in request must be "Bearer ***" and Set-Cookie in response *** in the
	// error object — never the real token/credential value.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "session=secret123")
		w.WriteHeader(500)
	}))
	defer srv.Close()

	mc := &minimalClient{
		baseURL: srv.URL,
		hc:      sdkhttp.NewDefaultClient(),
		retry:   sdkhttp.NewNoRetry(),
		creds:   &staticCreds{token: "real-bearer-token"},
	}
	_, err := sdkhttp.NewBuilder(mc, http.MethodGet, "/secure").
		WithBearerToken().
		Execute(context.Background())
	if err == nil {
		t.Fatal("expected error from 500 response")
	}

	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T", err)
	}
	if sdkErr.Request == nil {
		t.Fatal("expected Request to be populated in error")
	}
	if got := sdkErr.Request.Headers.Get("Authorization"); got != "Bearer ***" {
		t.Fatalf("Authorization not redacted in request info: got %q", got)
	}
	if sdkErr.Response == nil {
		t.Fatal("expected Response to be populated in error")
	}
	if got := sdkErr.Response.Headers.Get("Set-Cookie"); got != "***" {
		t.Fatalf("Set-Cookie not redacted in response info: got %q", got)
	}
}


func TestBuilderBodilessWriteDefaultsJSONContentType(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Content-Type")
		w.WriteHeader(204)
	}))
	defer srv.Close()
	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}

	for method, want := range map[string]string{
		http.MethodPost: "application/json", http.MethodPut: "application/json",
		http.MethodPatch: "application/json", http.MethodGet: "", http.MethodDelete: "",
	} {
		got = "unset"
		resp, err := sdkhttp.NewBuilder(mc, method, "/t").Execute(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got != want {
			t.Errorf("%s: Content-Type %q, want %q", method, got, want)
		}
	}

	got = "unset"
	resp, err := sdkhttp.NewBuilder(mc, http.MethodPost, "/t").WithHeader("Content-Type", "text/plain").Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != "text/plain" {
		t.Errorf("caller header lost: %q", got)
	}
}

// publicClient is a public client: ClientID set, ClientSecret empty.
type publicClient struct{ emptyCredsClient }

func (p *publicClient) ClientID() string { return "cid" }

// TestBuilderBasicAuthEmptySecretSendsIDColon: client_secret is optional, so an empty secret
// still yields a Basic header carrying the client id with an empty secret ("cid:").
func TestBuilderBasicAuthEmptySecretSendsIDColon(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	pc := &publicClient{emptyCredsClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}}
	if _, err := sdkhttp.NewBuilder(pc, http.MethodPost, "/token").WithBasicAuth().Execute(context.Background()); err != nil {
		t.Fatalf("public client basic auth: %v", err)
	}
	if want := "Basic Y2lkOg=="; gotAuth != want {
		t.Fatalf("Authorization = %q, want %q", gotAuth, want)
	}
}

// The write gate holds for every policy, a WithRetry one included, and for clients that do not
// implement RetryAllowed: PUT/DELETE/POST/PATCH are sent once unless that request opts in.
func TestBuilderWriteGate_ExplicitPolicyCannotBypassIt(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(503)
	}))
	defer srv.Close()
	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}
	always := sdkhttp.NewLinearRetry(3, time.Millisecond)

	for _, m := range []string{http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete} {
		calls = 0
		resp, _ := sdkhttp.NewBuilder(mc, m, "/x").WithRetry(always).Execute(context.Background())
		if resp != nil {
			resp.Body.Close()
		}
		if calls != 1 {
			t.Errorf("%s without opt-in: %d calls, want 1", m, calls)
		}
	}
}

func TestBuilderWriteGate_RequestOptInRetriesAWrite(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(503)
	}))
	defer srv.Close()
	mc := &minimalClient{baseURL: srv.URL, hc: sdkhttp.NewDefaultClient(), retry: sdkhttp.NewNoRetry()}

	resp, _ := sdkhttp.NewBuilder(mc, http.MethodPost, "/x").
		WithRetry(sdkhttp.NewLinearRetry(2, time.Millisecond)).WithRetryNonIdempotent().Execute(context.Background())
	if resp != nil {
		resp.Body.Close()
	}
	if calls != 3 { // 1 + 2 retries
		t.Fatalf("POST with opt-in: %d calls, want 3", calls)
	}
}
