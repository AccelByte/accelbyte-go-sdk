// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

// permClaimRig returns a signing key, a JWT validator whose JWKS serves that key, and a fake
// provider env. The env's revocation list comes from the fixture "valid" token and does not
// list the subject used below.
func permClaimRig(t *testing.T) (*rsa.PrivateKey, *JwtValidator, *fakeEnv) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub := key.Public().(*rsa.PublicKey)
	jwks, err := json.Marshal(map[string]any{"keys": []any{map[string]any{
		"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	cache := NewJwksCacheFunc(func(ctx context.Context) (int, []byte, error) {
		return 200, jwks, nil
	}, time.Hour, nil)
	f := loadFixtures(t)
	return key, NewJwtValidator(cache), newFakeEnv(f.token(t, "valid"))
}

// signPermClaimToken signs payload as an RS256 JWT with kid k1.
func signPermClaimToken(t *testing.T, key *rsa.PrivateKey, payload map[string]any) string {
	t.Helper()
	enc := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	msg := enc(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "k1"}) + "." + enc(payload)
	h := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return msg + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func permClaimPayload(extra map[string]any) map[string]any {
	now := time.Now()
	p := map[string]any{
		"sub": "perm-claim-user",
		"exp": now.Add(time.Hour).Unix(),
		"iat": now.Unix(),
	}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

func TestRequirePermissionsClaim(t *testing.T) {
	key, jwt, env := permClaimRig(t)
	noClaim := signPermClaimToken(t, key, permClaimPayload(nil))
	nullClaim := signPermClaimToken(t, key, permClaimPayload(map[string]any{"permissions": nil}))

	validate := func(o TokenValidatorOptions, tok string) (*Claims, error) {
		v := NewTokenValidator(jwt, env.providers(), o, nil)
		return v.Validate(context.Background(), tok, ValidateOptions{})
	}

	t.Run("missing claim rejected when required", func(t *testing.T) {
		_, err := validate(TokenValidatorOptions{RequirePermissionsClaim: true}, noClaim)
		if got := outcomeOf(err); got != Unauthenticated {
			t.Fatalf("outcome = %s (err %v), want Unauthenticated", got, err)
		}
		if !strings.Contains(err.Error(), "token is not an access token (no permissions claim)") {
			t.Fatalf("unexpected message: %v", err)
		}
	})

	t.Run("missing claim accepted when not required", func(t *testing.T) {
		claims, err := validate(TokenValidatorOptions{}, noClaim)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if claims == nil || claims.HasPermissionsClaim {
			t.Fatalf("claims = %+v, want HasPermissionsClaim false", claims)
		}
	})

	t.Run("null claim passes when required", func(t *testing.T) {
		claims, err := validate(TokenValidatorOptions{RequirePermissionsClaim: true}, nullClaim)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if claims == nil || !claims.HasPermissionsClaim || claims.Permissions != nil {
			t.Fatalf("claims = %+v, want HasPermissionsClaim true and nil Permissions", claims)
		}
	})

	t.Run("claim presence is reported by ParseAccessToken", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			tok  string
			want bool
		}{
			{"absent", noClaim, false},
			{"null", nullClaim, true},
		} {
			c, err := ParseAccessToken(tc.tok)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if c.HasPermissionsClaim != tc.want {
				t.Fatalf("%s: HasPermissionsClaim = %v, want %v", tc.name, c.HasPermissionsClaim, tc.want)
			}
		}
	})
}
