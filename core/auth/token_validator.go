// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// Outcome is the result class of TokenValidator.Validate.
type Outcome string

const (
	Ok                      Outcome = "Ok" // never carried by a ValidationError
	Unauthenticated         Outcome = "Unauthenticated"
	NamespaceMismatch       Outcome = "NamespaceMismatch"
	InsufficientPermissions Outcome = "InsufficientPermissions"
	TokenRevoked            Outcome = "TokenRevoked"
	UserRevoked             Outcome = "UserRevoked"
	Unavailable             Outcome = "Unavailable"
)

// ValidationError is the error returned by Validate for every outcome except Ok.
// Inspect it with errors.As.
type ValidationError struct {
	Outcome Outcome
	Err     error
}

func (e *ValidationError) Error() string {
	if e.Err == nil {
		return "token validation: " + string(e.Outcome)
	}
	return fmt.Sprintf("token validation: %s: %v", e.Outcome, e.Err)
}

func (e *ValidationError) Unwrap() error { return e.Err }

func fail(o Outcome, format string, a ...any) error {
	return &ValidationError{Outcome: o, Err: fmt.Errorf(format, a...)}
}

// FailurePolicy decides what happens when a provider fails and no cached value younger
// than StaleGrace exists.
type FailurePolicy int

const (
	// FailClosed (default): the validation result is Unavailable.
	FailClosed FailurePolicy = iota
	// FailOpen: the revocation check is skipped (token treated as not revoked). A failed
	// role or namespace-context lookup never grants anything.
	FailOpen
)

// Defaults of TokenValidatorOptions.
const (
	DefaultRevocationTTL       = 300 * time.Second
	DefaultRolePermissionTTL   = 3600 * time.Second
	DefaultNamespaceContextTTL = 3600 * time.Second
	DefaultStaleGrace          = 600 * time.Second
	DefaultFetchTimeout        = 30 * time.Second
)

// TokenValidatorOptions configures a TokenValidator. Zero values select the defaults.
type TokenValidatorOptions struct {
	ExpectedIssuer   string // exact match when set
	ExpectedAudience string // must equal or be contained in the token's aud when set
	// RequirePermissionsClaim rejects a token without a permissions claim (JSON null counts as
	// present). IAM omits the claim on refresh and ID tokens, which share the access-token key;
	// access tokens always carry it (null for delegated tokens). Default false (backend-agnostic);
	// the IAM wrapper enables it.
	RequirePermissionsClaim bool

	RevocationTTL      time.Duration
	RolePermissionTTL   time.Duration
	NamespaceContextTTL time.Duration
	// StaleGrace is how long past its TTL a cached value may still be served while its
	// refresh fails: served while age (since the last successful fetch) < TTL + StaleGrace.
	StaleGrace time.Duration
	// FetchTimeout bounds every provider fetch, independent of the caller's context.
	FetchTimeout  time.Duration
	FailurePolicy FailurePolicy

	// Now is the clock used for cache TTL and stale grace only (default time.Now).
	Now func() time.Time
}

// ValidateOptions are the per-call options of Validate.
type ValidateOptions struct {
	// Permission, when set with a non-empty Resource, must be held by the token.
	Permission *Permission
	// Namespace is the namespace of the server doing the check: compared with the token's
	// extend_namespace and substituted for {namespace} in the requested resource.
	Namespace string
	// UserID is only substituted for {userId} in the requested resource.
	UserID string
	// AdditionalHeaders are made available to the providers through the context
	// (see AdditionalHeadersFrom), for example trace propagation.
	AdditionalHeaders http.Header
}

// TokenValidator validates access tokens locally: signature and times (JwtValidator),
// issuer/audience, revocation, namespace and permissions. It is safe for concurrent use.
type TokenValidator struct {
	jwt       *JwtValidator
	providers Providers
	opts      TokenValidatorOptions
	log       accelbyte.Logger

	revocation cell[*revocationState]

	mu    sync.Mutex
	roles map[string]*cell[[]Permission]
	nsCtx map[string]*cell[*NamespaceContext]
}

type revocationState struct {
	filter *BloomFilter
	users  map[string]int64
}

