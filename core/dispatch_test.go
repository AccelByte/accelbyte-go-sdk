// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

type fakeCredentialManager struct {
	token string
	err   error
}

func (f *fakeCredentialManager) GetToken(_ context.Context) (string, error) {
	return f.token, f.err
}
func (f *fakeCredentialManager) StoreToken(_ *accelbyte.TokenData) error          { return nil }
func (f *fakeCredentialManager) SetRefreshFunc(_ accelbyte.RefreshFunc) {}
func (f *fakeCredentialManager) AddTokenListener(_ string, _ func(*accelbyte.TokenData)) {}
func (f *fakeCredentialManager) RemoveTokenListener(_ string) {}
func (f *fakeCredentialManager) ClearToken() error                                { return nil }

// retryOnce returns a handler that fails the first N requests with failStatus,
// then succeeds with 200 and echoes the request body back.
func retryOnce(failStatus int, failCount int) (http.HandlerFunc, *int32) {
	var calls int32
	return func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if int(n) <= failCount {
			w.WriteHeader(failStatus)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}, &calls
}

func TestDispatch_RetryResetsBody(t *testing.T) {
	const payload = `{"grant_type":"client_credentials"}`

	handler, _ := retryOnce(http.StatusServiceUnavailable, 1)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	client := accelbyte.NewClient(
		accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 3, BaseDelay: time.Millisecond}),
	)

	resp, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method:   "POST",
		Path:     "/token",
		JSONBody: map[string]string{"grant_type": "client_credentials"},
		Auth:     accelbyte.AuthNone,
		// a single-use token grant is safe to repeat: opt this request in
		RetryNonIdempotent: true,
	})
	if err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", resp.StatusCode)
	}
	got := strings.TrimSpace(string(resp.Body))
	if !strings.Contains(got, "client_credentials") {
		t.Fatalf("body not resent on retry: got %q, want substring %q", got, "client_credentials")
	}
}

func TestDispatch_RedirectNotFollowed(t *testing.T) {
	location := "https://example.com/callback?code=abc"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, location, http.StatusFound)
	}))
	defer srv.Close()

	client := accelbyte.NewClient(
		accelbyte.WithBaseURL(srv.URL),
	)

	resp, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/authorize",
		Auth:   accelbyte.AuthNone,
	})
	if err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("want 302, got %d (redirect was followed)", resp.StatusCode)
	}
	got := resp.Headers.Get("Location")
	if got != location {
		t.Fatalf("want Location %q, got %q", location, got)
	}
}

func TestDispatch_AuthBearer_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cm := &fakeCredentialManager{token: "test-token"}
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithCredentialManager(cm),
	)
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/",
		Auth:   accelbyte.AuthBearer,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDispatch_AuthBearer_CredentialError(t *testing.T) {
	cm := &fakeCredentialManager{err: errors.New("no token")}
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL("http://localhost:0"),
		accelbyte.WithCredentialManager(cm),
	)
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/",
		Auth:   accelbyte.AuthBearer,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestDispatch_AuthBasic_Header(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("Authorization")
		// base64("myid:mysecret") = "bXlpZDpteXNlY3JldA=="
		want := "Basic bXlpZDpteXNlY3JldA=="
		if got != want {
			t.Errorf("Authorization header = %q, want %q", got, want)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := accelbyte.NewClient(
		accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithClientID("myid"),
		accelbyte.WithClientSecret("mysecret"),
	)
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/",
		Auth:   accelbyte.AuthBasic,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDispatch_PathParams_Escaping(t *testing.T) {
	var gotRawPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// RawPath preserves percent-encoding; Path has %2F decoded back to /
		gotRawPath = r.URL.RawPath
		if gotRawPath == "" {
			gotRawPath = r.URL.Path
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method:     "GET",
		Path:       "/users/{userId}/profile",
		PathParams: map[string]string{"userId": "user/with+special chars"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// url.PathEscape encodes / → %2F, space → %20, leaves + as-is
	want := "/users/user%2Fwith+special%20chars/profile"
	if gotRawPath != want {
		t.Errorf("RawPath = %q, want %q", gotRawPath, want)
	}
}

func TestDispatch_QuerySliceParams(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/items",
		QuerySliceParams: map[string][]string{
			"ids": {"a", "b", "c"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := gotQuery["ids"]
	want := []string{"a", "b", "c"}
	if len(got) != len(want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	for i, v := range want {
		if got[i] != v {
			t.Errorf("ids[%d] = %q, want %q", i, got[i], v)
		}
	}
}

func TestDispatch_NonRetried4xx_PassThrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	// No ExpectedCodes — Dispatch returns (*Response, nil) for any status
	resp, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/missing",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("StatusCode = %d, want %d", resp.StatusCode, http.StatusNotFound)
	}
}

func TestDispatch_ExpectedCodes_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errorCode":10003,"errorMessage":"entity not found"}`))
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method:        "GET",
		Path:          "/missing",
		ExpectedCodes: []int{200},
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error not *accelbyte.Error: %T", err)
	}
	if ae.Message != "entity not found" {
		t.Errorf("Message = %q, want %q", ae.Message, "entity not found")
	}
}

func TestDispatch_AuthBasic_MissingCredentials(t *testing.T) {
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL("http://localhost:0"),
	)
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/",
		Auth:   accelbyte.AuthBasic,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error not *accelbyte.Error: %T", err)
	}
	if ae.Kind != accelbyte.ErrorKindConfigError {
		t.Errorf("Kind = %v, want ErrorKindConfigError", ae.Kind)
	}
}

func TestDispatch_RetryExhausted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 3, BaseDelay: time.Millisecond}))
	resp, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/",
		Auth:   accelbyte.AuthNone,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("StatusCode = %d, want 503", resp.StatusCode)
	}
}

