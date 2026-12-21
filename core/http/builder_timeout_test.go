// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http_test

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
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

const builderTick = 150 * time.Millisecond

func builderRetry(maxRetries int) accelbyte.Option {
	return accelbyte.WithRetrySettings(accelbyte.RetrySettings{
		MaxAttempts: maxRetries, BaseDelay: 5 * time.Millisecond, MaxDelay: 5 * time.Millisecond,
	})
}

func builderAccelErr(t *testing.T, err error) *accelbyte.Error {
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

// The builder path honours the instance HttpTimeout (it sends through HTTPClient directly).
func TestBuilder_InstanceTimeout_SlowServerIsTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(builderTick), builderRetry(0))

	start := time.Now()
	_, err := sdkhttp.Get(client, "/slow").Execute(context.Background())
	elapsed := time.Since(start)

	ae := builderAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("Kind = %v, want ErrorKindTimeout", ae.Kind)
	}
	if elapsed < builderTick || elapsed > 5*builderTick {
		t.Fatalf("elapsed = %v, want about %v", elapsed, builderTick)
	}
}

// Each builder attempt gets the full instance timeout.
func TestBuilder_InstanceTimeout_PerAttemptWithRetry(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(builderTick), builderRetry(2))

	start := time.Now()
	_, err := sdkhttp.Get(client, "/slow").Execute(context.Background())
	elapsed := time.Since(start)

	ae := builderAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("Kind = %v, want ErrorKindTimeout", ae.Kind)
	}
	if n := atomic.LoadInt32(&hits); n != 3 {
		t.Fatalf("attempts = %d, want 3", n)
	}
	if elapsed < 3*builderTick {
		t.Fatalf("elapsed = %v, want >= %v", elapsed, 3*builderTick)
	}
}

// A caller cancel on the builder path stays Cancelled.
func TestBuilder_CallerCancelIsCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(10*time.Second), builderRetry(0))

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(builderTick, cancel)
	_, err := sdkhttp.Get(client, "/slow").Execute(ctx)

	ae := builderAccelErr(t, err)
	if ae.Kind != accelbyte.ErrorKindCancelled {
		t.Fatalf("Kind = %v, want ErrorKindCancelled", ae.Kind)
	}
}

// The attempt context must stay alive until the caller closes the body of a success response.
func TestBuilder_InstanceTimeout_SuccessBodyReadableAfterExecute(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	client := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpTimeout(5*time.Second), builderRetry(0))

	resp, err := sdkhttp.Get(client, "/fast").Execute(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if string(body) != "ok" {
		t.Fatalf("body = %q, want \"ok\"", body)
	}
}
