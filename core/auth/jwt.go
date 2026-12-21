// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

const clockSkew = 10 * time.Second

// stringOrSlice decodes a JSON value that may be either a bare string or an array of strings.
// RFC 7519 §4.1.3 permits both encodings for the "aud" claim.
type stringOrSlice []string

func (s *stringOrSlice) UnmarshalJSON(b []byte) error {
	var single string
	if err := json.Unmarshal(b, &single); err == nil {
		*s = []string{single}
		return nil
	}
	var multi []string
	if err := json.Unmarshal(b, &multi); err != nil {
		return err
	}
	*s = multi
	return nil
}

// JwtClaims holds the decoded JWT payload fields used by the SDK.
// The signature, expiry, and iat are verified by Validate; however, Iss and Aud
// are exposed for the caller to check against expected values — the SDK does not
// enforce issuer or audience, as those constraints are application-specific.
type JwtClaims struct {
	Sub       string
	Iss       string
	Aud       []string
	Namespace string
	UserID    string
	Exp       int64
	Iat       int64
	Jti       string
	Roles     []string
	ClientID  string
}

// jwk is the JSON representation of a single JWK RSA public key.
type jwk struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type jwkSet struct {
	Keys []jwk `json:"keys"`
}

// inflightFetch represents a single in-flight JWKS fetch.
// The fetcher writes fetchErr then closes done; waiters block on done
// and read fetchErr after it unblocks.
type inflightFetch struct {
	done     chan struct{}
	fetchErr error
}

// JwksCache fetches and caches JWKS RSA public keys from the IAM service.
//
// Concurrent callers that race to a stale/empty cache are coalesced into a single
// in-flight fetch. Waiters select on the fetch's done channel or their own ctx.Done(),
// so each caller can bail on its own deadline without being held hostage by another
// goroutine's slow HTTP call.
//
// Negative caching: a kid confirmed absent from the last fetch is rejected without a
// network call for notFoundTTL (default 30s), suppressing repeated fetches for the
// same invalid kid. Note: distinct fabricated kids each trigger one fetch — use an
// upstream WAF/rate-limiter to guard against token floods with randomized kids.
type JwksCache struct {
	fetch  JwksFetchFunc
	logger accelbyte.Logger

	mu          sync.Mutex
	keys        map[string]*rsa.PublicKey
	fetchedAt   time.Time
	ttl         time.Duration
	inflight    *inflightFetch       // non-nil while a fetch is running
	notFoundAt  map[string]time.Time // negative cache: kid → time last confirmed absent (bounded)
	notFoundTTL time.Duration

	// missInterval limits kid-miss-triggered refetches: at most one per interval, so an attacker
	// who controls the (unverified) kid cannot make the cache hammer the JWKS endpoint.
	missInterval  time.Duration
	lastMissFetch time.Time        // start of the most recent kid-miss-triggered fetch
	now           func() time.Time // injectable clock (tests)
}

// NewJwksCache creates a cache that fetches JWKS from baseURL + "/oauth/jwks".
// ttl controls how long keys are cached before a re-fetch (default suggestion: 1h).
// logger may be nil — a no-op is used in that case.
const defaultNotFoundTTL = 30 * time.Second

// defaultMissInterval is the minimum time between two kid-miss-triggered JWKS refetches.
const defaultMissInterval = 30 * time.Second

// maxNotFoundEntries bounds the negative cache so fabricated kids cannot grow memory.
const maxNotFoundEntries = 1024

// maxKidLength: a longer kid is rejected without any lookup or fetch.
const maxKidLength = 256

func NewJwksCache(httpClient accelbyte.HttpClient, baseURL string, ttl time.Duration, logger accelbyte.Logger) *JwksCache {
	if ttl == 0 { // a negative ttl means the cache never expires (spec: process lifetime)
		ttl = time.Hour
	}
	if logger == nil {
		logger = &noOpLogger{}
	}
	url := strings.TrimRight(baseURL, "/") + "/oauth/jwks"
	return NewJwksCacheFunc(func(ctx context.Context) (int, []byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, nil, err
		}
		resp, err := httpClient.Do(ctx, req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, nil, nil
		}
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, body, err
	}, ttl, logger)
}

// JwksFetchFunc performs one JWKS retrieval and returns the HTTP status and body (body may be
// nil unless the status is 200). A non-nil error means the request itself failed.
type JwksFetchFunc func(ctx context.Context) (status int, body []byte, err error)

