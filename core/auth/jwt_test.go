// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth_test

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
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdkauth "github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	sdkhttp "github.com/AccelByte/accelbyte-go-sdk/core/v2/http"
)

func genKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func makeJWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	enc := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	hdr := enc(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	pay := enc(claims)
	msg := hdr + "." + pay
	h := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return msg + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// jwksServerFunc returns a test JWKS server whose handler is provided by the caller.
func jwksServerFunc(handler http.HandlerFunc) *httptest.Server {
	return httptest.NewServer(handler)
}

func jwksServer(t *testing.T, key *rsa.PrivateKey, kid string) *httptest.Server {
	t.Helper()
	pub := key.Public().(*rsa.PublicKey)
	jwk := map[string]any{
		"kty": "RSA",
		"kid": kid,
		"alg": "RS256",
		"use": "sig",
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
	body, _ := json.Marshal(map[string]any{"keys": []any{jwk}})
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
}

func newCache(t *testing.T, srv *httptest.Server) *sdkauth.JwksCache {
	t.Helper()
	return sdkauth.NewJwksCache(sdkhttp.NewDefaultClient(), srv.URL, time.Hour, nil)
}

func assertSDKError(t *testing.T, err error, kind accelbyte.ErrorKind) {
	t.Helper()
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Kind != kind {
		t.Fatalf("expected ErrorKind %d, got %d (%v)", kind, sdkErr.Kind, err)
	}
}

func TestJwtValidatorValidToken(t *testing.T) {
	key := genKey(t)
	kid := "key1"
	srv := jwksServer(t, key, kid)
	defer srv.Close()

	now := time.Now()
	claims := map[string]any{
		"sub": "user123",
		"exp": now.Add(time.Hour).Unix(),
		"iat": now.Unix(),
	}
	token := makeJWT(t, key, kid, claims)

	validator := sdkauth.NewJwtValidator(newCache(t, srv))

	got, err := validator.Validate(context.Background(), token)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Sub != "user123" {
		t.Fatalf("expected user123, got %s", got.Sub)
	}
}

// TestJwtValidatorAudClaim verifies that the aud claim is accepted in both wire formats
// permitted by RFC 7519 §4.1.3: a JSON array and a bare JSON string.
func TestJwtValidatorAudClaim(t *testing.T) {
	key := genKey(t)
	kid := "key1"
	srv := jwksServer(t, key, kid)
	defer srv.Close()
	validator := sdkauth.NewJwtValidator(newCache(t, srv))

	now := time.Now()
	base := map[string]any{
		"sub": "user1",
		"exp": now.Add(time.Hour).Unix(),
		"iat": now.Unix(),
	}

	t.Run("aud as array", func(t *testing.T) {
		claims := map[string]any{}
		for k, v := range base {
			claims[k] = v
		}
		claims["aud"] = []string{"client-a", "client-b"}
		tok := makeJWT(t, key, kid, claims)
		got, err := validator.Validate(context.Background(), tok)
		if err != nil {
			t.Fatalf("unexpected error with aud array: %v", err)
		}
		if len(got.Aud) != 2 || got.Aud[0] != "client-a" {
			t.Fatalf("unexpected Aud: %v", got.Aud)
		}
	})

	t.Run("aud as scalar string", func(t *testing.T) {
		claims := map[string]any{}
		for k, v := range base {
			claims[k] = v
		}
		claims["aud"] = "single-client"
		tok := makeJWT(t, key, kid, claims)
		got, err := validator.Validate(context.Background(), tok)
		if err != nil {
			t.Fatalf("unexpected error with scalar aud: %v", err)
		}
		if len(got.Aud) != 1 || got.Aud[0] != "single-client" {
			t.Fatalf("unexpected Aud: %v", got.Aud)
		}
	})
}

func TestJwtValidatorExpiredToken(t *testing.T) {
	key := genKey(t)
	kid := "key1"
	srv := jwksServer(t, key, kid)
	defer srv.Close()

	now := time.Now()
	claims := map[string]any{
		"sub": "user123",
		"exp": now.Add(-time.Hour).Unix(),
		"iat": now.Add(-2 * time.Hour).Unix(),
	}
	token := makeJWT(t, key, kid, claims)

	_, err := sdkauth.NewJwtValidator(newCache(t, srv)).Validate(context.Background(), token)
	if err == nil {
		t.Fatal("expected error for expired token")
	}
	assertSDKError(t, err, accelbyte.ErrorKindAuthError)
}

func TestJwtValidatorWrongAlgorithm(t *testing.T) {
	enc := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	hdr := enc(map[string]string{"alg": "HS256", "typ": "JWT", "kid": "k"})
	pay := enc(map[string]any{"sub": "x", "exp": time.Now().Add(time.Hour).Unix()})
	token := hdr + "." + pay + ".invalidsig"

	key := genKey(t)
	srv := jwksServer(t, key, "k")
	defer srv.Close()

	_, err := sdkauth.NewJwtValidator(newCache(t, srv)).Validate(context.Background(), token)
	if err == nil {
		t.Fatal("expected error for non-RS256 token")
	}
	assertSDKError(t, err, accelbyte.ErrorKindParseError)
}

func TestJwtValidatorFutureIat(t *testing.T) {
	key := genKey(t)
	kid := "key1"
	srv := jwksServer(t, key, kid)
	defer srv.Close()

	now := time.Now()
	claims := map[string]any{
		"sub": "user123",
		"exp": now.Add(time.Hour).Unix(),
		"iat": now.Add(time.Hour).Unix(),
	}
	token := makeJWT(t, key, kid, claims)

	_, err := sdkauth.NewJwtValidator(newCache(t, srv)).Validate(context.Background(), token)
	if err == nil {
		t.Fatal("expected error for future iat")
	}
	assertSDKError(t, err, accelbyte.ErrorKindAuthError)
}

func TestJwtValidatorBadSignature(t *testing.T) {
	key := genKey(t)
	wrongKey := genKey(t)
	kid := "key1"
	srv := jwksServer(t, key, kid)
	defer srv.Close()

	now := time.Now()
	claims := map[string]any{
		"sub": "user123",
		"exp": now.Add(time.Hour).Unix(),
		"iat": now.Unix(),
	}
	token := makeJWT(t, wrongKey, kid, claims)

	_, err := sdkauth.NewJwtValidator(newCache(t, srv)).Validate(context.Background(), token)
	if err == nil {
		t.Fatal("expected error for bad signature")
	}
	assertSDKError(t, err, accelbyte.ErrorKindAuthError)
}

func TestJwksCacheNon200Status(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := jwksServerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			})
			defer srv.Close()

			cache := sdkauth.NewJwksCache(sdkhttp.NewDefaultClient(), srv.URL, time.Hour, nil)
			_, err := cache.GetKey(context.Background(), "anykey")
			if err == nil {
				t.Fatalf("expected error for JWKS status %d", status)
			}
		})
	}
}

