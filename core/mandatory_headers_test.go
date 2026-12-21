// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

var (
	traceIDRe = regexp.MustCompile(`^Root=1-[0-9a-f]{8}-[0-9a-f]{24}$`)
	uuidV4Re  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
)

// headerRecorder records the headers of every request it serves.
type headerRecorder struct {
	mu   sync.Mutex
	seen []http.Header
}

func (h *headerRecorder) handler(failFirst int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.seen = append(h.seen, r.Header.Clone())
		n := len(h.seen)
		h.mu.Unlock()
		if n <= failFirst {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

func (h *headerRecorder) last() http.Header {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen[len(h.seen)-1]
}

func get(t *testing.T, c *accelbyte.Client, hdr map[string]string) {
	t.Helper()
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/x", Auth: accelbyte.AuthNone, Headers: hdr}); err != nil {
		t.Fatal(err)
	}
}

func TestMandatoryHeaders_Format(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	get(t, c, nil)
	h := rec.last()
	if !traceIDRe.MatchString(h.Get("X-Amzn-Trace-Id")) {
		t.Fatalf("trace id %q", h.Get("X-Amzn-Trace-Id"))
	}
	if !uuidV4Re.MatchString(h.Get("x-flight-id")) {
		t.Fatalf("flight id %q", h.Get("x-flight-id"))
	}
	if accelbyte.NewTraceID("") == accelbyte.NewTraceID("") {
		t.Fatal("trace ids must differ")
	}
}

func TestMandatoryHeaders_SameTraceIDAcrossRetries(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(2))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 3, BaseDelay: 1}))
	get(t, c, nil)
	if len(rec.seen) != 3 {
		t.Fatalf("attempts = %d, want 3", len(rec.seen))
	}
	id := rec.seen[0].Get("X-Amzn-Trace-Id")
	if id == "" || rec.seen[1].Get("X-Amzn-Trace-Id") != id || rec.seen[2].Get("X-Amzn-Trace-Id") != id {
		t.Fatalf("retries must share the trace id: %v", rec.seen)
	}
	get(t, c, nil)
	if rec.last().Get("X-Amzn-Trace-Id") == id {
		t.Fatal("a new Dispatch must get a new trace id")
	}
}

func TestMandatoryHeaders_CallerHeadersPreserved(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	get(t, c, map[string]string{"X-Amzn-Trace-Id": "Root=1-aaaaaaaa-bbbbbbbbbbbbbbbbbbbbbbbb", "x-flight-id": "mine"})
	h := rec.last()
	if h.Get("X-Amzn-Trace-Id") != "Root=1-aaaaaaaa-bbbbbbbbbbbbbbbbbbbbbbbb" || h.Get("x-flight-id") != "mine" {
		t.Fatalf("caller headers overwritten: %v", h)
	}
}

func TestMandatoryHeaders_TraceDisabledAndVersion(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	get(t, accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithTraceIDEnabled(false)), nil)
	if v := rec.last().Get("X-Amzn-Trace-Id"); v != "" {
		t.Fatalf("trace disabled but sent %q", v)
	}
	get(t, accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithTraceIDVersion("2")), nil)
	if v := rec.last().Get("X-Amzn-Trace-Id"); !regexp.MustCompile(`^Root=2-[0-9a-f]{8}-[0-9a-f]{24}$`).MatchString(v) {
		t.Fatalf("version not applied: %q", v)
	}
}

func TestMandatoryHeaders_FlightIDStableAndSettable(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	get(t, c, nil)
	first := rec.last().Get("x-flight-id")
	get(t, c, nil)
	if first == "" || rec.last().Get("x-flight-id") != first || c.FlightID() != first {
		t.Fatal("flight id must be stable per client")
	}
	other := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL))
	if other.FlightID() == first {
		t.Fatal("flight id must differ per client")
	}
	c.SetFlightID("new-flight")
	get(t, c, nil)
	if rec.last().Get("x-flight-id") != "new-flight" || c.FlightID() != "new-flight" {
		t.Fatal("SetFlightID not visible on next request")
	}
	c.SetFlightID("")
	get(t, c, nil)
	if v := rec.last().Get("x-flight-id"); v != "" {
		t.Fatalf("empty flight id must not be sent, got %q", v)
	}
	if accelbyte.NewClient(accelbyte.WithFlightID("given")).FlightID() != "given" {
		t.Fatal("WithFlightID ignored")
	}
}

