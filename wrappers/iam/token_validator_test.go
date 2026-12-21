// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
)

// tvHTTP is a fake HttpClient answering by request path with recorded bodies.
type tvHTTP struct {
	mu     sync.Mutex
	status map[string]int
	body   map[string]string
	errs   map[string]error
	seen   []*http.Request
}

func (f *tvHTTP) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, req)
	if err := f.errs[req.URL.Path]; err != nil {
		return nil, err
	}
	code, ok := f.status[req.URL.Path]
	if !ok {
		code = 200
	}
	b, found := f.body[req.URL.Path]
	if !found {
		code, b = 404, `{"error":"not found"}`
	}
	return &http.Response{
		StatusCode: code,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(b)),
		Request:    req,
	}, nil
}

func (f *tvHTTP) last(path string) *http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.seen) - 1; i >= 0; i-- {
		if f.seen[i].URL.Path == path {
			return f.seen[i]
		}
	}
	return nil
}

type noRetryPolicy struct{}

func (noRetryPolicy) ShouldRetry(int, *http.Response, error) bool { return false }
func (noRetryPolicy) Delay(int) time.Duration                     { return 0 }

// tvCall is an apiCaller without lazy login.
func tvCall(c *accelbyte.Client) *apiCaller { return &apiCaller{sdk: c} }

func tvClient(t *testing.T, f *tvHTTP, login bool) *accelbyte.Client {
	t.Helper()
	c := accelbyte.NewClient(accelbyte.WithBaseURL("https://iam.test"), accelbyte.WithHttpClient(f),
		accelbyte.WithClientID("cid"), accelbyte.WithClientSecret("sec"), accelbyte.WithHttpRetry(noRetryPolicy{}))
	if login {
		if err := c.Credentials().StoreToken(&accelbyte.TokenData{AccessToken: "admin-at", ExpiresIn: 3600, IssuedAt: time.Now(), TokenType: "Bearer"}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestRevocationProviderParsesUint64Bits(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/oauth/revocationlist": `{"revoked_tokens":{"m":1024,"k":7,"bits":[18446744073709551615,9007199254740993,0,1]},` +
			`"revoked_users":[{"id":"u1","revoked_at":"2026-12-01T10:00:00Z"},{"id":"u2","revoked_at":1764583200}]}`,
	}}
	p := &revocationProvider{c: tvCall(tvClient(t, f, false))}
	rl, err := p.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []uint64{18446744073709551615, 9007199254740993, 0, 1}
	if len(rl.Filter.Bits) != len(want) {
		t.Fatalf("bits: %v", rl.Filter.Bits)
	}
	for i, w := range want {
		if rl.Filter.Bits[i] != w {
			t.Fatalf("bits[%d] = %d, want %d", i, rl.Filter.Bits[i], w)
		}
	}
	if rl.Filter.M == nil || *rl.Filter.M != 1024 || rl.Filter.K != 7 {
		t.Fatalf("m/k: %+v", rl.Filter)
	}
	wantAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Unix()
	if len(rl.RevokedUsers) != 2 || rl.RevokedUsers[0].ID != "u1" || rl.RevokedUsers[0].RevokedAt != wantAt || rl.RevokedUsers[1].RevokedAt != 1764583200 {
		t.Fatalf("users: %+v", rl.RevokedUsers)
	}
	req := f.last("/iam/v3/oauth/revocationlist")
	if !strings.HasPrefix(req.Header.Get("Authorization"), "Basic ") {
		t.Fatalf("revocation list must use client credentials, got %q", req.Header.Get("Authorization"))
	}
}

func TestRevocationProviderMOmitted(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/oauth/revocationlist": `{"revoked_tokens":{"k":7,"bits":[1]},"revoked_users":[]}`,
	}}
	rl, err := (&revocationProvider{c: tvCall(tvClient(t, f, false))}).Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rl.Filter.M != nil {
		t.Fatalf("m must stay nil when absent, got %d", *rl.Filter.M)
	}
}

func TestRoleProviderWildcardUsesGetRole(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/admin/roles/r1": `{"roleId":"r1","roleName":"x","permissions":[{"resource":"ADMIN:NAMESPACE:{namespace}:USER","action":3},{"resource":"NAMESPACE:*","action":1}]}`,
	}}
	p := &rolePermissionProvider{c: tvCall(tvClient(t, f, true))}
	perms, err := p.GetRole(context.Background(), "r1")
	if err != nil {
		t.Fatal(err)
	}
	if len(perms) != 2 || perms[0] != (auth.Permission{Resource: "ADMIN:NAMESPACE:{namespace}:USER", Action: 3}) || perms[1].Action != 1 {
		t.Fatalf("perms: %+v", perms)
	}
	if got := f.last("/iam/v3/admin/roles/r1").Header.Get("Authorization"); got != "Bearer admin-at" {
		t.Fatalf("auth: %q", got)
	}
}

