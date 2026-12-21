// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
)

// iamPermRig serves a JWKS for a fresh key, an empty revocation list and a valid admin token.
func iamPermRig(t *testing.T) (*rsa.PrivateKey, *auth.TokenValidator) {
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
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/oauth/jwks":           string(jwks),
		"/iam/v3/oauth/revocationlist": `{"revoked_tokens":{"k":1,"bits":[0]},"revoked_users":[]}`,
	}}
	v, err := NewIamTokenValidator(tvClient(t, f, true), auth.TokenValidatorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return key, v
}

func iamPermSign(t *testing.T, key *rsa.PrivateKey, payload map[string]any) string {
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

func iamPermPayload(extra map[string]any) map[string]any {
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

func TestIamValidatorRequiresPermissionsClaim(t *testing.T) {
	key, v := iamPermRig(t)

	t.Run("refresh-style token without permissions is Unauthenticated", func(t *testing.T) {
		tok := iamPermSign(t, key, iamPermPayload(nil))
		_, err := v.Validate(context.Background(), tok, auth.ValidateOptions{})
		var ve *auth.ValidationError
		if !errors.As(err, &ve) || ve.Outcome != auth.Unauthenticated {
			t.Fatalf("err = %v, want Unauthenticated ValidationError", err)
		}
		if !strings.Contains(ve.Error(), "token is not an access token (no permissions claim)") {
			t.Fatalf("unexpected message: %v", err)
		}
	})

	t.Run("access token with null permissions passes", func(t *testing.T) {
		tok := iamPermSign(t, key, iamPermPayload(map[string]any{"permissions": nil}))
		claims, err := v.Validate(context.Background(), tok, auth.ValidateOptions{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if claims == nil || !claims.HasPermissionsClaim {
			t.Fatalf("claims = %+v, want HasPermissionsClaim true", claims)
		}
	})
}
