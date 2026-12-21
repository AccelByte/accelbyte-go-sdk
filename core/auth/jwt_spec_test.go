// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdkauth "github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

// Porting §19 step 7: exp is required.
func TestJwtValidatorMissingExpIsMalformed(t *testing.T) {
	key := genKey(t)
	srv := jwksServer(t, key, "k")
	defer srv.Close()
	token := makeJWT(t, key, "k", map[string]any{"sub": "u", "iat": time.Now().Unix()})
	_, err := sdkauth.NewJwtValidator(newCache(t, srv)).Validate(context.Background(), token)
	assertSDKError(t, err, accelbyte.ErrorKindParseError)
	if !strings.Contains(err.Error(), "Missing exp claim") {
		t.Fatalf("err = %v", err)
	}
}

// Porting §19 step 8: exp > UtcNow, no grace period.
func TestJwtValidatorExpiryHasNoGrace(t *testing.T) {
	key := genKey(t)
	srv := jwksServer(t, key, "k")
	defer srv.Close()
	v := sdkauth.NewJwtValidator(newCache(t, srv))
	now := time.Now()

	expired := makeJWT(t, key, "k", map[string]any{"sub": "u", "exp": now.Add(-3 * time.Second).Unix()})
	_, err := v.Validate(context.Background(), expired)
	assertSDKError(t, err, accelbyte.ErrorKindAuthError)

	ok := makeJWT(t, key, "k", map[string]any{"sub": "u", "exp": now.Add(30 * time.Second).Unix()})
	if _, err := v.Validate(context.Background(), ok); err != nil {
		t.Fatalf("future exp rejected: %v", err)
	}
}

// Porting §19 step 9: iat is optional; absent skips the check.
func TestJwtValidatorIatOptional(t *testing.T) {
	key := genKey(t)
	srv := jwksServer(t, key, "k")
	defer srv.Close()
	token := makeJWT(t, key, "k", map[string]any{"sub": "u", "exp": time.Now().Add(time.Hour).Unix()})
	if _, err := sdkauth.NewJwtValidator(newCache(t, srv)).Validate(context.Background(), token); err != nil {
		t.Fatalf("absent iat must be skipped: %v", err)
	}
}

// "Check alg before signature": a non-RS256 token must be rejected before any JWKS fetch.
func TestJwtValidatorAlgChecked_BeforeJWKSFetch(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	defer srv.Close()
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	hs := enc(`{"alg":"HS256","kid":"k"}`) + "." + enc(`{"exp":9999999999}`) + "." + enc("sig")
	_, err := sdkauth.NewJwtValidator(newCache(t, srv)).Validate(context.Background(), hs)
	assertSDKError(t, err, accelbyte.ErrorKindParseError)
	if hits.Load() != 0 {
		t.Fatalf("JWKS fetched %d times for a non-RS256 token", hits.Load())
	}
}

func jwkFor(t *testing.T, kid, kty, use string, pubN *big.Int, e int) map[string]any {
	t.Helper()
	return map[string]any{
		"kty": kty, "use": use, "kid": kid,
		"n": base64.RawURLEncoding.EncodeToString(pubN.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(e)).Bytes()),
	}
}

// Porting §19 key selection: kty=RSA AND use=sig AND kid present; alg is not filtered.
func TestJwksKeySelectionFilter(t *testing.T) {
	key := genKey(t)
	pub := key.PublicKey
	keys := []any{
		jwkFor(t, "enc-key", "RSA", "enc", pub.N, pub.E),
		jwkFor(t, "ec-key", "EC", "sig", pub.N, pub.E),
		jwkFor(t, "", "RSA", "sig", pub.N, pub.E),
		jwkFor(t, "good", "RSA", "sig", pub.N, pub.E),
	}
	body, _ := json.Marshal(map[string]any{"keys": keys})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	defer srv.Close()
	c := newCache(t, srv)
	for _, kid := range []string{"enc-key", "ec-key"} {
		if _, err := c.GetKey(context.Background(), kid); err == nil {
			t.Fatalf("kid %q must be filtered out", kid)
		}
	}
	if _, err := c.GetKey(context.Background(), "good"); err != nil {
		t.Fatalf("good key (no alg field) must be accepted: %v", err)
	}
}

// ttl < 0: the cache lives for the process; only an unknown kid refetches.
func TestJwksCacheNegativeTTLNeverExpires(t *testing.T) {
	key := genKey(t)
	var hits atomic.Int32
	pub := key.PublicKey
	body, _ := json.Marshal(map[string]any{"keys": []any{jwkFor(t, "k", "RSA", "sig", pub.N, pub.E)}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	c := sdkauth.NewJwksCache(sdkhttp.NewDefaultClient(), srv.URL, -1, nil)
	for i := 0; i < 3; i++ {
		if _, err := c.GetKey(context.Background(), "k"); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("JWKS fetched %d times, want 1", hits.Load())
	}
	if _, err := c.GetKey(context.Background(), "unknown"); err == nil {
		t.Fatal("unknown kid must be rejected after one refetch")
	}
	if hits.Load() != 2 {
		t.Fatalf("unknown kid must refetch exactly once, hits=%d", hits.Load())
	}
}