func TestDispatch_FormParams(t *testing.T) {
	var gotBody, gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method:     "POST",
		Path:       "/token",
		Auth:       accelbyte.AuthNone,
		FormParams: map[string]string{"grant_type": "client_credentials"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotContentType != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q, want application/x-www-form-urlencoded", gotContentType)
	}
	if !strings.Contains(gotBody, "grant_type=client_credentials") {
		t.Errorf("body = %q, want grant_type=client_credentials", gotBody)
	}
}

func TestDispatch_JSONBodyMarshalFailure(t *testing.T) {
	client := accelbyte.NewClient(accelbyte.WithBaseURL("http://localhost:0"))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method:   "POST",
		Path:     "/",
		Auth:     accelbyte.AuthNone,
		JSONBody: make(chan int), // channels are not JSON-serializable
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error not *accelbyte.Error: %T", err)
	}
	if ae.Kind != accelbyte.ErrorKindParseError {
		t.Errorf("Kind = %v, want ErrorKindParseError", ae.Kind)
	}
}

func TestDispatch_ExplicitContentTypeNotOverridden(t *testing.T) {
	var gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method:   "PATCH",
		Path:     "/resource",
		Auth:     accelbyte.AuthNone,
		JSONBody: map[string]string{"key": "value"},
		Headers:  map[string]string{"Content-Type": "application/merge-patch+json"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotContentType != "application/merge-patch+json" {
		t.Errorf("Content-Type = %q, want application/merge-patch+json", gotContentType)
	}
}

func TestDispatch_ExpectedCodes_NonJSONErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal server error"))
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 3, BaseDelay: time.Millisecond}))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method:        "GET",
		Path:          "/",
		Auth:          accelbyte.AuthNone,
		ExpectedCodes: []int{200},
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error not *accelbyte.Error: %T", err)
	}
	if ae.Message != "HTTP 500" {
		t.Errorf("Message = %q, want \"HTTP 500\"", ae.Message)
	}
}

func TestDispatch_ContextDeadlineExceeded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, err := client.Dispatch(ctx, &accelbyte.Request{
		Method: "GET",
		Path:   "/slow",
		Auth:   accelbyte.AuthNone,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error not *accelbyte.Error: %T", err)
	}
	if ae.Kind != accelbyte.ErrorKindTimeout {
		t.Errorf("Kind = %v, want ErrorKindTimeout", ae.Kind)
	}
}

func TestDispatch_ContextCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	done := make(chan error, 1)
	go func() {
		_, err := client.Dispatch(ctx, &accelbyte.Request{
			Method: "GET",
			Path:   "/slow",
			Auth:   accelbyte.AuthNone,
		})
		done <- err
	}()
	cancel()

	err := <-done
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error not *accelbyte.Error: %T", err)
	}
	if ae.Kind != accelbyte.ErrorKindCancelled {
		t.Errorf("Kind = %v, want ErrorKindCancelled", ae.Kind)
	}
}

