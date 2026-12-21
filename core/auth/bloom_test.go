// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import "testing"

func TestBloomVectors(t *testing.T) {
	for _, v := range loadFixtures(t).BloomVectors {
		t.Run(v.Name, func(t *testing.T) {
			f, err := NewBloomFilter(v.M, v.K, v.Bits)
			if err != nil {
				t.Fatalf("NewBloomFilter: %v", err)
			}
			for _, tok := range v.InsertedTokens {
				if !f.MightContain(tok) {
					t.Errorf("inserted token %.40q not found", tok)
				}
			}
			for _, p := range v.Probes {
				if got := f.MightContain(p.Token); got != p.Expected {
					t.Errorf("probe %.40q = %v, want %v", p.Token, got, p.Expected)
				}
			}
		})
	}
}

func TestBloomRejectsBadParameters(t *testing.T) {
	for _, v := range loadFixtures(t).BloomInvalid {
		t.Run(v.Name, func(t *testing.T) {
			if f, err := NewBloomFilter(v.M, v.K, v.Bits); err == nil {
				t.Fatalf("expected rejection (%s), got filter %+v", v.Reason, f)
			}
		})
	}
	if _, err := NewBloomFilter(nil, 13, nil); err == nil {
		t.Error("empty bits accepted")
	}
}
