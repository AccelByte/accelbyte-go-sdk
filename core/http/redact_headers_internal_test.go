// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http

import (
	"net/http"
	"testing"
)

func TestRedactHeadersAuthorizationIsBearerMasked(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer real-secret-token")
	h.Set("Set-Cookie", "session=secret123")
	h.Set("X-Other", "visible")

	got := redactHeaders(h)

	if v := got.Get("Authorization"); v != "Bearer ***" {
		t.Fatalf("Authorization = %q, want %q", v, "Bearer ***")
	}
	if v := got.Get("Set-Cookie"); v != "***" {
		t.Fatalf("Set-Cookie = %q, want %q", v, "***")
	}
	if v := got.Get("X-Other"); v != "visible" {
		t.Fatalf("X-Other = %q, want %q", v, "visible")
	}
	// The input must not be mutated (shallow clone).
	if v := h.Get("Authorization"); v != "Bearer real-secret-token" {
		t.Fatalf("input mutated: Authorization = %q", v)
	}
}
