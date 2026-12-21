// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

func countingServer(status int) (*httptest.Server, *int32) {
	var n int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		w.WriteHeader(status)
	})), &n
}

func dispatchGet(ctx context.Context, c *accelbyte.Client) error {
	_, err := c.Dispatch(ctx, &accelbyte.Request{Method: "GET", Path: "/x", Auth: accelbyte.AuthNone})
	return err
}

// Cancelling while Dispatch waits out a backoff returns promptly, as Cancelled, with no further attempt.
func TestRetryContract_CancelDuringBackoffIsPromptAndFinal(t *testing.T) {
	srv, calls := countingServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 5, BaseDelay: 10 * time.Second, MaxDelay: 30 * time.Second}))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	err := dispatchGet(ctx, c)
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("wait not cancellable: returned after %v", el)
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) || ae.Kind != accelbyte.ErrorKindCancelled || !errors.Is(err, context.Canceled) {
		t.Fatalf("want Cancelled error, got %v", err)
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("server hit %d times, want 1 (cancel must not be retried)", n)
	}
}

// A context cancelled before the call reaches the server zero times, even with a zero backoff.
func TestRetryContract_PreCancelledNeverRetried(t *testing.T) {
	srv, calls := countingServer(http.StatusOK)
	defer srv.Close()
	for _, base := range []time.Duration{0, time.Millisecond} {
		c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL),
			accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 5, BaseDelay: base}))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := dispatchGet(ctx, c)
		var ae *accelbyte.Error
		if !errors.As(err, &ae) || ae.Kind != accelbyte.ErrorKindCancelled {
			t.Fatalf("base=%v: want Cancelled, got %v", base, err)
		}
	}
	if n := atomic.LoadInt32(calls); n != 0 {
		t.Fatalf("server hit %d times, want 0", n)
	}
}

// A caller deadline expiring during a backoff is a Timeout and is not retried further.
func TestRetryContract_DeadlineDuringBackoff(t *testing.T) {
	srv, calls := countingServer(http.StatusBadGateway)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 5, BaseDelay: 10 * time.Second}))
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	err := dispatchGet(ctx, c)
	var ae *accelbyte.Error
	if !errors.As(err, &ae) || ae.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("want Timeout, got %v", err)
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("server hit %d times, want 1", n)
	}
}

// The HttpRequestBuilder honours the same cancellation contract.
func TestRetryContract_BuilderCancelDuringBackoff(t *testing.T) {
	srv, calls := countingServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 5, BaseDelay: 10 * time.Second}))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	resp, err := sdkhttp.Get(c, "/x").Execute(ctx)
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("builder wait not cancellable: err=%v after %v", err, time.Since(start))
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("server hit %d times, want 1", n)
	}
}

// The delay never exceeds the cap, jitter included, for the default and settings-built policies
// and for the sdkhttp policy, at every attempt up to and beyond the shift clamp.
func TestRetryContract_DelayNeverExceedsCap(t *testing.T) {
	const cap = 2 * time.Second
	policies := map[string]accelbyte.HttpRetry{
		"settings":     accelbyte.NewClient(accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 100, BaseDelay: time.Second, MaxDelay: cap, Jitter: 0.25})).Retry(),
		"default":      accelbyte.NewClient().Retry(),
		"sdkhttp":      sdkhttp.NewExponentialRetry(100, time.Second),
		"sdkhttp-huge": sdkhttp.NewExponentialRetry(100, time.Hour),
		"hugebase":     accelbyte.NewClient(accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 100, BaseDelay: time.Hour, MaxDelay: cap, Jitter: 0.25})).Retry(),
		"jitter-one":   accelbyte.NewClient(accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 100, BaseDelay: time.Second, MaxDelay: cap, Jitter: 1})).Retry(),
	}
	limits := map[string]time.Duration{"settings": cap, "default": 30 * time.Second, "sdkhttp": 30 * time.Second, "sdkhttp-huge": 30 * time.Second, "hugebase": cap, "jitter-one": cap}
	for name, p := range policies {
		for attempt := 1; attempt <= 64; attempt++ {
			for i := 0; i < 20; i++ {
				if d := p.Delay(attempt); d > limits[name] || d < 0 {
					t.Fatalf("%s: Delay(%d)=%v outside [0,%v]", name, attempt, d, limits[name])
				}
			}
		}
	}
}

// MaxAttempts 0 (http_retry_max=0) means exactly one request, for retryable statuses and
// transport errors, with and without opting POST in.
func TestRetryContract_ZeroRetriesDisablesRetry(t *testing.T) {
	srv, calls := countingServer(http.StatusServiceUnavailable)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 0, BaseDelay: time.Millisecond}))
	for _, m := range []string{"GET", "POST"} {
		atomic.StoreInt32(calls, 0)
		_, _ = c.Dispatch(context.Background(), &accelbyte.Request{Method: m, Path: "/x", Auth: accelbyte.AuthNone, RetryNonIdempotent: true})
		if n := atomic.LoadInt32(calls); n != 1 {
			t.Fatalf("%s: %d requests, want 1", m, n)
		}
	}
	// transport error: closed server
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	if c.Retry().ShouldRetry(1, nil, errors.New("boom")) {
		t.Fatal("ShouldRetry must be false with MaxAttempts 0 on transport error")
	}
	c2 := accelbyte.NewClient(accelbyte.WithBaseURL(url),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 0, BaseDelay: 5 * time.Second}))
	start := time.Now()
	if err := dispatchGet(context.Background(), c2); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("transport error must fail fast without retry: %v after %v", err, time.Since(start))
	}
}
