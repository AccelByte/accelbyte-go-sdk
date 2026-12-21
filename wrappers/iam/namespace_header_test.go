// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// nsServer answers the token grant with a token for tokenNS and records the Namespace
// header of every request to /probe.
type nsServer struct {
	mu      sync.Mutex
	tokenNS string
	probes  []string
}

func (s *nsServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/iam/v3/oauth/token", "/iam/v4/oauth/token":
		s.mu.Lock()
		ns := s.tokenNS
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at","token_type":"Bearer","expires_in":3600,"refresh_token":"rt","refresh_expires_in":7200,"scope":"commerce","namespace":"` + ns + `","user_id":"u1","permissions":[]}`))
	case "/probe":
		s.mu.Lock()
		s.probes = append(s.probes, r.Header.Get("Namespace"))
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *nsServer) probe(t *testing.T, c *accelbyte.Client) string {
	t.Helper()
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/probe", Auth: accelbyte.AuthNone}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.probes[len(s.probes)-1]
}

func TestNamespaceHeaderFollowsLoginAndLogout(t *testing.T) {
	s := &nsServer{tokenNS: "other-ns"}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithNamespace("cfg-ns"), accelbyte.WithClientID("cid"), accelbyte.WithClientSecret("sec"))
	w := New(c, WithJWTValidation(false))

	if got := s.probe(t, c); got != "cfg-ns" {
		t.Fatalf("before login Namespace = %q, want cfg-ns", got)
	}
	if _, err := w.OAuth2().LoginClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.probe(t, c); got != "other-ns" {
		t.Fatalf("after login Namespace = %q, want other-ns", got)
	}
	if err := w.OAuth2().Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.probe(t, c); got != "cfg-ns" {
		t.Fatalf("after logout Namespace = %q, want cfg-ns", got)
	}
}

func TestNamespaceHeaderEmptyTokenNamespaceKeepsCurrent(t *testing.T) {
	s := &nsServer{tokenNS: ""}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c := accelbyte.NewClient(accelbyte.WithBaseURL(srv.URL), accelbyte.WithNamespace("cfg-ns"), accelbyte.WithClientID("cid"), accelbyte.WithClientSecret("sec"))
	w := New(c, WithJWTValidation(false))
	if _, err := w.OAuth2().LoginClient(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.probe(t, c); got != "cfg-ns" {
		t.Fatalf("empty token namespace must not replace the value, got %q", got)
	}
}
