// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// timeoutTick is the instance HttpTimeout used by these tests.
const timeoutTick = 150 * time.Millisecond

// noRetrySettings makes every request a single attempt.
var noRetrySettings = accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 0})

// retrySettings allows maxRetries retries with a short fixed-ish delay.
func retrySettings(maxRetries int) accelbyte.Option {
	return accelbyte.WithRetrySettings(accelbyte.RetrySettings{
		MaxAttempts: maxRetries, BaseDelay: 5 * time.Millisecond, MaxDelay: 5 * time.Millisecond,
	})
}

// stallServer counts requests and holds each one until the client gives up on it.
func stallServer(t *testing.T, hits *int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			atomic.AddInt32(hits, 1)
		}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return srv
}

func slowGet() *accelbyte.Request {
	return &accelbyte.Request{Method: http.MethodGet, Path: "/slow", Auth: accelbyte.AuthNone}
}

func requireAccelErr(t *testing.T, err error) *accelbyte.Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("error not *accelbyte.Error: %T", err)
	}
	return ae
}

func TestDispatch_InstanceTimeout_SlowServerIsTimeout(t *testing.T) {
	srv := stallServer(t, nil)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(timeoutTick), noRetrySettings)

	start := time.Now()
	_, err := client.Dispatch(context.Background(), slowGet())
	elapsed := time.Since(start)

	ae := requireAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("Kind = %v, want ErrorKindTimeout", ae.Kind)
	}
	if elapsed < timeoutTick || elapsed > 5*timeoutTick {
		t.Fatalf("elapsed = %v, want about %v", elapsed, timeoutTick)
	}
}

// Each attempt gets the full instance timeout: 3 attempts take about 3 x timeout, not 1 x.
func TestDispatch_InstanceTimeout_PerAttemptWithRetry(t *testing.T) {
	var hits int32
	srv := stallServer(t, &hits)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(timeoutTick), retrySettings(2))

	start := time.Now()
	_, err := client.Dispatch(context.Background(), slowGet())
	elapsed := time.Since(start)

	ae := requireAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("Kind = %v, want ErrorKindTimeout", ae.Kind)
	}
	if n := atomic.LoadInt32(&hits); n != 3 {
		t.Fatalf("attempts = %d, want 3 (1 + 2 retries)", n)
	}
	if elapsed < 3*timeoutTick {
		t.Fatalf("elapsed = %v, want >= %v (each attempt gets the full timeout)", elapsed, 3*timeoutTick)
	}
}

// The earlier of the caller's deadline and the instance timeout wins.
func TestDispatch_CallerDeadlineEarlierThanInstanceTimeout(t *testing.T) {
	srv := stallServer(t, nil)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(10*time.Second), noRetrySettings)

	ctx, cancel := context.WithTimeout(context.Background(), timeoutTick)
	defer cancel()
	start := time.Now()
	_, err := client.Dispatch(ctx, slowGet())
	elapsed := time.Since(start)

	ae := requireAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("Kind = %v, want ErrorKindTimeout", ae.Kind)
	}
	if elapsed < timeoutTick || elapsed > 5*timeoutTick {
		t.Fatalf("elapsed = %v, want about %v", elapsed, timeoutTick)
	}
}

// The instance timeout wins when it is earlier than the caller's own deadline.
func TestDispatch_InstanceTimeoutEarlierThanCallerDeadline(t *testing.T) {
	srv := stallServer(t, nil)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(timeoutTick), noRetrySettings)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	_, err := client.Dispatch(ctx, slowGet())
	elapsed := time.Since(start)

	ae := requireAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("Kind = %v, want ErrorKindTimeout", ae.Kind)
	}
	if elapsed < timeoutTick || elapsed > 5*timeoutTick {
		t.Fatalf("elapsed = %v, want about %v", elapsed, timeoutTick)
	}
}

// A caller cancel stays Cancelled even when an instance timeout is configured.
func TestDispatch_CallerCancelWithInstanceTimeoutIsCancelled(t *testing.T) {
	srv := stallServer(t, nil)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(10*time.Second), noRetrySettings)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(timeoutTick, cancel)
	_, err := client.Dispatch(ctx, slowGet())

	ae := requireAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindCancelled {
		t.Fatalf("Kind = %v, want ErrorKindCancelled", ae.Kind)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error does not wrap context.Canceled: %v", err)
	}
}

// A stall while reading the body (headers already received) is also a Timeout.
func TestDispatch_InstanceTimeout_BodyStallIsTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(timeoutTick), noRetrySettings)

	_, err := client.Dispatch(context.Background(), slowGet())

	ae := requireAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("Kind = %v, want ErrorKindTimeout (cause: %v)", ae.Kind, ae.Cause)
	}
}

// A fast response with a generous instance timeout is unaffected.
func TestDispatch_InstanceTimeout_FastResponseOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(5*time.Second))

	resp, err := client.Dispatch(context.Background(), slowGet())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(resp.Body) != `{"ok":true}` {
		t.Fatalf("body = %q", resp.Body)
	}
}