func TestRoleOverrideProvider(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/admin/namespaces/game1/roleoverride/r2/permissions": `{"permissions":[{"resource":"ADMIN:NAMESPACE:{namespace}:USER","action":2}]}`,
	}}
	p := &rolePermissionProvider{c: tvCall(tvClient(t, f, true))}
	perms, err := p.GetRoleOverride(context.Background(), "game1", "r2")
	if err != nil {
		t.Fatal(err)
	}
	if len(perms) != 1 || perms[0].Action != 2 {
		t.Fatalf("perms: %+v", perms)
	}
}

func TestNamespaceContextProvider(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/basic/v1/admin/namespaces/game1/context": `{"namespace":"game1","type":"Game","publisherNamespace":"pub","studioNamespace":"studio"}`,
	}}
	p := &namespaceContextProvider{c: tvCall(tvClient(t, f, true))}
	nc, err := p.Get(context.Background(), "game1")
	if err != nil {
		t.Fatal(err)
	}
	if nc.Namespace != "game1" || nc.Type != "Game" || nc.PublisherNamespace != "pub" || nc.StudioNamespace != "studio" {
		t.Fatalf("ctx: %+v", nc)
	}
}

func TestAdditionalHeadersForwarded(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/oauth/revocationlist":                           `{"revoked_tokens":{"k":1,"bits":[]},"revoked_users":[]}`,
		"/iam/v3/admin/roles/r1":                                 `{"permissions":[]}`,
		"/iam/v3/admin/namespaces/n/roleoverride/r1/permissions": `{"permissions":[]}`,
		"/basic/v1/admin/namespaces/n/context":                   `{"namespace":"n","type":"game"}`,
	}}
	c := tvClient(t, f, true)
	ctx := auth.WithAdditionalHeaders(context.Background(), http.Header{"X-Trace": []string{"abc"}, "Cf-Access": []string{"v1", "v2"}})
	if _, err := (&revocationProvider{c: tvCall(c)}).Get(ctx); err != nil {
		t.Fatal(err)
	}
	rp := &rolePermissionProvider{c: tvCall(c)}
	if _, err := rp.GetRole(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := rp.GetRoleOverride(ctx, "n", "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := (&namespaceContextProvider{c: tvCall(c)}).Get(ctx, "n"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/iam/v3/oauth/revocationlist", "/iam/v3/admin/roles/r1", "/iam/v3/admin/namespaces/n/roleoverride/r1/permissions", "/basic/v1/admin/namespaces/n/context"} {
		r := f.last(p)
		if r == nil || r.Header.Get("X-Trace") != "abc" || r.Header.Get("Cf-Access") != "v1, v2" {
			t.Fatalf("%s headers not forwarded: %v", p, r)
		}
	}
}

func TestProviderErrorStatusIsError(t *testing.T) {
	f := &tvHTTP{
		status: map[string]int{"/iam/v3/oauth/revocationlist": 401, "/iam/v3/admin/roles/r1": 403, "/basic/v1/admin/namespaces/n/context": 500},
		body: map[string]string{
			"/iam/v3/oauth/revocationlist":         `{"error":"x"}`,
			"/iam/v3/admin/roles/r1":               `{"error":"x"}`,
			"/basic/v1/admin/namespaces/n/context": `{"error":"x"}`,
		},
	}
	c := tvClient(t, f, true)
	if rl, err := (&revocationProvider{c: tvCall(c)}).Get(context.Background()); err == nil || rl != nil {
		t.Fatalf("revocation: %v %v", rl, err)
	}
	if p, err := (&rolePermissionProvider{c: tvCall(c)}).GetRole(context.Background(), "r1"); err == nil || p != nil {
		t.Fatalf("role: %v %v", p, err)
	}
	if nc, err := (&namespaceContextProvider{c: tvCall(c)}).Get(context.Background(), "n"); err == nil || nc != nil {
		t.Fatalf("ctx: %v %v", nc, err)
	}
}

func TestProviderWithoutAdminTokenFails(t *testing.T) {
	f := &tvHTTP{body: map[string]string{"/iam/v3/admin/roles/r1": `{"permissions":[]}`}}
	_, err := (&rolePermissionProvider{c: tvCall(tvClient(t, f, false))}).GetRole(context.Background(), "r1")
	if err == nil || !strings.Contains(err.Error(), "admin token") {
		t.Fatalf("want clear admin token error, got %v", err)
	}
	if f.last("/iam/v3/admin/roles/r1") != nil {
		t.Fatal("no request must be sent without a token")
	}
}

func TestNewIamTokenValidator(t *testing.T) {
	f := &tvHTTP{}
	v, err := NewIamTokenValidator(tvClient(t, f, true), auth.TokenValidatorOptions{})
	if err != nil || v == nil {
		t.Fatalf("%v %v", v, err)
	}
	if _, err := NewIamTokenValidator(nil, auth.TokenValidatorOptions{}); err == nil {
		t.Fatal("nil sdk must error")
	}
}