func TestDispatch_PathMissingLeadingSlash(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "users/profile",
		Auth:   accelbyte.AuthNone,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotPath != "/users/profile" {
		t.Errorf("Path = %q, want /users/profile", gotPath)
	}
}

func TestDispatch_JSONBody_TypedNilSendsNoBody(t *testing.T) {
	var gotContentType string
	var gotBodyLen int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBodyLen = len(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	type Body struct{ Name string }
	var typed *Body // typed nil

	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method:   "POST",
		Path:     "/resource",
		Auth:     accelbyte.AuthNone,
		JSONBody: typed, // typed nil interface
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotContentType != "application/json" { // bodiless POST still declares JSON
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
	if gotBodyLen != 0 {
		t.Errorf("body length = %d, want 0", gotBodyLen)
	}
}

func TestDispatch_ResponseBodyTooLarge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// write 3 bytes over the 10-byte test limit
		_, _ = w.Write(make([]byte, 13))
	}))
	defer srv.Close()

	client := accelbyte.NewClient(
		accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithMaxResponseBodyBytes(10),
	)
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "GET",
		Path:   "/big",
		Auth:   accelbyte.AuthNone,
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error not *accelbyte.Error: %T", err)
	}
	if ae.Kind != accelbyte.ErrorKindServerError {
		t.Errorf("Kind = %v, want ErrorKindServerError", ae.Kind)
	}
}

func TestErrorKindFromStatus(t *testing.T) {
	cases := []struct {
		status int
		want   accelbyte.ErrorKind
	}{
		{200, accelbyte.ErrorKindUnknown},
		{400, accelbyte.ErrorKindClientError},
		{401, accelbyte.ErrorKindAuthError},
		{403, accelbyte.ErrorKindAuthError},
		{429, accelbyte.ErrorKindRateLimited},
		{500, accelbyte.ErrorKindServerError},
		{503, accelbyte.ErrorKindServerError},
		{599, accelbyte.ErrorKindServerError},
	}
	for _, c := range cases {
		got := accelbyte.ErrorKindFromStatus(c.status)
		if got != c.want {
			t.Errorf("ErrorKindFromStatus(%d) = %v, want %v", c.status, got, c.want)
		}
	}
}

// rejectingCM is a CredentialManager that also implements TokenRejectionHandler.
type rejectingCM struct {
	fakeCredentialManager
	mu       sync.Mutex
	rejected []string
	onReject func(c *rejectingCM, rejected string) error
}

func (c *rejectingCM) GetToken(_ context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token, c.err
}

func (c *rejectingCM) OnTokenRejected(_ context.Context, rejected string) error {
	c.mu.Lock()
	c.rejected = append(c.rejected, rejected)
	c.mu.Unlock()
	return c.onReject(c, rejected)
}

func (c *rejectingCM) setToken(t string) { c.mu.Lock(); c.token = t; c.mu.Unlock() }
func (c *rejectingCM) calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.rejected...)
}

func refreshTo(tok string) func(*rejectingCM, string) error {
	return func(c *rejectingCM, _ string) error { c.setToken(tok); return nil }
}

// authServer answers status for every request whose bearer is not okToken, 200 otherwise.
func authServer(status int, okToken string) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		if okToken != "" && r.Header.Get("Authorization") == "Bearer "+okToken {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(status)
	}))
	return srv, &seen
}

func dispatchAuth(srv *httptest.Server, cm accelbyte.CredentialManager, auth accelbyte.AuthType) error {
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithCredentialManager(cm),
		accelbyte.WithClientID("id"),
		accelbyte.WithClientSecret("secret"),
	)
	_, err := client.Dispatch(context.Background(), &accelbyte.Request{
		Method: "POST", Path: "/", Auth: auth, JSONBody: map[string]string{"a": "b"},
		ExpectedCodes: []int{200},
	})
	return err
}

func TestDispatch_401_RefreshAndRetry_Success(t *testing.T) {
	srv, seen := authServer(401, "new")
	defer srv.Close()
	cm := &rejectingCM{fakeCredentialManager: fakeCredentialManager{token: "old"}, onReject: refreshTo("new")}
	if err := dispatchAuth(srv, cm, accelbyte.AuthBearer); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cm.calls(); len(got) != 1 || got[0] != "old" {
		t.Fatalf("handler calls = %v, want [old]", got)
	}
	if len(*seen) != 2 || (*seen)[0] != "Bearer old" || (*seen)[1] != "Bearer new" {
		t.Fatalf("requests = %v", *seen)
	}
}

