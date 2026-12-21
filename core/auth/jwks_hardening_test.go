// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type hardeningRig struct {
	cache *JwksCache
	calls atomic.Int32
	kids  atomic.Value // []string served
	clock atomic.Int64 // unix nanos
}

func newHardeningRig(t *testing.T, kids ...string) *hardeningRig {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	r := &hardeningRig{}
	r.kids.Store(kids)
	r.clock.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
	r.cache = NewJwksCacheFunc(func(ctx context.Context) (int, []byte, error) {
		r.calls.Add(1)
		var ks []map[string]string
		for _, k := range r.kids.Load().([]string) {
			ks = append(ks, map[string]string{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": k, "n": n, "e": e})
		}
		b, _ := json.Marshal(map[string]any{"keys": ks})
		return 200, b, nil
	}, time.Hour, nil)
	r.cache.now = func() time.Time { return time.Unix(0, r.clock.Load()) }
	return r
}

func (r *hardeningRig) advance(d time.Duration) { r.clock.Add(int64(d)) }

func TestJwksUnknownKidFloodMakesAtMostTwoFetches(t *testing.T) {
	r := newHardeningRig(t, "good")
	ctx := context.Background()
	if _, err := r.cache.GetKey(ctx, "good"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if _, err := r.cache.GetKey(ctx, fmt.Sprintf("fake-%d", i)); err == nil {
			t.Fatal("unknown kid resolved")
		}
	}
	if n := r.calls.Load(); n > 2 {
		t.Fatalf("fetches = %d, want <= 2", n)
	}
}

func TestJwksNegativeCacheIsBounded(t *testing.T) {
	r := newHardeningRig(t, "good")
	ctx := context.Background()
	_, _ = r.cache.GetKey(ctx, "good")
	for i := 0; i < 5000; i++ {
		_, _ = r.cache.GetKey(ctx, fmt.Sprintf("fake-%d", i))
	}
	r.cache.mu.Lock()
	n := len(r.cache.notFoundAt)
	r.cache.mu.Unlock()
	if n > maxNotFoundEntries {
		t.Fatalf("negative cache size = %d, want <= %d", n, maxNotFoundEntries)
	}
}

func TestJwksOverLongKidMakesNoFetch(t *testing.T) {
	r := newHardeningRig(t, "good")
	if _, err := r.cache.GetKey(context.Background(), strings.Repeat("k", 257)); err == nil {
		t.Fatal("over-long kid accepted")
	}
	if n := r.calls.Load(); n != 0 {
		t.Fatalf("fetches = %d, want 0", n)
	}
	if _, err := r.cache.GetKey(context.Background(), strings.Repeat("k", 256)); err == nil {
		t.Fatal("unknown 256-char kid resolved")
	}
	if n := r.calls.Load(); n != 1 {
		t.Fatalf("256-char kid should be looked up (1 initial fetch), got %d", n)
	}
}

func TestJwksRotatedKidResolvesAfterInterval(t *testing.T) {
	r := newHardeningRig(t, "old")
	ctx := context.Background()
	if _, err := r.cache.GetKey(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	// First miss on a fresh cache fetches once (nothing new yet).
	if _, err := r.cache.GetKey(ctx, "new"); err == nil {
		t.Fatal("kid resolved before rotation")
	}
	r.kids.Store([]string{"old", "new"})
	// Within the interval a further miss does not refetch.
	if _, err := r.cache.GetKey(ctx, "new"); err == nil {
		t.Fatal("kid resolved inside the miss interval")
	}
	r.advance(31 * time.Second)
	if _, err := r.cache.GetKey(ctx, "new"); err != nil {
		t.Fatalf("rotated kid after interval: %v", err)
	}
	if n := r.calls.Load(); n != 3 {
		t.Fatalf("fetches = %d, want 3 (initial, first miss, after interval)", n)
	}
}

func TestJwksGateRejectionIsNotRememberedAsNegative(t *testing.T) {
	r := newHardeningRig(t, "old")
	ctx := context.Background()
	if _, err := r.cache.GetKey(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ { // forged-kid flood: first miss fetches, the rest hit the gate
		_, _ = r.cache.GetKey(ctx, fmt.Sprintf("fake-%d", i))
	}
	r.kids.Store([]string{"old", "new"}) // key rotated
	r.advance(29 * time.Second)
	if _, err := r.cache.GetKey(ctx, "new"); err == nil {
		t.Fatal("kid resolved inside the miss interval")
	}
	r.advance(2 * time.Second) // window over; a gate rejection must have left no negative entry behind
	if _, err := r.cache.GetKey(ctx, "new"); err != nil {
		t.Fatalf("rotated kid after the window: %v", err)
	}
}

func TestJwksFailedRefetchDoesNotConsumeMissWindow(t *testing.T) {
	r := newHardeningRig(t, "old")
	ctx := context.Background()
	if _, err := r.cache.GetKey(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	good := r.cache.fetch
	r.cache.fetch = func(ctx context.Context) (int, []byte, error) { return 503, nil, nil }
	if _, err := r.cache.GetKey(ctx, "new"); err == nil {
		t.Fatal("kid resolved during outage")
	}
	r.cache.fetch = func(ctx context.Context) (int, []byte, error) {
		r.kids.Store([]string{"old", "new"})
		return good(ctx)
	}
	if _, err := r.cache.GetKey(ctx, "new"); err != nil {
		t.Fatalf("valid kid blocked after a failed refetch: %v", err)
	}
}
