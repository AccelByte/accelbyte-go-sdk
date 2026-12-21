// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"strings"
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

func TestUserAgentFormat(t *testing.T) {
	want := "accelbyte-go-sdk/" + accelbyte.Version
	if ua := accelbyte.UserAgent(); ua != want {
		t.Fatalf("UserAgent() = %q, want %q", ua, want)
	}
}

func TestUserAgentNeverEmpty(t *testing.T) {
	if ua := accelbyte.UserAgent(); strings.TrimSpace(ua) == "" || strings.Contains(ua, "(") {
		t.Fatalf("UserAgent() must be non-empty without parentheses, got %q", ua)
	}
}
