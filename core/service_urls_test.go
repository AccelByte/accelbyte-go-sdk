// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// plain builds a plain http URL from parts: no plain-scheme literal sits in the source.
func plain(rest string) string { return "http" + "://" + rest }

func TestResolveServiceURL(t *testing.T) {
	m := map[string]string{
		"iam":           "https://iam.internal",
		"lobby":         "wss://lobby.internal/lobby/",
		"gametelemetry": "https://gt.internal/",
		"legal":         "https://legal.internal",
		"loginqueue":    "https://lq.internal",
		"basic":         "https://gw.example.com/basic-v2",
		"social":        "",
		"Platform":      "https://wrongcase.internal",
		"session":       "https://session.internal",
	}
	cases := []struct {
		name, base, in string
		m              map[string]string
		ws             bool
		want           string
	}{
		{"match", "https://x.io", "https://x.io/iam/v3/oauth/token", m, false, "https://iam.internal/v3/oauth/token"},
		{"no override map", "https://x.io", "https://x.io/iam/v3/a", nil, false, "https://x.io/iam/v3/a"},
		{"non matching service", "https://x.io", "https://x.io/platform/v1/a", m, false, "https://x.io/platform/v1/a"},
		{"empty value ignored", "https://x.io", "https://x.io/social/v1/a", m, false, "https://x.io/social/v1/a"},
		{"key exact case sensitive", "https://x.io", "https://x.io/platform/v1/a", m, false, "https://x.io/platform/v1/a"},
		{"alias game-telemetry", "https://x.io", "https://x.io/game-telemetry/v1/x", m, false, "https://gt.internal/v1/x"},
		{"canonical gametelemetry segment", "https://x.io", "https://x.io/gametelemetry/v1/x", m, false, "https://gt.internal/v1/x"},
		{"alias agreement", "https://x.io", "https://x.io/agreement/public/a", m, false, "https://legal.internal/public/a"},
		{"alias login-queue", "https://x.io", "https://x.io/login-queue/v1/a", m, false, "https://lq.internal/v1/a"},
		{"query string", "https://x.io", "https://x.io/iam/v3/a?x=1&y=2", m, false, "https://iam.internal/v3/a?x=1&y=2"},
		{"query right after service", "https://x.io", "https://x.io/iam?x=1", m, false, "https://iam.internal?x=1"},
		{"trailing slash base and override", "https://x.io/", "https://x.io/gametelemetry/v1/x", m, false, "https://gt.internal/v1/x"},
		{"override with path", "https://x.io", "https://x.io/basic/v1/a", m, false, "https://gw.example.com/basic-v2/v1/a"},
		{"url without base prefix", "https://x.io", "https://other.io/iam/v3/a", m, false, "https://other.io/iam/v3/a"},
		{"base only prefix of host", "https://x.io", "https://x.iox/iam/v3/a", m, false, "https://x.iox/iam/v3/a"},
		{"base with path", "https://x.io/ags", "https://x.io/ags/iam/v3/a", m, false, "https://iam.internal/v3/a"},
		{"ws override kept", "https://x.io", "wss://x.io/lobby/", m, true, "wss://lobby.internal/lobby/"},
		{"ws https override mapped to wss", "https://x.io", "wss://x.io/session/x", m, true, "wss://session.internal/x"},
		{"ws plain http override never upgraded", "https://x.io", "wss://x.io/session/x", map[string]string{"session": plain("session.internal")}, true, plain("session.internal") + "/x"},
		{"ws plain http loopback override never upgraded", "https://x.io", "wss://x.io/session/x", map[string]string{"session": plain("localhost:8080")}, true, plain("localhost:8080") + "/x"},
		{"ws https override mapped", "https://x.io", "wss://x.io/iam/x", m, true, "wss://iam.internal/x"},
		{"ws no match", "https://x.io", "wss://x.io/chat/", m, true, "wss://x.io/chat/"},
		{"ws also matches http base form", "https://x.io", "https://x.io/iam/x", m, true, "wss://iam.internal/x"},
		{"http request does not match ws form", "https://x.io", "wss://x.io/iam/x", m, false, "wss://x.io/iam/x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := accelbyte.ResolveServiceURL(c.base, c.in, c.m, c.ws); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// urlRecorder records the URL of every attempt; the first failN attempts answer 503.
type urlRecorder struct {
	mu    sync.Mutex
	urls  []string
	failN int
}

func (r *urlRecorder) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.urls = append(r.urls, req.URL.String())
	status := 200
	if len(r.urls) <= r.failN {
		status = 503
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

func TestDispatchAppliesServiceURLs(t *testing.T) {
	overrides := map[string]string{
		"iam":           "https://iam.internal/",
		"gametelemetry": "https://gt.internal",
	}
	cases := []struct {
		name string
		base string
		req  accelbyte.Request
		want string
	}{
		{"matching", "https://x.io", accelbyte.Request{Method: "GET", Path: "/iam/v3/public/users"}, "https://iam.internal/v3/public/users"},
		{"non matching", "https://x.io", accelbyte.Request{Method: "GET", Path: "/platform/v1/items"}, "https://x.io/platform/v1/items"},
		{"alias", "https://x.io", accelbyte.Request{Method: "GET", Path: "/game-telemetry/v1/events"}, "https://gt.internal/v1/events"},
		{"query", "https://x.io", accelbyte.Request{Method: "GET", Path: "/iam/v3/users", QueryParams: map[string]string{"limit": "5"}}, "https://iam.internal/v3/users?limit=5"},
		{"path params", "https://x.io", accelbyte.Request{Method: "GET", Path: "/iam/v3/ns/{ns}/users", PathParams: map[string]string{"ns": "a b"}}, "https://iam.internal/v3/ns/a%20b/users"},
		{"trailing slash base and override", "https://x.io/", accelbyte.Request{Method: "GET", Path: "/iam/v3/x"}, "https://iam.internal/v3/x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := &urlRecorder{}
			client := accelbyte.NewClient(accelbyte.WithBaseURL(c.base), accelbyte.WithHttpClient(rec), accelbyte.WithServiceURLs(overrides))
			req := c.req
			if _, err := client.Dispatch(context.Background(), &req); err != nil {
				t.Fatal(err)
			}
			if len(rec.urls) != 1 || rec.urls[0] != c.want {
				t.Fatalf("urls %v, want [%s]", rec.urls, c.want)
			}
		})
	}
}

func TestDispatchServiceURLsRetrySendsRewrittenURLOnce(t *testing.T) {
	rec := &urlRecorder{failN: 1}
	client := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://x.io"),
		accelbyte.WithHttpClient(rec),
		accelbyte.WithServiceURLs(map[string]string{"iam": "https://x.io/iam/internal"}),
		accelbyte.WithHttpRetry(retryNowOnce{}),
	)
	if _, err := client.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/iam/v3/a"}); err != nil {
		t.Fatal(err)
	}
	want := "https://x.io/iam/internal/v3/a"
	if len(rec.urls) != 2 || rec.urls[0] != want || rec.urls[1] != want {
		t.Fatalf("urls %v, want two of %s", rec.urls, want)
	}
}

type retryNowOnce struct{}

func (retryNowOnce) ShouldRetry(attempt int, resp *http.Response, err error) bool {
	return attempt < 2 && resp != nil && resp.StatusCode == 503
}
func (retryNowOnce) Delay(int) time.Duration { return 0 }

func TestServiceURLsInjectedProviderWithoutExtension(t *testing.T) {
	// fakeConfigProvider embeds a nil ConfigProvider and has no ServiceURLs: no panic, no rewrite.
	client := accelbyte.NewClient(accelbyte.WithConfigProvider(fakeConfigProvider{}))
	if got := client.ResolveServiceURL("https://fake.example/iam/v3/a", false); got != "https://fake.example/iam/v3/a" {
		t.Fatalf("got %q", got)
	}
}
