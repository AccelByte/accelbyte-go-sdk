// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package config_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/config"
)

func TestHttpRetryMaxZeroDisablesRetryFromSettings(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","http_retry_max":0}`)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	l, err := load(t, cwd, home, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := l.NewClient(accelbyte.WithBaseURL(srv.URL))
	_, _ = c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/", Auth: accelbyte.AuthNone})
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("http_retry_max=0: %d requests, want 1", n)
	}
}
