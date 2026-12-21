// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

func TestNoRetryNeverRetries(t *testing.T) {
	r := sdkhttp.NewNoRetry()
	if r.ShouldRetry(1, &http.Response{StatusCode: 500}, nil) {
		t.Fatal("NoRetry should never retry")
	}
}

func TestLinearRetryRetriesOn500(t *testing.T) {
	r := sdkhttp.NewLinearRetry(3, 10*time.Millisecond)
	if !r.ShouldRetry(1, &http.Response{StatusCode: 500}, nil) {
		t.Fatal("should retry on 500")
	}
	if !r.ShouldRetry(3, &http.Response{StatusCode: 500}, nil) {
		t.Fatal("attempt 3 is the third retry and must be allowed")
	}
	if r.ShouldRetry(4, &http.Response{StatusCode: 500}, nil) {
		t.Fatal("should stop after maxAttempts")
	}
}

func TestLinearRetryDoesNotRetryOn400(t *testing.T) {
	r := sdkhttp.NewLinearRetry(3, 10*time.Millisecond)
	if r.ShouldRetry(1, &http.Response{StatusCode: 400}, nil) {
		t.Fatal("must not retry 4xx")
	}
}

func TestLinearRetryDelay(t *testing.T) {
	r := sdkhttp.NewLinearRetry(3, 100*time.Millisecond)
	// attempt is 1-based; the first retry waits one interval (thundering-herd guard)
	if r.Delay(1) != 100*time.Millisecond {
		t.Fatalf("expected 100ms for attempt 1, got %v", r.Delay(1))
	}
	if r.Delay(3) != 300*time.Millisecond {
		t.Fatalf("expected 300ms for attempt 3, got %v", r.Delay(3))
	}
}

func TestExponentialRetryDelay(t *testing.T) {
	r := sdkhttp.NewExponentialRetry(5, 100*time.Millisecond)
	// attempt 1 -> 100ms +/-25%; attempt 3 -> 400ms +/-25%
	for i := 0; i < 100; i++ {
		if d := r.Delay(1); d < 75*time.Millisecond || d > 125*time.Millisecond {
			t.Fatalf("attempt 1: expected [75ms, 125ms], got %v", d)
		}
		if d := r.Delay(3); d < 300*time.Millisecond || d > 500*time.Millisecond {
			t.Fatalf("attempt 3: expected [300ms, 500ms], got %v", d)
		}
	}
}

func TestExponentialRetryDelayCap(t *testing.T) {
	r := sdkhttp.NewExponentialRetry(20, 100*time.Millisecond)
	for i := 0; i < 100; i++ {
		if d := r.Delay(15); d > 30*time.Second {
			t.Fatalf("delay must be capped at 30s, got %v", d)
		}
	}
}

func TestRetryOnNetworkError(t *testing.T) {
	r := sdkhttp.NewLinearRetry(3, 10*time.Millisecond)
	if !r.ShouldRetry(1, nil, fmt.Errorf("connection reset")) {
		t.Fatal("should retry on network error (nil response)")
	}
}

func TestExponentialRetryDelaySubNsNoPanic(t *testing.T) {
	// initial=1ns → d/2==0 for attempt 0; guard must prevent rand.Int panic.
	r := sdkhttp.NewExponentialRetry(3, time.Nanosecond)
	d := r.Delay(1) // must not panic
	if d < 0 {
		t.Fatalf("Delay must not be negative, got %v", d)
	}
}

func TestExponentialRetryDelayOverflowClamp(t *testing.T) {
	// attempt=63 would overflow int64 shift without the clamp.
	// With clamp at 30, delay must be finite and positive.
	r := sdkhttp.NewExponentialRetry(100, 500*time.Millisecond)
	d := r.Delay(63) // must not overflow to 0 or negative
	if d <= 0 {
		t.Fatalf("Delay must be positive for large attempt, got %v", d)
	}
}

func TestRetryableStatusCodes(t *testing.T) {
	retryable := []int{500, 502, 503, 504}
	notRetryable := []int{400, 401, 403, 404, 408, 422, 425, 429, 200, 201}

	r := sdkhttp.NewLinearRetry(5, time.Millisecond)
	for _, code := range retryable {
		if !r.ShouldRetry(1, &http.Response{StatusCode: code}, nil) {
			t.Errorf("expected %d to be retryable", code)
		}
	}
	for _, code := range notRetryable {
		if r.ShouldRetry(1, &http.Response{StatusCode: code}, nil) {
			t.Errorf("expected %d to not be retryable", code)
		}
	}
}

// TestHTTPDefaultConstantsLocked pins the exported http/ retry constants to their
// documented values. It does NOT verify accelbyte.go's unexported defaults (import
// cycles prevent cross-package access); that sync remains convention-only. If you
// change DefaultMaxAttempts or DefaultInitialDelay here, update accelbyte.go too.
func TestHTTPDefaultConstantsLocked(t *testing.T) {
	const wantMaxAttempts = 3
	const wantInitialDelay = 1000 * time.Millisecond

	if sdkhttp.DefaultMaxAttempts != wantMaxAttempts {
		t.Errorf("DefaultMaxAttempts = %d, want %d — update accelbyte.go defaultRetryMaxAttempts too",
			sdkhttp.DefaultMaxAttempts, wantMaxAttempts)
	}
	if sdkhttp.DefaultInitialDelay != wantInitialDelay {
		t.Errorf("DefaultInitialDelay = %v, want %v — update accelbyte.go defaultRetryInitialDelay too",
			sdkhttp.DefaultInitialDelay, wantInitialDelay)
	}
}
