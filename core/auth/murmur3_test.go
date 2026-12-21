// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"fmt"
	"testing"
)

func TestMurmur3Vectors(t *testing.T) {
	for _, v := range loadFixtures(t).Murmur3Vectors {
		h1, h2 := murmur3Sum128([]byte(v.Input))
		if got := fmt.Sprintf("%016x", h1); got != v.H1 {
			t.Errorf("input %q: h1 = %s, want %s", v.Input, got, v.H1)
		}
		if got := fmt.Sprintf("%016x", h2); got != v.H2 {
			t.Errorf("input %q: h2 = %s, want %s", v.Input, got, v.H2)
		}
	}
}
