// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
)

// A 2048-bit signature is 256 bytes, so the last base64url character carries 4 spare bits.
// A lenient decoder accepts every spelling of those bits; revocation hashes the raw token
// text, so a re-spelled copy of a revoked token would dodge the bloom filter. Only the
// canonical spelling may validate.
func TestNonCanonicalSignatureRejected(t *testing.T) {
	f := loadFixtures(t)
	var tok *fxToken
	for i := range f.Tokens {
		if f.Tokens[i].Expected == "Ok" {
			tok = &f.Tokens[i]
			break
		}
	}
	if tok == nil {
		t.Fatal("no Ok fixture token")
	}
	parts := strings.Split(tok.JWT, ".")
	sig := parts[2]
	lenient := base64.RawURLEncoding // not Strict(): ignores spare bits
	want, err := lenient.DecodeString(sig)
	if err != nil || len(want)%3 != 1 {
		t.Fatalf("fixture signature unexpected: len %d err %v", len(want), err)
	}

	validate := func(jwt string) error {
		env := newFakeEnv(tok)
		v := NewTokenValidator(newJwt(t, f), env.providers(), TokenValidatorOptions{
			RequirePermissionsClaim: tok.ValidatorOptions.RequirePermissionsClaim,
		}, nil)
		if tok.ValidatorOptions.ExpectedIssuer != nil {
			v = NewTokenValidator(newJwt(t, f), env.providers(), TokenValidatorOptions{
				ExpectedIssuer:          *tok.ValidatorOptions.ExpectedIssuer,
				RequirePermissionsClaim: tok.ValidatorOptions.RequirePermissionsClaim,
				ExpectedAudience: func() string {
					if tok.ValidatorOptions.ExpectedAudience != nil {
						return *tok.ValidatorOptions.ExpectedAudience
					}
					return ""
				}(),
			}, nil)
		}
		_, err := v.Validate(context.Background(), jwt, validateOptsOf(tok))
		return err
	}

	if err := validate(tok.JWT); err != nil {
		t.Fatalf("canonical token rejected: %v", err)
	}

	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := sig[len(sig)-1]
	variants := 0
	for i := 0; i < len(alphabet); i++ {
		c := alphabet[i]
		if c == last {
			continue
		}
		alt := sig[:len(sig)-1] + string(c)
		got, err := lenient.DecodeString(alt)
		if err != nil || !bytes.Equal(got, want) {
			continue // different bytes: not a re-spelling
		}
		variants++
		jwt := parts[0] + "." + parts[1] + "." + alt
		err = validate(jwt)
		if got := outcomeOf(err); got != Unauthenticated {
			t.Errorf("spelling %q: outcome %s (err %v), want Unauthenticated", string(c), got, err)
		}
		if err != nil && strings.Contains(err.Error(), jwt) {
			t.Errorf("error message contains the token")
		}
	}
	if variants != 15 {
		t.Fatalf("found %d alternative spellings, want 15", variants)
	}

	// Padding and standard-alphabet characters are rejected too.
	if err := validate(tok.JWT + "="); outcomeOf(err) != Unauthenticated {
		t.Errorf("padded signature: %v", err)
	}
}
