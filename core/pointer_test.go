// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

func TestPtrReturnsPointerToCopy(t *testing.T) {
	s := "abc"
	p := accelbyte.Ptr(s)
	if p == nil || *p != "abc" {
		t.Fatalf("Ptr(string) = %v, want pointer to abc", p)
	}
	s = "changed"
	if *p != "abc" {
		t.Fatalf("Ptr must copy its argument, got %q after the source changed", *p)
	}
}

func TestPtrWorksForOtherTypes(t *testing.T) {
	if p := accelbyte.Ptr(int64(20)); p == nil || *p != 20 {
		t.Fatalf("Ptr(int64) = %v", p)
	}
	if p := accelbyte.Ptr(true); p == nil || !*p {
		t.Fatalf("Ptr(bool) = %v", p)
	}
	if a, b := accelbyte.Ptr(1), accelbyte.Ptr(1); a == b {
		t.Fatal("each call must return a new pointer")
	}
}
