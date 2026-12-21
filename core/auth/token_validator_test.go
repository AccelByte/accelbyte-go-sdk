// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeEnv implements all three providers from fixture data and counts calls.
type fakeEnv struct {
	mu    sync.Mutex
	tok   *fxToken
	state fxProviderState

	revCalls, roleCalls, ctxCalls atomic.Int32

	// gate, when set, blocks every provider call until closed.
	gate chan struct{}
	// roleOverride, when set, replaces the role answer.
	roleOverride func() ([]Permission, error)
	lastHeaders  atomic.Value // http.Header
}

func newFakeEnv(tok *fxToken) *fakeEnv {
	return &fakeEnv{tok: tok, state: fxProviderState{Revocation: "ok", Role: "ok", NamespaceContext: "ok"}}
}

func (e *fakeEnv) set(tok *fxToken, st fxProviderState) {
	e.mu.Lock()
	e.tok, e.state = tok, st
	e.mu.Unlock()
}

func (e *fakeEnv) snapshot() (*fxToken, fxProviderState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tok, e.state
}

func (e *fakeEnv) wait() {
	if e.gate != nil {
		<-e.gate
	}
}

func toPerms(in []fxPerm) []Permission {
	out := make([]Permission, len(in))
	for i, p := range in {
		out[i] = Permission{Resource: p.Resource, Action: p.Action}
	}
	return out
}

func (e *fakeEnv) Get(ctx context.Context) (*RevocationList, error) {
	e.revCalls.Add(1)
	e.lastHeaders.Store(AdditionalHeadersFrom(ctx))
	e.wait()
	tok, st := e.snapshot()
	if st.Revocation != "ok" {
		return nil, errors.New("revocation down")
	}
	rl := &RevocationList{Filter: BloomParams{M: tok.RevocationList.Bloom.M, K: tok.RevocationList.Bloom.K, Bits: tok.RevocationList.Bloom.Bits}}
	for _, u := range tok.RevocationList.RevokedUsers {
		rl.RevokedUsers = append(rl.RevokedUsers, RevokedUser{ID: u.ID, RevokedAt: u.RevokedAt})
	}
	return rl, nil
}

func (e *fakeEnv) GetRole(ctx context.Context, roleID string) ([]Permission, error) {
	return e.role(ctx, "role", "", roleID)
}

func (e *fakeEnv) GetRoleOverride(ctx context.Context, namespace, roleID string) ([]Permission, error) {
	return e.role(ctx, "override", namespace, roleID)
}

func (e *fakeEnv) role(_ context.Context, kind, namespace, roleID string) ([]Permission, error) {
	e.roleCalls.Add(1)
	e.wait()
	if e.roleOverride != nil {
		return e.roleOverride()
	}
	tok, st := e.snapshot()
	if st.Role != "ok" {
		return nil, errors.New("role down")
	}
	for _, r := range tok.RolePermissions {
		if r.Kind == kind && r.RoleID == roleID && (kind == "role" || deref(r.Namespace) == namespace) {
			return toPerms(r.Permissions), nil
		}
	}
	return nil, fmt.Errorf("role %s/%s not in fixture", namespace, roleID)
}

type fakeNsEnv struct{ *fakeEnv }

func (e fakeNsEnv) Get(_ context.Context, namespace string) (*NamespaceContext, error) {
	e.ctxCalls.Add(1)
	e.wait()
	tok, st := e.snapshot()
	if st.NamespaceContext != "ok" {
		return nil, errors.New("namespace context down")
	}
	for _, c := range tok.NamespaceContexts {
		if c.Namespace == namespace {
			return &NamespaceContext{Namespace: c.Namespace, Type: c.Type, PublisherNamespace: c.PublisherNamespace, StudioNamespace: c.StudioNamespace}, nil
		}
	}
	return nil, fmt.Errorf("namespace %s not in fixture", namespace)
}

