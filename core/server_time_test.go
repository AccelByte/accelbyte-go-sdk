// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

type captureLogger struct {
	mu    sync.Mutex
	warns []string
}

func (l *captureLogger) Warn(m string, _ ...accelbyte.LogField) {
	l.mu.Lock()
	l.warns = append(l.warns, m)
	l.mu.Unlock()
}
func (l *captureLogger) Info(string, ...accelbyte.LogField)  {}
func (l *captureLogger) Debug(string, ...accelbyte.LogField) {}
func (l *captureLogger) Error(string, ...accelbyte.LogField) {}
func (l *captureLogger) Trace(string, ...accelbyte.LogField) {}

type noRetry struct{}

func (noRetry) ShouldRetry(int, *http.Response, error) bool { return false }
func (noRetry) Delay(int) time.Duration                     { return 0 }

func timeServer(t *testing.T, serverTime func() time.Time, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != accelbyte.ServerTimePath || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"currentTime":"` + serverTime().UTC().Format(time.RFC3339Nano) + `"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func near(d time.Duration) bool { return d < time.Second && d > -time.Second }

func TestServerTimeClockSyncAndDrift(t *testing.T) {
	var hits atomic.Int32
	skew := 2 * time.Hour
	srv := timeServer(t, func() time.Time { return time.Now().Add(skew) }, &hits)
	log := &captureLogger{}
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithLogger(log), accelbyte.WithHttpRetry(noRetry{}))
	clk := c.ServerTime()
	if clk.IsSynced() {
		t.Fatal("must not be synced before Sync")
	}
	if d := time.Since(clk.Now()); !near(d) {
		t.Fatalf("unsynced Now must be local time, off by %v", d)
	}
	if len(log.warns) != 1 || log.warns[0] != accelbyte.ServerTimeNotSyncedWarning {
		t.Fatalf("warns = %q", log.warns)
	}
	if !strings.Contains(log.warns[0], "telemetry timestamps and TOTP will be inaccurate") {
		t.Fatal("warning must name the affected features")
	}
	got, err := clk.Sync(context.Background())
	if err != nil || !clk.IsSynced() {
		t.Fatalf("Sync: %v synced=%v", err, clk.IsSynced())
	}
	if d := got.Sub(time.Now().Add(skew)); !near(d) {
		t.Fatalf("Sync result off by %v", d)
	}
	if d := clk.Now().Sub(time.Now().Add(skew)); !near(d) {
		t.Fatalf("synced Now must follow server time, off by %v", d)
	}
	if _, ok := clk.LastSyncedAt(); !ok {
		t.Fatal("LastSyncedAt must be set")
	}
}

func TestServerTimeClockSyncFailureRethrows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpRetry(noRetry{}))
	if _, err := c.ServerTime().Sync(context.Background()); err == nil {
		t.Fatal("Sync must return the failure")
	}
	if c.ServerTime().IsSynced() {
		t.Fatal("failed sync must not mark synced")
	}
}

func TestServerTimeAutoSyncAfterTokenGrant(t *testing.T) {
	var hits atomic.Int32
	srv := timeServer(t, time.Now, &hits)
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpRetry(noRetry{}))
	_ = c.Credentials().StoreToken(&accelbyte.TokenData{AccessToken: "t", ExpiresIn: 3600, IssuedAt: time.Now()})
	waitFor(t, c.ServerTime().IsSynced)
	if hits.Load() != 1 {
		t.Fatalf("auto sync after StoreToken: hits=%d", hits.Load())
	}
}

func TestServerTimeNoOpClockNeverSyncs(t *testing.T) {
	var hits atomic.Int32
	srv := timeServer(t, time.Now, &hits)
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithServerTimeClock(accelbyte.NoOpServerTimeClock{}))
	_ = c.Credentials().StoreToken(&accelbyte.TokenData{AccessToken: "t", ExpiresIn: 3600, IssuedAt: time.Now()})
	time.Sleep(100 * time.Millisecond)
	if hits.Load() != 0 || c.ServerTime().IsSynced() {
		t.Fatalf("no-op clock must not sync (hits=%d)", hits.Load())
	}
	if d := time.Since(c.ServerTime().Now()); !near(d) {
		t.Fatalf("no-op Now must be local, off by %v", d)
	}
}

func TestServerTimeResyncsAfterAnHour(t *testing.T) {
	var hits atomic.Int32
	srv := timeServer(t, time.Now, &hits)
	clk := accelbyte.NewDefaultServerTimeClock(accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithHttpRetry(noRetry{})), nil)
	now := time.Now()
	accelbyte.SetServerClockNowForTest(clk, func() time.Time { return now })
	if _, err := clk.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	clk.Now()
	if hits.Load() != 1 {
		t.Fatalf("fresh sync must not re-sync, hits=%d", hits.Load())
	}
	accelbyte.SetServerClockNowForTest(clk, func() time.Time { return now.Add(accelbyte.ServerTimeResyncInterval + time.Second) })
	clk.Now()
	waitFor(t, func() bool { return hits.Load() >= 2 })
	if hits.Load() != 2 {
		t.Fatalf("stale clock must re-sync once, hits=%d", hits.Load())
	}
}