func TestMandatoryHeaders_FlightIDConcurrent(t *testing.T) {
	c := accelbyte.NewClient()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); c.SetFlightID("a") }()
		go func() { defer wg.Done(); _ = c.FlightID() }()
	}
	wg.Wait()
}

func TestMandatoryHeaders_NamespaceConfigured(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithNamespace("cfg-ns"))
	get(t, c, nil)
	if v := rec.last().Get("Namespace"); v != "cfg-ns" {
		t.Fatalf("Namespace header = %q, want cfg-ns", v)
	}
	if _, ok := rec.last()["Namespace"]; !ok {
		t.Fatalf("header name must be exactly Namespace: %v", rec.last())
	}
}

func TestMandatoryHeaders_NamespaceCallerWins(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithNamespace("cfg-ns"))
	get(t, c, map[string]string{"namespace": "mine"})
	if v := rec.last().Get("Namespace"); v != "mine" {
		t.Fatalf("caller Namespace overwritten: %q", v)
	}
	if n := len(rec.last().Values("Namespace")); n != 1 {
		t.Fatalf("Namespace sent %d times", n)
	}
}

func TestMandatoryHeaders_NamespaceEmptyNotSent(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	get(t, accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL)), nil)
	if v := rec.last().Get("Namespace"); v != "" {
		t.Fatalf("empty namespace must not be sent, got %q", v)
	}
}

func TestMandatoryHeaders_NamespaceSettableAndReverts(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithNamespace("cfg-ns"))
	c.SetNamespaceHeader("other-ns")
	get(t, c, nil)
	if v := rec.last().Get("Namespace"); v != "other-ns" || c.NamespaceHeader() != "other-ns" {
		t.Fatalf("SetNamespaceHeader not visible on next request: %q", v)
	}
	c.SetNamespaceHeader("")
	get(t, c, nil)
	if v := rec.last().Get("Namespace"); v != "cfg-ns" {
		t.Fatalf("empty set must revert to configured, got %q", v)
	}
}

func TestMandatoryHeaders_NamespaceConcurrent(t *testing.T) {
	c := accelbyte.NewClient(accelbyte.WithNamespace("cfg-ns"))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); c.SetNamespaceHeader("a") }()
		go func() { defer wg.Done(); _ = c.NamespaceHeader() }()
	}
	wg.Wait()
}

func TestMandatoryHeaders_PreSendHookCanOverride(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(0))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithPreSendHook(func(r *http.Request) {
		r.Header.Set("X-Amzn-Trace-Id", "hooked")
		r.Header.Del("x-flight-id")
	}))
	get(t, c, nil)
	h := rec.last()
	if h.Get("X-Amzn-Trace-Id") != "hooked" || h.Get("x-flight-id") != "" {
		t.Fatalf("hook override lost: %v", h)
	}
}

func TestMandatoryHeaders_Builder(t *testing.T) {
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec.handler(1))
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 2, BaseDelay: 1}))
	resp, err := sdkhttp.Get(c, "/x").Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(rec.seen) != 2 {
		t.Fatalf("attempts = %d", len(rec.seen))
	}
	id := rec.seen[0].Get("X-Amzn-Trace-Id")
	if !traceIDRe.MatchString(id) || rec.seen[1].Get("X-Amzn-Trace-Id") != id {
		t.Fatalf("builder trace ids: %v", rec.seen)
	}
	if rec.seen[0].Get("x-flight-id") != c.FlightID() {
		t.Fatal("builder flight id")
	}
	resp, err = sdkhttp.Get(c, "/x").WithHeader("x-flight-id", "mine").Execute(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if rec.last().Get("x-flight-id") != "mine" {
		t.Fatal("builder overwrote caller flight id")
	}
}