func TestJwksCacheStaleKeyServedOnFetchFailure(t *testing.T) {
	key := genKey(t)
	kid := "key1"

	// First request succeeds; subsequent ones fail.
	var callCount atomic.Int32
	pub := key.Public().(*rsa.PublicKey)
	jwk := map[string]any{
		"kty": "RSA", "kid": kid, "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
	body, _ := json.Marshal(map[string]any{"keys": []any{jwk}})

	srv := jwksServerFunc(func(w http.ResponseWriter, r *http.Request) {
		if callCount.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		} else {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	defer srv.Close()

	// 1ms TTL so the cache goes stale immediately after the first fetch.
	cache := sdkauth.NewJwksCache(sdkhttp.NewDefaultClient(), srv.URL, time.Millisecond, nil)

	// Prime the cache.
	k1, err := cache.GetKey(context.Background(), kid)
	if err != nil {
		t.Fatalf("first GetKey failed: %v", err)
	}

	// Wait for TTL to elapse.
	time.Sleep(5 * time.Millisecond)

	// Second call: fetch fails, but stale key should still be returned.
	k2, err := cache.GetKey(context.Background(), kid)
	if err != nil {
		t.Fatalf("expected stale key on fetch failure, got error: %v", err)
	}
	if k1 != k2 {
		t.Fatal("stale key returned is not the same pointer as originally fetched")
	}
}

func TestJwksCacheSingleFlightOnConcurrentMiss(t *testing.T) {
	key := genKey(t)
	kid := "key1"
	var fetchCount atomic.Int32

	pub := key.Public().(*rsa.PublicKey)
	jwk := map[string]any{
		"kty": "RSA", "kid": kid, "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
	body, _ := json.Marshal(map[string]any{"keys": []any{jwk}})

	srv := jwksServerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		// Simulate slow IAM response so goroutines actually overlap.
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	defer srv.Close()

	cache := sdkauth.NewJwksCache(sdkhttp.NewDefaultClient(), srv.URL, time.Hour, nil)

	const goroutines = 10
	errs := make(chan error, goroutines)
	for range goroutines {
		go func() {
			_, err := cache.GetKey(context.Background(), kid)
			errs <- err
		}()
	}
	for range goroutines {
		if err := <-errs; err != nil {
			t.Errorf("GetKey error: %v", err)
		}
	}

	if n := fetchCount.Load(); n != 1 {
		t.Fatalf("expected exactly 1 JWKS fetch, got %d", n)
	}
}

// TestJwksCacheWaiterHonoursContextCancellation verifies that a goroutine waiting
// for an in-flight fetch returns immediately when its own ctx is cancelled, rather
// than blocking until the slow fetch completes.
func TestJwksCacheWaiterHonoursContextCancellation(t *testing.T) {
	fetchStarted := make(chan struct{})
	letFetchFinish := make(chan struct{})

	srv := jwksServerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case fetchStarted <- struct{}{}:
		default:
		}
		<-letFetchFinish // block until test says so
		w.WriteHeader(http.StatusInternalServerError)
	})
	defer srv.Close()

	cache := sdkauth.NewJwksCache(sdkhttp.NewDefaultClient(), srv.URL, time.Hour, nil)

	// Goroutine 1: starts the fetch (will block inside the server handler).
	go func() {
		_, _ = cache.GetKey(context.Background(), "k")
	}()

	// Wait until the fetch is in-flight.
	select {
	case <-fetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("fetch did not start")
	}

	// Goroutine 2: waiter with a short-deadline ctx — should return quickly.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := cache.GetKey(ctx, "k")
	elapsed := time.Since(start)

	// Unblock the hanging fetch so the test server can exit cleanly.
	close(letFetchFinish)

	if err == nil {
		t.Fatal("expected context error, got nil")
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("waiter took %v — context cancellation not honoured", elapsed)
	}
}

// TestJwksCacheNegativeCachingUnknownKid verifies that a kid absent from the JWKS response
// is cached as "not found" so subsequent calls for the same kid do not trigger another fetch.
func TestJwksCacheNegativeCachingUnknownKid(t *testing.T) {
	key := genKey(t)
	var fetchCount atomic.Int32

	pub := key.Public().(*rsa.PublicKey)
	jwk := map[string]any{
		"kty": "RSA", "kid": "known-kid", "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
	body, _ := json.Marshal(map[string]any{"keys": []any{jwk}})

	srv := jwksServerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	defer srv.Close()

	cache := sdkauth.NewJwksCache(sdkhttp.NewDefaultClient(), srv.URL, time.Hour, nil)

	// First call with unknown kid — triggers a fetch, returns not-found.
	_, err := cache.GetKey(context.Background(), "bogus-kid")
	if err == nil {
		t.Fatal("expected error for unknown kid")
	}

	// Second call with same unknown kid — must NOT trigger another fetch (negative cache).
	_, err = cache.GetKey(context.Background(), "bogus-kid")
	if err == nil {
		t.Fatal("expected error for unknown kid on second call")
	}

	if n := fetchCount.Load(); n != 1 {
		t.Fatalf("expected exactly 1 JWKS fetch, got %d — negative cache not working", n)
	}
}

// TestJwksCacheNegativeCacheResetOnFetch verifies that a successful re-fetch resets the
// negative cache — a kid that was absent before key rotation is re-fetchable afterwards.
func TestJwksCacheNegativeCacheResetOnFetch(t *testing.T) {
	key := genKey(t)
	kid := "rotated-kid"

	pub := key.Public().(*rsa.PublicKey)
	jwkEntry := map[string]any{
		"kty": "RSA", "kid": kid, "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}

	var serveKey atomic.Bool // false = serve empty JWKS, true = serve the key
	srv := jwksServerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if serveKey.Load() {
			body, _ := json.Marshal(map[string]any{"keys": []any{jwkEntry}})
			_, _ = w.Write(body)
		} else {
			body, _ := json.Marshal(map[string]any{"keys": []any{}})
			_, _ = w.Write(body)
		}
	})
	defer srv.Close()

	// 1ms TTL so the cache goes stale quickly.
	cache := sdkauth.NewJwksCache(sdkhttp.NewDefaultClient(), srv.URL, time.Millisecond, nil)

	// First call — kid absent; enters negative cache.
	_, err := cache.GetKey(context.Background(), kid)
	if err == nil {
		t.Fatal("expected error: kid absent from JWKS")
	}

	// Now serve the key and let the TTL elapse.
	serveKey.Store(true)
	time.Sleep(5 * time.Millisecond)

	// Second call — negative cache must have been reset by the successful fetch.
	k, err := cache.GetKey(context.Background(), kid)
	if err != nil {
		t.Fatalf("expected key after rotation, got error: %v", err)
	}
	if k == nil {
		t.Fatal("expected non-nil key")
	}
}

func TestJwtValidatorMalformedTokens(t *testing.T) {
	key := genKey(t)
	srv := jwksServer(t, key, "k")
	defer srv.Close()
	validator := sdkauth.NewJwtValidator(newCache(t, srv))

	cases := []struct {
		name  string
		token string
	}{
		{"empty string", ""},
		{"one part", "onlyone"},
		{"two parts", "a.b"},
		{"four parts", "a.b.c.d"},
		{"non-base64 header", "not-base64!!.validpayload.validsig"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validator.Validate(context.Background(), tc.token)
			if err == nil {
				t.Fatal("expected error for malformed token")
			}
			assertSDKError(t, err, accelbyte.ErrorKindParseError)
		})
	}
}