func TestDispatch_401_Twice_ReturnsError(t *testing.T) {
	srv, seen := authServer(401, "")
	defer srv.Close()
	cm := &rejectingCM{fakeCredentialManager: fakeCredentialManager{token: "old"}, onReject: refreshTo("new")}
	err := dispatchAuth(srv, cm, accelbyte.AuthBearer)
	var ae *accelbyte.Error
	if !errors.As(err, &ae) || ae.Response == nil || ae.Response.StatusCode != 401 {
		t.Fatalf("want 401 error, got %v", err)
	}
	if len(*seen) != 2 || len(cm.calls()) != 1 {
		t.Fatalf("requests=%d handler calls=%d, want 2 and 1", len(*seen), len(cm.calls()))
	}
}

func TestDispatch_401_HandlerError_NoRetry(t *testing.T) {
	srv, seen := authServer(401, "")
	defer srv.Close()
	cm := &rejectingCM{fakeCredentialManager: fakeCredentialManager{token: "old"},
		onReject: func(*rejectingCM, string) error { return errors.New("refresh failed") }}
	err := dispatchAuth(srv, cm, accelbyte.AuthBearer)
	var ae *accelbyte.Error
	if !errors.As(err, &ae) || ae.Response == nil || ae.Response.StatusCode != 401 {
		t.Fatalf("want 401 error, got %v", err)
	}
	if len(*seen) != 1 || len(cm.calls()) != 1 {
		t.Fatalf("requests=%d handler calls=%d, want 1 and 1", len(*seen), len(cm.calls()))
	}
}

func TestDispatch_401_NoHandlerInterface_NoRetry(t *testing.T) {
	srv, seen := authServer(401, "")
	defer srv.Close()
	err := dispatchAuth(srv, &fakeCredentialManager{token: "old"}, accelbyte.AuthBearer)
	if err == nil || len(*seen) != 1 {
		t.Fatalf("err=%v requests=%d, want error and 1 request", err, len(*seen))
	}
}

func TestDispatch_401_BasicAndNone_NeverInvokeHandler(t *testing.T) {
	for _, at := range []accelbyte.AuthType{accelbyte.AuthBasic, accelbyte.AuthNone} {
		srv, seen := authServer(401, "")
		cm := &rejectingCM{fakeCredentialManager: fakeCredentialManager{token: "old"}, onReject: refreshTo("new")}
		if err := dispatchAuth(srv, cm, at); err == nil {
			t.Fatalf("auth %d: want error", at)
		}
		if len(cm.calls()) != 0 || len(*seen) != 1 {
			t.Fatalf("auth %d: handler calls=%d requests=%d", at, len(cm.calls()), len(*seen))
		}
		srv.Close()
	}
}

func TestDispatch_NonUnauthorized_NeverInvokeHandler(t *testing.T) {
	for _, status := range []int{403, 500} {
		srv, _ := authServer(status, "")
		cm := &rejectingCM{fakeCredentialManager: fakeCredentialManager{token: "old"}, onReject: refreshTo("new")}
		_ = dispatchAuth(srv, cm, accelbyte.AuthBearer)
		if len(cm.calls()) != 0 {
			t.Fatalf("status %d: handler called %d times", status, len(cm.calls()))
		}
		srv.Close()
	}
}

func TestDispatch_401_SameTokenAfterHandler_NoRetry(t *testing.T) {
	srv, seen := authServer(401, "")
	defer srv.Close()
	// Handler reports success but the manager still hands out the rejected token.
	cm := &rejectingCM{fakeCredentialManager: fakeCredentialManager{token: "old"},
		onReject: func(*rejectingCM, string) error { return nil }}
	err := dispatchAuth(srv, cm, accelbyte.AuthBearer)
	var ae *accelbyte.Error
	if !errors.As(err, &ae) || ae.Response == nil || ae.Response.StatusCode != 401 {
		t.Fatalf("want original 401 error, got %v", err)
	}
	if len(*seen) != 1 || len(cm.calls()) != 1 {
		t.Fatalf("requests=%d handler calls=%d, want 1 and 1", len(*seen), len(cm.calls()))
	}
}

