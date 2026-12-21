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
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

type fixedRetry struct{ max int }

func (f fixedRetry) ShouldRetry(attempt int, _ *http.Response, _ error) bool { return attempt <= f.max }
func (fixedRetry) Delay(int) time.Duration                                   { return time.Millisecond }

var fastRetry = accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 3, BaseDelay: time.Millisecond})

// Default policy: 3 retries (4 attempts) on a retryable status, delay ~1s, 2s, 4s within +/-25%, capped at 30s.
func TestRetryConformance_DefaultPolicyAttemptsAndDelays(t *testing.T) {
	p := accelbyte.NewClient().Retry()
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable}
	for a := 1; a <= 3; a++ {
		if !p.ShouldRetry(a, resp, nil) {
			t.Errorf("ShouldRetry(%d) = false, want true", a)
		}
	}
	if p.ShouldRetry(4, resp, nil) {
		t.Error("ShouldRetry(4) = true, want false (4 attempts in total)")
	}
	for a, base := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second} {
		for i := 0; i < 100; i++ {
			if d := p.Delay(a); d < base*3/4 || d > base*5/4 {
				t.Fatalf("Delay(%d) = %v, want within %v +/-25%%", a, d, base)
			}
		}
	}
	if d := p.Delay(40); d > 30*time.Second {
		t.Fatalf("Delay(40) = %v exceeds the 30s cap", d)
	}
}

func TestRetryConformance_EachRetryableStatusIsRetried(t *testing.T) {
	for _, status := range []int{500, 502, 503, 504} {
		srv, calls := countingServer(status)
		c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), fastRetry)
		_ = dispatchGet(context.Background(), c)
		srv.Close()
		if n := atomic.LoadInt32(calls); n != 4 {
			t.Errorf("status %d: %d requests, want 4", status, n)
		}
	}
}

func TestRetryConformance_OtherStatusesAreNotRetried(t *testing.T) {
	for _, status := range []int{501, 429, 408, 400, 401, 404} {
		srv, calls := countingServer(status)
		c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), fastRetry)
		_ = dispatchGet(context.Background(), c)
		srv.Close()
		if n := atomic.LoadInt32(calls); n != 1 {
			t.Errorf("status %d: %d requests, want 1", status, n)
		}
	}
}

// A connection dropped by the server is a transport error; a GET is retried.
func TestRetryConformance_TransportErrorRetriedOnGet(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), fastRetry)
	if err := dispatchGet(context.Background(), c); err == nil {
		t.Fatal("want transport error")
	}
	if n := atomic.LoadInt32(&calls); n != 4 {
		t.Fatalf("%d requests, want 4", n)
	}
}

// WithHttpRetry replaces the default policy entirely (RetrySettings are ignored).
func TestRetryConformance_CustomPolicyReplacesDefault(t *testing.T) {
	srv, calls := countingServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), fastRetry, accelbyte.WithHttpRetry(fixedRetry{max: 1}))
	_ = dispatchGet(context.Background(), c)
	if n := atomic.LoadInt32(calls); n != 2 {
		t.Fatalf("%d requests, want 2 (custom policy: 1 retry)", n)
	}
}

// A builder-level WithRetry replaces the instance policy for that request.
func TestRetryConformance_PerRequestPolicyReplacesInstancePolicy(t *testing.T) {
	srv, calls := countingServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), fastRetry)
	resp, _ := sdkhttp.Get(c, "/x").WithRetry(fixedRetry{max: 1}).Execute(context.Background())
	if resp != nil {
		resp.Body.Close()
	}
	if n := atomic.LoadInt32(calls); n != 2 {
		t.Fatalf("per-request policy: %d requests, want 2", n)
	}
	atomic.StoreInt32(calls, 0)
	resp, _ = sdkhttp.Get(c, "/x").Execute(context.Background())
	if resp != nil {
		resp.Body.Close()
	}
	if n := atomic.LoadInt32(calls); n != 4 {
		t.Fatalf("instance policy afterwards: %d requests, want 4", n)
	}
}

// Retry-After is ignored: the policy's own delay applies, never the server's hint.
func TestRetryConformance_RetryAfterIgnored(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), fastRetry)
	start := time.Now()
	_ = dispatchGet(context.Background(), c)
	if n := atomic.LoadInt32(&calls); n != 4 || time.Since(start) > 5*time.Second {
		t.Fatalf("%d requests in %v, want 4 without waiting for Retry-After", n, time.Since(start))
	}
}