// NewJwksCacheFunc creates a cache whose key set is retrieved by fetch, so callers can route the
// request through the SDK pipeline (accelbyte.Client.Dispatch: headers, retry policy, hooks,
// logging) instead of a raw HttpClient. ttl and logger behave as in NewJwksCache.
func NewJwksCacheFunc(fetch JwksFetchFunc, ttl time.Duration, logger accelbyte.Logger) *JwksCache {
	if ttl == 0 {
		ttl = time.Hour
	}
	if logger == nil {
		logger = &noOpLogger{}
	}
	return &JwksCache{
		fetch:       fetch,
		logger:      logger,
		keys:        make(map[string]*rsa.PublicKey),
		ttl:         ttl,
		notFoundAt:  make(map[string]time.Time),
		notFoundTTL: defaultNotFoundTTL,

		missInterval: defaultMissInterval,
		now:          time.Now,
	}
}

// GetKey returns the RSA public key for the given kid.
// Never returns (nil, nil) — result is always (key, nil) or (nil, error).
//
// On first call or when the TTL has elapsed, exactly one goroutine performs the
// fetch; concurrent callers wait on the fetch's done channel and honour their own
// ctx — a cancelled or timed-out waiter returns ctx.Err() immediately.
//
// Negative caching: a kid confirmed absent from the last fetch is rejected without
// a network call for notFoundTTL (default 30s), preventing amplification from
// fabricated kid values. The negative cache holds at most 1024 kids (cleared when full).
// A kid miss on a fresh cache triggers at most one refetch per 30s interval (key rotation
// still resolves within the interval); a kid longer than 256 characters is rejected
// without any fetch.
//
// On fetch error, if the key is already cached (stale), the stale key is served
// with a warning — JWKS TTL is a freshness hint, not a validity window.
func (c *JwksCache) GetKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if len(kid) > maxKidLength {
		return nil, fmt.Errorf("jwks: key id too long (%d chars)", len(kid))
	}
	for {
		c.mu.Lock()
		stale := c.fetchedAt.IsZero() || (c.ttl > 0 && c.now().Sub(c.fetchedAt) > c.ttl)

		// Fast path: key present and fresh.
		if k, ok := c.keys[kid]; ok && !stale {
			c.mu.Unlock()
			return k, nil
		}

		// Negative cache: only applies when the key cache itself is still fresh.
		// If the cache is stale we must re-fetch anyway, so negative entries are irrelevant.
		if !stale {
			if t, missing := c.notFoundAt[kid]; missing && c.now().Sub(t) < c.notFoundTTL {
				c.mu.Unlock()
				return nil, fmt.Errorf("jwks: key id %q not found", kid)
			}
		}

		if c.inflight != nil {
			// Another goroutine is fetching. Grab references, unlock, and wait.
			inf := c.inflight
			staleCopy := c.keys[kid]
			c.mu.Unlock()

			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-inf.done:
				// Fetch completed. Check the shared error field.
				if inf.fetchErr != nil && staleCopy != nil {
					c.logger.Warn("jwks fetch failed (waiter); serving stale key",
						accelbyte.LogField{Key: "kid", Value: kid},
						accelbyte.LogField{Key: "error", Value: inf.fetchErr.Error()},
					)
					return staleCopy, nil
				}
				if inf.fetchErr != nil {
					return nil, inf.fetchErr
				}
				// Fetch succeeded — loop back to read the fresh key under lock.
				continue
			}
		}

		// Kid miss on a fresh cache: allow at most one refetch per missInterval.
		if _, have := c.keys[kid]; !have && !stale && !c.lastMissFetch.IsZero() && c.now().Sub(c.lastMissFetch) < c.missInterval {
			// Rejected by the rate gate, not by a fetch: do not remember the kid, or a
			// legitimately rotated kid would stay blocked past the window.
			c.mu.Unlock()
			return nil, fmt.Errorf("jwks: key id %q not found", kid)
		}

		// We are the fetcher. Register the inflight state before unlocking so
		// latecomers see it immediately.
		staleCopy := c.keys[kid]
		inf := &inflightFetch{done: make(chan struct{})}
		c.inflight = inf
		prevMissFetch := c.lastMissFetch
		tookWindow := !stale
		if tookWindow {
			c.lastMissFetch = c.now() // fetch caused by a kid miss on a fresh cache
		}
		c.mu.Unlock()

		fetchErr := c.doFetch(ctx)

		// Write result then signal completion.
		// Writes to inf.fetchErr are safe: only the fetcher writes, and waiters
		// only read after <-inf.done unblocks (happens-before guaranteed by close).
		inf.fetchErr = fetchErr
		c.mu.Lock()
		c.inflight = nil
		if fetchErr != nil && tookWindow {
			// A failed refetch (transient outage) must not block a valid new kid for the whole interval.
			c.lastMissFetch = prevMissFetch
		}
		c.mu.Unlock()
		close(inf.done) // broadcast completion to all waiters

		if fetchErr != nil {
			if staleCopy != nil {
				c.logger.Warn("jwks fetch failed; serving stale key",
					accelbyte.LogField{Key: "kid", Value: kid},
					accelbyte.LogField{Key: "error", Value: fetchErr.Error()},
				)
				return staleCopy, nil
			}
			return nil, fetchErr
		}

		c.mu.Lock()
		k, ok := c.keys[kid]
		if !ok {
			// kid absent from fresh JWKS — record negative cache entry.
			c.recordNotFoundLocked(kid)
		}
		c.mu.Unlock()
		if !ok {
			return nil, fmt.Errorf("jwks: key id %q not found", kid)
		}
		return k, nil
	}
}