// revocation and namespace-context providers share the name Get, so the env itself is the
// revocation provider and fakeNsEnv the namespace-context provider.
func (e *fakeEnv) providers() Providers {
	return Providers{Revocation: e, Roles: e, NamespaceContexts: fakeNsEnv{e}}
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func newJwt(t *testing.T, f *fixtures) *JwtValidator {
	t.Helper()
	cache := NewJwksCacheFunc(func(ctx context.Context) (int, []byte, error) {
		return http.StatusOK, f.JWKS, nil
	}, time.Hour, nil)
	return NewJwtValidator(cache)
}

func policyOf(s string) FailurePolicy {
	if s == "FailOpen" {
		return FailOpen
	}
	return FailClosed
}

func validateOptsOf(tok *fxToken) ValidateOptions {
	o := ValidateOptions{Namespace: deref(tok.Options.Namespace), UserID: deref(tok.Options.UserID)}
	if tok.Options.Permission != nil {
		o.Permission = &Permission{Resource: tok.Options.Permission.Resource, Action: tok.Options.Permission.Action}
	}
	return o
}

func outcomeOf(err error) Outcome {
	if err == nil {
		return Ok
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		return ve.Outcome
	}
	return Outcome("not-a-ValidationError: " + err.Error())
}

func TestTokenOutcomes(t *testing.T) {
	f := loadFixtures(t)
	for i := range f.Tokens {
		tok := &f.Tokens[i]
		t.Run(tok.Name, func(t *testing.T) {
			env := newFakeEnv(tok)
			o := TokenValidatorOptions{}
			if tok.ValidatorOptions.ExpectedIssuer != nil {
				o.ExpectedIssuer = *tok.ValidatorOptions.ExpectedIssuer
			}
			if tok.ValidatorOptions.ExpectedAudience != nil {
				o.ExpectedAudience = *tok.ValidatorOptions.ExpectedAudience
			}
			o.RequirePermissionsClaim = tok.ValidatorOptions.RequirePermissionsClaim
			v := NewTokenValidator(newJwt(t, f), env.providers(), o, nil)
			claims, err := v.Validate(context.Background(), tok.JWT, validateOptsOf(tok))
			if got := outcomeOf(err); string(got) != tok.Expected {
				t.Fatalf("outcome = %s (err %v), want %s", got, err, tok.Expected)
			}
			if tok.Expected == "Ok" && claims == nil {
				t.Fatal("Ok without claims")
			}
			if tok.Expected != "Ok" && claims != nil {
				t.Fatal("claims returned with an error")
			}
		})
	}
}

func TestFailureMatrix(t *testing.T) {
	f := loadFixtures(t)
	base := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	for _, fc := range f.FailureCases {
		t.Run(fc.Name, func(t *testing.T) {
			clock := &fakeClock{t: base}
			env := newFakeEnv(f.token(t, fc.Steps[0].Token))
			o := TokenValidatorOptions{
				RevocationTTL:       time.Duration(fc.Config.RevocationTTLSeconds) * time.Second,
				RolePermissionTTL:   time.Duration(fc.Config.RolePermissionTTLSeconds) * time.Second,
				NamespaceContextTTL: time.Duration(fc.Config.NamespaceContextTTLSeconds) * time.Second,
				StaleGrace:          time.Duration(fc.Config.StaleGraceSeconds) * time.Second,
				FailurePolicy:       policyOf(fc.Config.FailurePolicy),
				Now:                 clock.Now,
			}
			v := NewTokenValidator(newJwt(t, f), env.providers(), o, nil)
			for si, st := range fc.Steps {
				tok := f.token(t, st.Token)
				env.set(tok, st.Providers)
				clock.Set(base.Add(time.Duration(st.AtSeconds) * time.Second))
				_, err := v.Validate(context.Background(), tok.JWT, validateOptsOf(tok))
				if got := outcomeOf(err); string(got) != st.Expected {
					t.Fatalf("step %d (t=%ds): outcome = %s (err %v), want %s", si, st.AtSeconds, got, err, st.Expected)
				}
				if c := st.CumulativeCallCounts; c != nil {
					if got := (fxCallCounts{int(env.revCalls.Load()), int(env.roleCalls.Load()), int(env.ctxCalls.Load())}); got != *c {
						t.Fatalf("step %d: cumulative calls = %+v, want %+v", si, got, *c)
					}
				}
			}
		})
	}
}

func TestSingleFlightUnderConcurrency(t *testing.T) {
	f := loadFixtures(t)
	tok := f.token(t, "role_claim_grant")
	env := newFakeEnv(tok)
	env.gate = make(chan struct{})
	v := NewTokenValidator(newJwt(t, f), env.providers(), TokenValidatorOptions{}, nil)

	const n = 50
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := v.Validate(context.Background(), tok.JWT, validateOptsOf(tok))
			errs <- err
		}()
	}
	// Release the provider only once every caller is blocked on the one shared revocation
	// fetch (the cell counts callers that joined a flight), so the test cannot pass vacuously.
	deadline := time.Now().Add(10 * time.Second)
	for v.revocation.joined.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d callers joined the revocation fetch", v.revocation.joined.Load(), n)
		}
		time.Sleep(time.Millisecond)
	}
	// The fetch goroutine may not have entered the provider yet: wait (bounded) until it has.
	for env.revCalls.Load() < 1 {
		if time.Now().After(deadline) {
			t.Fatal("revocation provider never entered")
		}
		time.Sleep(time.Millisecond)
	}
	// The later sources are consulted one after the other; open the gate for good.
	close(env.gate)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("deadlock: validate calls did not finish")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("validate: %v", err)
		}
	}
	if r, ro, c := env.revCalls.Load(), env.roleCalls.Load(), env.ctxCalls.Load(); r != 1 || ro != 1 || c != 1 {
		t.Fatalf("provider calls revocation=%d role=%d context=%d, want 1/1/1", r, ro, c)
	}
}