func TestDispatch_GetTokenSentinelErrorNotMutated(t *testing.T) {
	srv, _ := authServer(200, "")
	defer srv.Close()
	sentinel := &accelbyte.Error{Kind: accelbyte.ErrorKindAuthError, Source: accelbyte.ErrorSourceAuth, Message: "shared sentinel"}
	cm := &fakeCredentialManager{err: sentinel}
	err := dispatchAuth(srv, cm, accelbyte.AuthBearer)
	var ae *accelbyte.Error
	if !errors.As(err, &ae) || ae.Request == nil {
		t.Fatalf("want *Error carrying request info, got %v", err)
	}
	if ae == sentinel {
		t.Fatal("Dispatch returned the shared sentinel itself")
	}
	if sentinel.Request != nil || sentinel.Cause != nil {
		t.Fatalf("shared sentinel mutated: %+v", sentinel)
	}
	if !errors.Is(err, sentinel) {
		t.Fatal("errors.Is no longer matches the sentinel")
	}

	// Package-level sentinel from the SDK itself.
	cm = &fakeCredentialManager{err: accelbyte.ErrRefreshTokenRejected}
	err = dispatchAuth(srv, cm, accelbyte.AuthBearer)
	if !errors.Is(err, accelbyte.ErrRefreshTokenRejected) {
		t.Fatalf("errors.Is lost ErrRefreshTokenRejected: %v", err)
	}
	if rr := accelbyte.ErrRefreshTokenRejected.(*accelbyte.Error); rr.Request != nil || rr.Cause != nil {
		t.Fatalf("ErrRefreshTokenRejected mutated: %+v", rr)
	}
}

func TestDispatch_DefaultRetryPolicy(t *testing.T) {
	run := func(method string, status int, optIn bool, opts ...accelbyte.Option) int {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(status)
		}))
		defer srv.Close()
		c := accelbyte.NewClient(append([]accelbyte.Option{accelbyte.WithBaseURL(srv.URL)}, opts...)...)
		if _, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: method, Path: "/", Auth: accelbyte.AuthNone, RetryNonIdempotent: optIn}); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		return calls
	}
	fastOpt := accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 3, BaseDelay: time.Millisecond})
	if n := run("GET", 429, false, fastOpt); n != 1 {
		t.Errorf("GET 429 calls = %d, want 1 (4xx not retried)", n)
	}
	for _, m := range []string{"POST", "PATCH", "PUT", "DELETE"} {
		if n := run(m, 503, false, fastOpt); n != 1 {
			t.Errorf("%s 503 calls = %d, want 1 (writes not retried by default)", m, n)
		}
		if n := run(m, 503, true, fastOpt); n != 4 {
			t.Errorf("%s 503 opted in calls = %d, want 4", m, n)
		}
	}
	for _, m := range []string{"GET", "HEAD", "OPTIONS"} {
		if n := run(m, 503, false, fastOpt); n != 4 {
			t.Errorf("%s 503 calls = %d, want 4 (1 + 3 retries)", m, n)
		}
	}
}

func TestDispatch_BodilessWriteDefaultsJSONContentType(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))

	cases := []struct {
		method  string
		headers map[string]string
		body    any
		want    string
	}{
		{"POST", nil, nil, "application/json"},
		{"PUT", nil, nil, "application/json"},
		{"PATCH", nil, nil, "application/json"},
		{"GET", nil, nil, ""},
		{"DELETE", nil, nil, ""},
		{"POST", map[string]string{"Content-Type": "text/plain"}, nil, "text/plain"},
		{"POST", nil, map[string]string{"a": "b"}, "application/json"},
	}
	for _, tc := range cases {
		got = "unset"
		_, err := client.Dispatch(context.Background(), &accelbyte.Request{
			Method: tc.method, Path: "/x", Headers: tc.headers, JSONBody: tc.body,
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.method, err)
		}
		if got != tc.want {
			t.Errorf("%s headers=%v body=%v: Content-Type %q, want %q", tc.method, tc.headers, tc.body, got, tc.want)
		}
	}
}

func TestDispatch_BodilessPostPreSendHookCanOverrideContentType(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithPreSendHook(func(r *http.Request) { r.Header.Del("Content-Type") }),
	)
	if _, err := client.Dispatch(context.Background(), &accelbyte.Request{Method: "POST", Path: "/x"}); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("hook removal ignored: %q", got)
	}
}
