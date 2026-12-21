// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// alwaysRetry says "retry" for everything, three times, with no knowledge of methods.
type alwaysRetry struct{}

func (alwaysRetry) ShouldRetry(attempt int, _ *http.Response, _ error) bool { return attempt <= 3 }
func (alwaysRetry) Delay(int) time.Duration                                 { return time.Millisecond }

func gateServer(status int) (*httptest.Server, *int32) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(status)
	}))
	return srv, &calls
}

func dispatchMethod(t *testing.T, c *accelbyte.Client, method string, optIn bool) {
	t.Helper()
	_, _ = c.Dispatch(context.Background(), &accelbyte.Request{
		Method: method, Path: "/x", Auth: accelbyte.AuthNone, RetryNonIdempotent: optIn,
	})
}

// The loop enforces the write gate: an injected policy that always says retry cannot retry a write
// unless that one request opted in.
func TestRetryWriteGate_InjectedPolicyCannotBypassTheGate(t *testing.T) {
	srv, calls := gateServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpRetry(alwaysRetry{}))

	for _, m := range []string{"POST", "PATCH", "PUT", "DELETE"} {
		atomic.StoreInt32(calls, 0)
		dispatchMethod(t, c, m, false)
		if n := atomic.LoadInt32(calls); n != 1 {
			t.Errorf("%s without opt-in: %d requests, want 1", m, n)
		}
	}
}

func TestRetryWriteGate_GetStillRetriedWithInjectedPolicy(t *testing.T) {
	srv, calls := gateServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpRetry(alwaysRetry{}))

	dispatchMethod(t, c, "GET", false)
	if n := atomic.LoadInt32(calls); n != 4 {
		t.Errorf("GET: %d requests, want 4", n)
	}
}

func TestRetryWriteGate_RequestOptInRetriesAWrite_andIsNotSticky(t *testing.T) {
	srv, calls := gateServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpRetry(alwaysRetry{}))

	dispatchMethod(t, c, "POST", true)
	if n := atomic.LoadInt32(calls); n != 4 {
		t.Errorf("POST with opt-in: %d requests, want 4", n)
	}
	atomic.StoreInt32(calls, 0)
	dispatchMethod(t, c, "POST", false)
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Errorf("next POST without opt-in: %d requests, want 1 (opt-in is per request)", n)
	}
}

func TestRetryWriteGate_DefaultPolicyWithRequestOptIn(t *testing.T) {
	srv, calls := gateServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 3, BaseDelay: time.Millisecond}))

	dispatchMethod(t, c, "DELETE", true)
	if n := atomic.LoadInt32(calls); n != 4 {
		t.Errorf("DELETE with opt-in: %d requests, want 4", n)
	}
}