// recordNotFoundLocked adds kid to the bounded negative cache. c.mu must be held.
func (c *JwksCache) recordNotFoundLocked(kid string) {
	if _, ok := c.notFoundAt[kid]; !ok && len(c.notFoundAt) >= maxNotFoundEntries {
		c.notFoundAt = make(map[string]time.Time)
	}
	c.notFoundAt[kid] = c.now()
}

// doFetch retrieves the JWKS document and populates the key cache.
// Retries once after 100ms on transient failure (network error or non-200) so a brief
// IAM restart or dropped packet does not fail a cold-cache lookup outright.
// Must NOT be called with c.mu held.
func (c *JwksCache) doFetch(ctx context.Context) error {
	const retryDelay = 100 * time.Millisecond

	tryFetch := func() (int, []byte, error) {
		status, body, err := c.fetch(ctx)
		if err != nil {
			return 0, nil, fmt.Errorf("jwks fetch: %w", err)
		}
		return status, body, nil
	}

	status, body, err := tryFetch()
	if err != nil || status != http.StatusOK {
		firstStatus := status
		// Retry once after brief backoff.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(retryDelay):
		}
		status, body, err = tryFetch()
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			if firstStatus != 0 {
				return fmt.Errorf("jwks fetch returned status %d (retry: %d)", firstStatus, status)
			}
			return fmt.Errorf("jwks fetch returned status %d", status)
		}
	}

	var set jwkSet
	if err := json.Unmarshal(body, &set); err != nil {
		return fmt.Errorf("jwks parse: %w", err)
	}

	keys := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, k := range set.Keys {
		// Spec section 19 key selection: kty=RSA, use=sig, kid present. alg is not filtered.
		if k.Kty != "RSA" || k.Use != "sig" || k.Kid == "" {
			continue
		}
		pub, err := jwkToRSA(k)
		if err != nil {
			continue // skip malformed keys
		}
		keys[k.Kid] = pub
	}

	c.mu.Lock()
	c.keys = keys
	c.fetchedAt = c.now()
	// Reset negative cache on every successful fetch — stale not-found entries from before
	// the key rotation are now irrelevant, and the new map is bounded to actually-queried kids.
	c.notFoundAt = make(map[string]time.Time)
	c.mu.Unlock()
	return nil
}

// jwkToRSA converts a JWK entry into an *rsa.PublicKey.
func jwkToRSA(k jwk) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil {
		return nil, fmt.Errorf("jwk n decode: %w", err)
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil {
		return nil, fmt.Errorf("jwk e decode: %w", err)
	}
	if len(eBytes) > 8 {
		return nil, fmt.Errorf("jwk: public exponent too large (%d bytes)", len(eBytes))
	}
	n := new(big.Int).SetBytes(nBytes)
	e := int(new(big.Int).SetBytes(eBytes).Int64())
	if e == 0 {
		return nil, errors.New("jwk: invalid public exponent")
	}
	return &rsa.PublicKey{N: n, E: e}, nil
}

// JwtValidator validates RS256 JWTs against keys from a JwksCache.
type JwtValidator struct{ cache *JwksCache }

// NewJwtValidator creates a JwtValidator backed by the given JwksCache.
func NewJwtValidator(cache *JwksCache) *JwtValidator { return &JwtValidator{cache: cache} }

// authErr wraps a message in an ErrorKindAuthError — use for well-formed but rejected tokens.
func authErr(msg string) error {
	return &accelbyte.Error{Kind: accelbyte.ErrorKindAuthError, Source: accelbyte.ErrorSourceAuth, Message: msg}
}

// parseErr wraps a message in an ErrorKindParseError — use for structurally invalid tokens.
func parseErr(msg string) error {
	return &accelbyte.Error{Kind: accelbyte.ErrorKindParseError, Source: accelbyte.ErrorSourceAuth, Message: msg}
}

// Validate verifies the token (Porting section 19): signature, a required exp that must be in the future, and iat (10s skew).
// Validation order: format (3 parts) → alg=RS256 → kid present → signature → exp → iat.
// All errors are wrapped in *accelbyte.Error with Kind=ErrorKindParseError (structural) or
// Kind=ErrorKindAuthError (well-formed token that fails a check).
//
// IMPORTANT: Iss and Aud are decoded and returned in JwtClaims but are NOT enforced here —
// this is intentional; IAM audience/issuer constraints are application-specific.
// Callers MUST check claims.Iss and claims.Aud against expected values before trusting the token.
// Failure to do so allows tokens issued for one client/audience to be accepted by another.
func (v *JwtValidator) Validate(ctx context.Context, token string) (*JwtClaims, error) {
	c, _, err := v.validate(ctx, token)
	return c, err
}