func TestWaiterHonoursOwnContext(t *testing.T) {
	f := loadFixtures(t)
	tok := f.token(t, "valid")
	env := newFakeEnv(tok)
	env.gate = make(chan struct{})
	defer close(env.gate)
	v := NewTokenValidator(newJwt(t, f), env.providers(), TokenValidatorOptions{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := v.Validate(ctx, tok.JWT, validateOptsOf(tok))
	if got := outcomeOf(err); got != Unavailable {
		t.Fatalf("outcome = %s (%v), want Unavailable", got, err)
	}
}

func TestNoEmptyRoleCaching(t *testing.T) {
	f := loadFixtures(t)
	tok := f.token(t, "role_claim_grant")
	clock := &fakeClock{t: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)}
	env := newFakeEnv(tok)
	v := NewTokenValidator(newJwt(t, f), env.providers(), TokenValidatorOptions{FailurePolicy: FailOpen, Now: clock.Now}, nil)

	// A failing provider is never stored as an empty role.
	env.set(tok, fxProviderState{Revocation: "ok", Role: "error", NamespaceContext: "ok"})
	_, err := v.Validate(context.Background(), tok.JWT, validateOptsOf(tok))
	if got := outcomeOf(err); got != InsufficientPermissions {
		t.Fatalf("down: %s (%v)", got, err)
	}
	env.set(tok, fxProviderState{Revocation: "ok", Role: "ok", NamespaceContext: "ok"})
	if _, err := v.Validate(context.Background(), tok.JWT, validateOptsOf(tok)); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
	if n := env.roleCalls.Load(); n != 2 {
		t.Fatalf("role calls = %d, want 2", n)
	}

	// A successful empty answer lives for the TTL only, not forever.
	env2 := newFakeEnv(tok)
	env2.roleOverride = func() ([]Permission, error) { return nil, nil }
	v2 := NewTokenValidator(newJwt(t, f), env2.providers(), TokenValidatorOptions{Now: clock.Now}, nil)
	if _, err := v2.Validate(context.Background(), tok.JWT, validateOptsOf(tok)); outcomeOf(err) != InsufficientPermissions {
		t.Fatalf("empty role: %v", err)
	}
	env2.roleOverride = nil
	clock.Set(clock.Now().Add(2 * time.Hour))
	if _, err := v2.Validate(context.Background(), tok.JWT, validateOptsOf(tok)); err != nil {
		t.Fatalf("after TTL the empty role must be refetched: %v", err)
	}
}

func TestAdditionalHeadersReachProviders(t *testing.T) {
	f := loadFixtures(t)
	tok := f.token(t, "valid")
	env := newFakeEnv(tok)
	v := NewTokenValidator(newJwt(t, f), env.providers(), TokenValidatorOptions{}, nil)
	o := validateOptsOf(tok)
	o.AdditionalHeaders = http.Header{"Traceparent": {"00-abc"}}
	if _, err := v.Validate(context.Background(), tok.JWT, o); err != nil {
		t.Fatal(err)
	}
	h, _ := env.lastHeaders.Load().(http.Header)
	if h.Get("Traceparent") != "00-abc" {
		t.Fatalf("headers not forwarded: %v", h)
	}
}

func TestValidationErrorUnwrap(t *testing.T) {
	cause := errors.New("boom")
	err := fmt.Errorf("wrapped: %w", &ValidationError{Outcome: Unavailable, Err: cause})
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Outcome != Unavailable || !errors.Is(err, cause) {
		t.Fatalf("errors.As/Is failed: %v", err)
	}
}

func TestValidateClaimsMatchesValidate(t *testing.T) {
	f := loadFixtures(t)
	j := newJwt(t, f)
	for _, name := range []string{"valid", "expired", "bad_signature", "wildcard_grant"} {
		tok := f.token(t, name)
		jc, err1 := j.Validate(context.Background(), tok.JWT)
		cl, err2 := j.ValidateClaims(context.Background(), tok.JWT)
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("%s: Validate err %v, ValidateClaims err %v", name, err1, err2)
		}
		if err1 == nil && (jc.Sub != cl.Subject || jc.Namespace != cl.Namespace || jc.Exp != cl.ExpiresAt) {
			t.Fatalf("%s: mismatch %+v vs %+v", name, jc, cl)
		}
	}
}