// NewTokenValidator creates a validator. log may be nil.
func NewTokenValidator(jwt *JwtValidator, p Providers, o TokenValidatorOptions, log accelbyte.Logger) *TokenValidator {
	if o.RevocationTTL <= 0 {
		o.RevocationTTL = DefaultRevocationTTL
	}
	if o.RolePermissionTTL <= 0 {
		o.RolePermissionTTL = DefaultRolePermissionTTL
	}
	if o.NamespaceContextTTL <= 0 {
		o.NamespaceContextTTL = DefaultNamespaceContextTTL
	}
	if o.StaleGrace <= 0 {
		o.StaleGrace = DefaultStaleGrace
	}
	if o.FetchTimeout <= 0 {
		o.FetchTimeout = DefaultFetchTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if log == nil {
		log = &noOpLogger{}
	}
	return &TokenValidator{
		jwt: jwt, providers: p, opts: o, log: log,
		roles: map[string]*cell[[]Permission]{},
		nsCtx: map[string]*cell[*NamespaceContext]{},
	}
}

// Validate checks token and returns its claims, or a *ValidationError (see Outcome).
// Order: signature/exp/iat, iss/aud, revocation (token, then user), namespace, permission.
func (v *TokenValidator) Validate(ctx context.Context, token string, o ValidateOptions) (*Claims, error) {
	if o.AdditionalHeaders != nil {
		ctx = WithAdditionalHeaders(ctx, o.AdditionalHeaders)
	}
	if v.jwt == nil {
		return nil, fail(Unauthenticated, "no jwt validator configured")
	}
	claims, err := v.jwt.ValidateClaims(ctx, token)
	if err != nil {
		return nil, &ValidationError{Outcome: Unauthenticated, Err: err}
	}
	if v.opts.ExpectedIssuer != "" && claims.Issuer != v.opts.ExpectedIssuer {
		return nil, fail(Unauthenticated, "issuer %q does not match the expected issuer", claims.Issuer)
	}
	if want := v.opts.ExpectedAudience; want != "" {
		found := false
		for _, a := range claims.Audience {
			if a == want {
				found = true
				break
			}
		}
		if !found {
			return nil, fail(Unauthenticated, "audience does not contain %q", want)
		}
	}
	if v.opts.RequirePermissionsClaim && !claims.HasPermissionsClaim {
		return nil, fail(Unauthenticated, "token is not an access token (no permissions claim)")
	}

	if err := v.checkRevocation(ctx, token, claims); err != nil {
		return nil, err
	}

	if claims.ExtendNamespace != "" && o.Namespace != "" && claims.ExtendNamespace != o.Namespace {
		return nil, fail(NamespaceMismatch, "token extend_namespace %q differs from server namespace %q", claims.ExtendNamespace, o.Namespace)
	}

	if o.Permission != nil && o.Permission.Resource != "" {
		if err := v.checkPermission(ctx, claims, o); err != nil {
			return nil, err
		}
	}
	return claims, nil
}

func (v *TokenValidator) checkRevocation(ctx context.Context, token string, claims *Claims) error {
	st, err := v.revocation.get(ctx, v, v.opts.RevocationTTL, "revocation list", func(ctx context.Context) (*revocationState, error) {
		if v.providers.Revocation == nil {
			return nil, errors.New("no revocation list provider configured")
		}
		rl, err := v.providers.Revocation.Get(ctx)
		if err != nil {
			return nil, err
		}
		if rl == nil {
			return nil, errors.New("revocation list provider returned nil")
		}
		f, err := NewBloomFilter(rl.Filter.M, rl.Filter.K, rl.Filter.Bits)
		if err != nil {
			return nil, err
		}
		users := make(map[string]int64, len(rl.RevokedUsers))
		for _, u := range rl.RevokedUsers {
			if prev, ok := users[u.ID]; !ok || u.RevokedAt > prev {
				users[u.ID] = u.RevokedAt
			}
		}
		return &revocationState{filter: f, users: users}, nil
	})
	if err != nil {
		if v.opts.FailurePolicy == FailOpen {
			// Reaching here means no usable list exists: never fetched (e.g. just after a restart) or past the stale grace.
			// A merely stale list is served by cell.get and logged there, so this line is the "checked against nothing" case.
			v.log.Warn("revocation list unavailable (never fetched or past stale grace); failing open, token NOT checked for revocation",
				accelbyte.LogField{Key: "error", Value: err.Error()})
			return nil
		}
		return &ValidationError{Outcome: Unavailable, Err: fmt.Errorf("revocation list: %w", err)}
	}
	if st.filter.MightContain(token) {
		return fail(TokenRevoked, "token is revoked")
	}
	if claims.Subject != "" {
		if at, ok := st.users[claims.Subject]; ok && at >= claims.IssuedAt {
			return fail(UserRevoked, "user is revoked")
		}
	}
	return nil
}

func (v *TokenValidator) checkPermission(ctx context.Context, claims *Claims, o ValidateOptions) error {
	if claims.Namespace == "" {
		return fail(InsufficientPermissions, "token namespace is empty")
	}
	wanted := replaceResource(o.Permission.Resource, o.Namespace, o.UserID)
	action := o.Permission.Action
	// The userId option is the only source for {userId} in the requested resource; an
	// unresolved placeholder must never match (not even a grant holding the same text).
	if strings.Contains(wanted, "{userId}") {
		return fail(InsufficientPermissions, "requested resource %s still contains {userId}; no userId option given", wanted)
	}

	ctxs := map[string]NamespaceContext{}
	nc, err := v.namespaceContext(ctx, claims.Namespace)
	if err != nil {
		if v.opts.FailurePolicy != FailOpen {
			return &ValidationError{Outcome: Unavailable, Err: fmt.Errorf("namespace context %q: %w", claims.Namespace, err)}
		}
		// As in Go v1, a failed context lookup fails the whole permission check; under
		// FailOpen that is a denial, never a grant.
		v.log.Warn("namespace context unavailable; permission denied (fail-open never grants)",
			accelbyte.LogField{Key: "namespace", Value: claims.Namespace},
			accelbyte.LogField{Key: "error", Value: err.Error()})
		return &ValidationError{Outcome: InsufficientPermissions, Err: fmt.Errorf("namespace context %q: %w", claims.Namespace, err)}
	} else if nc != nil {
		ctxs[claims.Namespace] = *nc
	}

	if matchPermissions(claims.Permissions, wanted, action, ctxs) {
		return nil
	}

	unavailable := false
	var lastErr error
	collect := func(perms []Permission, err error, role string) {
		if err != nil {
			unavailable, lastErr = true, err
			v.log.Warn("role permissions unavailable; role contributes no grant",
				accelbyte.LogField{Key: "role", Value: role},
				accelbyte.LogField{Key: "error", Value: err.Error()})
		}
	}

	// Entries need a subject (client-credentials tokens have none).
	if claims.Subject != "" && len(claims.NamespaceRoles) > 0 {
		var all []Permission
		for _, nr := range claims.NamespaceRoles {
			perms, err := v.rolePermissions(ctx, strings.TrimSuffix(nr.Namespace, "-"), nr.RoleID)
			collect(perms, err, nr.RoleID)
			for _, p := range perms {
				all = append(all, Permission{Resource: replaceResource(p.Resource, nr.Namespace, claims.Subject), Action: p.Action})
			}
		}
		if matchPermissions(all, wanted, action, ctxs) {
			return nil
		}
	}

	if len(claims.Roles) > 0 {
		var all []Permission
		for _, id := range claims.Roles {
			perms, err := v.rolePermissions(ctx, claims.Namespace, id)
			collect(perms, err, id)
			for _, p := range perms {
				all = append(all, Permission{Resource: replaceResource(p.Resource, claims.Namespace, claims.Subject), Action: p.Action})
			}
		}
		if matchPermissions(all, wanted, action, ctxs) {
			return nil
		}
	}

	if unavailable && v.opts.FailurePolicy != FailOpen {
		return &ValidationError{Outcome: Unavailable, Err: fmt.Errorf("role permissions: %w", lastErr)}
	}
	return fail(InsufficientPermissions, "permission %s (action %d) not granted", wanted, action)
}

func (v *TokenValidator) rolePermissions(ctx context.Context, namespace, roleID string) ([]Permission, error) {
	key := "override:" + namespace + ":" + roleID
	if namespace == "*" {
		key = "role:" + roleID
	}
	v.mu.Lock()
	c := v.roles[key]
	if c == nil {
		c = &cell[[]Permission]{}
		v.roles[key] = c
	}
	v.mu.Unlock()
	return c.get(ctx, v, v.opts.RolePermissionTTL, "role "+key, func(ctx context.Context) ([]Permission, error) {
		if v.providers.Roles == nil {
			return nil, errors.New("no role permission provider configured")
		}
		if namespace == "*" {
			return v.providers.Roles.GetRole(ctx, roleID)
		}
		return v.providers.Roles.GetRoleOverride(ctx, namespace, roleID)
	})
}

func (v *TokenValidator) namespaceContext(ctx context.Context, namespace string) (*NamespaceContext, error) {
	v.mu.Lock()
	c := v.nsCtx[namespace]
	if c == nil {
		c = &cell[*NamespaceContext]{}
		v.nsCtx[namespace] = c
	}
	v.mu.Unlock()
	return c.get(ctx, v, v.opts.NamespaceContextTTL, "namespace context "+namespace, func(ctx context.Context) (*NamespaceContext, error) {
		if v.providers.NamespaceContexts == nil {
			return nil, errors.New("no namespace context provider configured")
		}
		return v.providers.NamespaceContexts.Get(ctx, namespace)
	})
}

// cell caches one source with a TTL and runs at most one provider fetch at a time:
// concurrent callers share the in-flight fetch. Failures are never stored. The fetch runs
// detached from any single caller's cancellation but under FetchTimeout; each caller still
// honours its own ctx, and the in-flight slot is always cleared when the fetch finishes or
// times out (even if the provider ignores its context).
type cell[T any] struct {
	mu        sync.Mutex
	val       T
	has       bool
	fetchedAt time.Time
	inflight  *flight[T]
	joined    atomic.Int32 // callers that waited on a flight (test observability)
}

type flight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

type fetchResult[T any] struct {
	val T
	err error
}

func (c *cell[T]) get(ctx context.Context, v *TokenValidator, ttl time.Duration, what string, fetch func(context.Context) (T, error)) (T, error) {
	c.mu.Lock()
	if c.has && v.opts.Now().Sub(c.fetchedAt) < ttl {
		val := c.val
		c.mu.Unlock()
		return val, nil
	}
	fl := c.inflight
	if fl == nil {
		fl = &flight[T]{done: make(chan struct{})}
		c.inflight = fl
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), v.opts.FetchTimeout)
		go func() {
			defer cancel()
			res := make(chan fetchResult[T], 1) // buffered: a provider that outlives the timeout never blocks
			go func() {
				var r fetchResult[T]
				defer func() {
					if p := recover(); p != nil {
						r = fetchResult[T]{err: fmt.Errorf("provider panic: %v", p)}
					}
					res <- r
				}()
				r.val, r.err = fetch(fctx)
			}()
			var r fetchResult[T]
			select {
			case r = <-res:
			case <-fctx.Done():
				r.err = fmt.Errorf("provider fetch timed out after %s: %w", v.opts.FetchTimeout, fctx.Err())
			}
			c.mu.Lock()
			if r.err == nil {
				c.val, c.has, c.fetchedAt = r.val, true, v.opts.Now()
			}
			c.inflight = nil
			c.mu.Unlock()
			fl.val, fl.err = r.val, r.err
			close(fl.done)
		}()
	}
	c.mu.Unlock()
	c.joined.Add(1)

	var err error
	select {
	case <-fl.done:
		if fl.err == nil {
			return fl.val, nil
		}
		err = fl.err
	case <-ctx.Done():
		err = ctx.Err()
	}

	c.mu.Lock()
	stale, age, serve := c.val, v.opts.Now().Sub(c.fetchedAt), false
	if c.has && age < ttl+v.opts.StaleGrace {
		serve = true
	}
	c.mu.Unlock()
	if serve {
		v.log.Warn("refresh failed; serving stale cached value",
			accelbyte.LogField{Key: "source", Value: what},
			accelbyte.LogField{Key: "ageSeconds", Value: int(age.Seconds())},
			accelbyte.LogField{Key: "error", Value: err.Error()})
		return stale, nil
	}
	var zero T
	return zero, err
}
