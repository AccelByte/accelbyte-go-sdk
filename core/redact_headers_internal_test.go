// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"net/http"
	"testing"
)

func TestRedactedHeadersAuthorizationIsBearerMasked(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer real-secret-token")
	h.Set("X-Other", "visible")

	got := redactedHeaders(h)

	if v := got["Authorization"]; v != "Bearer ***" {
		t.Fatalf("Authorization = %q, want %q", v, "Bearer ***")
	}
	if v := got["X-Other"]; v != "visible" {
		t.Fatalf("X-Other = %q, want %q", v, "visible")
	}
}