// hungProvider is a revocation provider whose first call blocks (optionally ignoring its
// context); later calls answer from the wrapped fixture env.
type hungProvider struct {
	env       *fakeEnv
	ignoreCtx bool
	calls     atomic.Int32
	release   chan struct{}
}

func (h *hungProvider) Get(ctx context.Context) (*RevocationList, error) {
	if h.calls.Add(1) == 1 {
		if h.ignoreCtx {
			<-h.release
		} else {
			<-ctx.Done()
		}
		return nil, errors.New("hung provider gave up")
	}
	return h.env.Get(ctx)
}

func TestHungProviderTimesOutAndRecovers(t *testing.T) {
	for _, ignore := range []bool{false, true} {
		t.Run(fmt.Sprintf("ignoreCtx=%v", ignore), func(t *testing.T) {
			f := loadFixtures(t)
			tok := f.token(t, "valid")
			env := newFakeEnv(tok)
			h := &hungProvider{env: env, ignoreCtx: ignore, release: make(chan struct{})}
			defer close(h.release)
			p := env.providers()
			p.Revocation = h
			v := NewTokenValidator(newJwt(t, f), p, TokenValidatorOptions{FetchTimeout: 50 * time.Millisecond}, nil)

			start := time.Now()
			_, err := v.Validate(context.Background(), tok.JWT, validateOptsOf(tok))
			if got := outcomeOf(err); got != Unavailable {
				t.Fatalf("hung provider: %s (%v), want Unavailable", got, err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("validate took %s", d)
			}
			// The slot was cleared: a later call reaches the (now working) provider.
			if _, err := v.Validate(context.Background(), tok.JWT, validateOptsOf(tok)); err != nil {
				t.Fatalf("no recovery after timeout: %v", err)
			}
			if h.calls.Load() != 2 {
				t.Fatalf("provider calls = %d, want 2", h.calls.Load())
			}
		})
	}
}