// ValidateClaims verifies the token exactly like Validate and additionally returns the full
// decoded payload as Claims (permissions, namespace roles, extend_namespace, ...).
func (v *JwtValidator) ValidateClaims(ctx context.Context, token string) (*Claims, error) {
	_, payload, err := v.validate(ctx, token)
	if err != nil {
		return nil, err
	}
	c, err := parseClaimsJSON(payload)
	if err != nil {
		return nil, parseErr(err.Error())
	}
	return c, nil
}

func (v *JwtValidator) validate(ctx context.Context, token string) (*JwtClaims, []byte, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, nil, parseErr("jwt: invalid format — expected 3 dot-separated parts")
	}

	hdrJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, nil, parseErr(fmt.Sprintf("jwt: header base64 decode: %v", err))
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hdrJSON, &hdr); err != nil {
		return nil, nil, parseErr(fmt.Sprintf("jwt: header parse: %v", err))
	}
	if hdr.Alg != "RS256" {
		return nil, nil, parseErr(fmt.Sprintf("jwt: unsupported algorithm %q — only RS256 accepted", hdr.Alg))
	}
	if hdr.Kid == "" {
		return nil, nil, parseErr("jwt: missing kid in header")
	}

	pub, err := v.cache.GetKey(ctx, hdr.Kid)
	if err != nil {
		return nil, nil, authErr(fmt.Sprintf("jwt: key lookup: %v", err))
	}

	msg := parts[0] + "." + parts[1]
	digest := sha256.Sum256([]byte(msg))
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, nil, parseErr(fmt.Sprintf("jwt: signature base64 decode: %v", err))
	}
	// Canonical spelling only: the lenient decoder ignores spare bits, so one signature has
	// several spellings, and revocation hashes the raw token text. Also rejects padding and
	// the standard alphabet.
	if base64.RawURLEncoding.EncodeToString(sigBytes) != parts[2] {
		return nil, nil, parseErr("jwt: signature is not canonical unpadded base64url")
	}
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes); err != nil {
		return nil, nil, authErr(fmt.Sprintf("jwt: invalid signature: %v", err))
	}

	payJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, nil, parseErr(fmt.Sprintf("jwt: payload base64 decode: %v", err))
	}
	var raw struct {
		Sub       string        `json:"sub"`
		Iss       string        `json:"iss"`
		Aud       stringOrSlice `json:"aud"`
		Exp       *float64      `json:"exp"`
		Iat       float64       `json:"iat"`
		Jti       string        `json:"jti"`
		Namespace string        `json:"namespace"`
		UserID    string        `json:"user_id"`
		Roles     []string      `json:"roles"`
		ClientID  string        `json:"client_id"`
	}
	if err := json.Unmarshal(payJSON, &raw); err != nil {
		return nil, nil, parseErr(fmt.Sprintf("jwt: payload parse: %v", err))
	}

	// Step 7: exp is required. Step 8: exp must be in the future (no grace period).
	if raw.Exp == nil {
		return nil, nil, parseErr("jwt: Missing exp claim")
	}
	exp := time.Unix(int64(*raw.Exp), 0)
	if !time.Now().Before(exp) {
		return nil, nil, authErr(fmt.Sprintf("jwt: token expired at %v", exp))
	}

	iat := time.Unix(int64(raw.Iat), 0)
	if iat.After(time.Now().Add(clockSkew)) {
		return nil, nil, authErr("jwt: token iat is in the future")
	}

	return &JwtClaims{
		Sub:       raw.Sub,
		Iss:       raw.Iss,
		Aud:       []string(raw.Aud),
		Namespace: raw.Namespace,
		UserID:    raw.UserID,
		Exp:       int64(*raw.Exp),
		Iat:       int64(raw.Iat),
		Jti:       raw.Jti,
		Roles:     raw.Roles,
		ClientID:  raw.ClientID,
	}, payJSON, nil
}

// noOpLogger is a minimal inline no-op so auth/ does not import log/.
type noOpLogger struct{}

func (n *noOpLogger) Info(_ string, _ ...accelbyte.LogField)  {}
func (n *noOpLogger) Debug(_ string, _ ...accelbyte.LogField) {}
func (n *noOpLogger) Warn(_ string, _ ...accelbyte.LogField)  {}
func (n *noOpLogger) Error(_ string, _ ...accelbyte.LogField) {}
func (n *noOpLogger) Trace(_ string, _ ...accelbyte.LogField) {}
