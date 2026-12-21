// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
)

const tokenJSON = `{"access_token":"lazy-at","token_type":"Bearer","expires_in":3600,"refresh_token":"","refresh_expires_in":0,"scope":"commerce","namespace":"ns","user_id":"","permissions":[]}`

func TestLazyLoginWhenNoToken(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/oauth/token":    tokenJSON,
		"/iam/v4/oauth/token":    tokenJSON,
		"/iam/v3/admin/roles/r1": `{"permissions":[{"resource":"A","action":1}]}`,
	}}
	c := newAPICaller(tvClient(t, f, false), WithJWTValidation(false))
	perms, err := (&rolePermissionProvider{c: c}).GetRole(context.Background(), "r1")
	if err != nil || len(perms) != 1 {
		t.Fatalf("%v %v", perms, err)
	}
	if got := f.last("/iam/v3/admin/roles/r1").Header.Get("Authorization"); got != "Bearer lazy-at" {
		t.Fatalf("auth: %q", got)
	}
	tok := f.last("/iam/v4/oauth/token")
	if tok == nil || !strings.HasPrefix(tok.Header.Get("Authorization"), "Basic ") {
		t.Fatalf("login request: %v", tok)
	}
}

func TestLazyLoginConcurrentSingleGrant(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/oauth/token":    tokenJSON,
		"/iam/v4/oauth/token":    tokenJSON,
		"/iam/v3/admin/roles/r1": `{"permissions":[]}`,
	}}
	c := newAPICaller(tvClient(t, f, false), WithJWTValidation(false))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := (&rolePermissionProvider{c: c}).GetRole(context.Background(), "r1"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	grants := 0
	f.mu.Lock()
	for _, r := range f.seen {
		if strings.HasSuffix(r.URL.Path, "/oauth/token") {
			grants++
		}
	}
	f.mu.Unlock()
	if grants != 1 {
		t.Fatalf("grants = %d, want 1", grants)
	}
}

func TestExistingTokenIsNotReplaced(t *testing.T) {
	f := &tvHTTP{body: map[string]string{"/iam/v3/admin/roles/r1": `{"permissions":[]}`}}
	c := newAPICaller(tvClient(t, f, true), WithJWTValidation(false))
	if _, err := (&rolePermissionProvider{c: c}).GetRole(context.Background(), "r1"); err != nil {
		t.Fatal(err)
	}
	if f.last("/iam/v4/oauth/token") != nil {
		t.Fatal("must not log in when a token is held")
	}
}

func TestHeldExpiredTokenIsNeverReplacedNorLoggedOver(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/oauth/token":    tokenJSON,
		"/iam/v4/oauth/token":    tokenJSON,
		"/iam/v3/admin/roles/r1": `{"permissions":[]}`,
	}}
	c := tvClient(t, f, false)
	if err := c.Credentials().StoreToken(&accelbyte.TokenData{AccessToken: "old-at", ExpiresIn: 60, IssuedAt: time.Now().Add(-2 * time.Hour), TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	api := newAPICaller(c, WithJWTValidation(false))
	perms, err := (&rolePermissionProvider{c: api}).GetRole(context.Background(), "r1")
	if err == nil || perms != nil {
		t.Fatalf("expected an error for a held expired token, got %v %v", perms, err)
	}
	if f.last("/iam/v3/oauth/token") != nil || f.last("/iam/v4/oauth/token") != nil {
		t.Fatal("must not log in over a held token")
	}
	if f.last("/iam/v3/admin/roles/r1") != nil {
		t.Fatal("no admin request with an expired token")
	}
}

func TestLazyLoginFailureIsError(t *testing.T) {
	f := &tvHTTP{
		status: map[string]int{"/iam/v3/oauth/token": 401, "/iam/v4/oauth/token": 401},
		body:   map[string]string{"/iam/v3/oauth/token": `{"error":"invalid_client"}`, "/iam/v4/oauth/token": `{"error":"invalid_client"}`, "/iam/v3/admin/roles/r1": `{"permissions":[]}`},
	}
	c := newAPICaller(tvClient(t, f, false), WithJWTValidation(false))
	perms, err := (&rolePermissionProvider{c: c}).GetRole(context.Background(), "r1")
	if err == nil || perms != nil || !strings.Contains(err.Error(), "login failed") {
		t.Fatalf("%v %v", perms, err)
	}
	if f.last("/iam/v3/admin/roles/r1") != nil {
		t.Fatal("no admin request after failed login")
	}
}

func TestRevokedAtErrors(t *testing.T) {
	for name, user := range map[string]string{
		"missing":    `{"id":"u1"}`,
		"null":       `{"id":"u1","revoked_at":null}`,
		"unparsable": `{"id":"u1","revoked_at":"yesterday"}`,
		"object":     `{"id":"u1","revoked_at":{"a":1}}`,
	} {
		f := &tvHTTP{body: map[string]string{
			"/iam/v3/oauth/revocationlist": `{"revoked_tokens":{"k":1,"bits":[]},"revoked_users":[` + user + `]}`,
		}}
		rl, err := (&revocationProvider{c: tvCall(tvClient(t, f, false))}).Get(context.Background())
		if err == nil || rl != nil {
			t.Fatalf("%s: want error, got %+v %v", name, rl, err)
		}
	}
}

func TestRevokedAtNumericString(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/oauth/revocationlist": `{"revoked_tokens":{"k":1,"bits":[]},"revoked_users":[{"id":"u1","revoked_at":"1764583200"},{"id":"u2","revoked_at":"2026-12-01T10:00:00.123456Z"}]}`,
	}}
	rl, err := (&revocationProvider{c: tvCall(tvClient(t, f, false))}).Get(context.Background())
	if err != nil || rl.RevokedUsers[0].RevokedAt != 1764583200 || rl.RevokedUsers[1].RevokedAt != time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("%+v %v", rl, err)
	}
}

func TestAuthorizationInAdditionalHeadersDoesNotOverride(t *testing.T) {
	f := &tvHTTP{body: map[string]string{
		"/iam/v3/admin/roles/r1":       `{"permissions":[]}`,
		"/iam/v3/oauth/revocationlist": `{"revoked_tokens":{"k":1,"bits":[]},"revoked_users":[]}`,
	}}
	c := tvClient(t, f, true)
	ctx := auth.WithAdditionalHeaders(context.Background(), http.Header{"Authorization": []string{"Bearer evil"}, "authorization": []string{"Bearer evil2"}})
	if _, err := (&rolePermissionProvider{c: tvCall(c)}).GetRole(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if got := f.last("/iam/v3/admin/roles/r1").Header.Get("Authorization"); got != "Bearer admin-at" {
		t.Fatalf("bearer overridden: %q", got)
	}
	if _, err := (&revocationProvider{c: tvCall(c)}).Get(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.last("/iam/v3/oauth/revocationlist").Header.Get("Authorization"); !strings.HasPrefix(got, "Basic ") {
		t.Fatalf("basic overridden: %q", got)
	}
	if h := requestHeaders(ctx); len(h) != 1 {
		t.Fatalf("Authorization must be dropped from forwarded headers: %v", h)
	}
}

func TestTransportErrorIsError(t *testing.T) {
	boom := errors.New("connection reset")
	f := &tvHTTP{errs: map[string]error{
		"/iam/v3/oauth/revocationlist":         boom,
		"/iam/v3/admin/roles/r1":               boom,
		"/basic/v1/admin/namespaces/n/context": boom,
	}}
	c := tvClient(t, f, true)
	if rl, err := (&revocationProvider{c: tvCall(c)}).Get(context.Background()); err == nil || rl != nil {
		t.Fatalf("revocation: %v %v", rl, err)
	}
	if p, err := (&rolePermissionProvider{c: tvCall(c)}).GetRole(context.Background(), "r1"); err == nil || p != nil {
		t.Fatalf("role: %v %v", p, err)
	}
	if nc, err := (&namespaceContextProvider{c: tvCall(c)}).Get(context.Background(), "n"); err == nil || nc != nil {
		t.Fatalf("ctx: %v %v", nc, err)
	}
}

func TestRoleOverrideErrorStatuses(t *testing.T) {
	path := "/iam/v3/admin/namespaces/n/roleoverride/r1/permissions"
	for _, code := range []int{404, 500} {
		f := &tvHTTP{status: map[string]int{path: code}, body: map[string]string{path: `{"errorCode":20021}`}}
		p, err := (&rolePermissionProvider{c: tvCall(tvClient(t, f, true))}).GetRoleOverride(context.Background(), "n", "r1")
		if err == nil || p != nil {
			t.Fatalf("status %d: %v %v", code, p, err)
		}
	}
}

// ---- end to end with the shared core fixtures ----

type e2ePerm struct {
	Resource string `json:"resource"`
	Action   int    `json:"action"`
}

type e2eFixture struct {
	JWKS   json.RawMessage `json:"jwks"`
	Tokens []struct {
		Name             string `json:"name"`
		JWT              string `json:"jwt"`
		ValidatorOptions struct {
			ExpectedIssuer          *string `json:"expectedIssuer"`
			ExpectedAudience        *string `json:"expectedAudience"`
			RequirePermissionsClaim bool    `json:"requirePermissionsClaim"`
		} `json:"validatorOptions"`
		Options struct {
			Permission *e2ePerm `json:"permission"`
			Namespace  *string  `json:"namespace"`
			UserID     *string  `json:"userId"`
		} `json:"options"`
		RevocationList struct {
			Bloom struct {
				M    *uint64  `json:"m"`
				K    uint64   `json:"k"`
				Bits []uint64 `json:"bits"`
			} `json:"bloom"`
			RevokedUsers []struct {
				ID        string `json:"id"`
				RevokedAt int64  `json:"revokedAt"`
			} `json:"revokedUsers"`
		} `json:"revocationList"`
		RolePermissions []struct {
			Kind        string    `json:"kind"`
			Namespace   *string   `json:"namespace"`
			RoleID      string    `json:"roleId"`
			Permissions []e2ePerm `json:"permissions"`
		} `json:"rolePermissions"`
		NamespaceContexts []json.RawMessage `json:"namespaceContexts"`
		Expected          string            `json:"expected"`
	} `json:"tokens"`
}

func TestEndToEndWithSharedFixtures(t *testing.T) {
	raw, err := os.ReadFile("../../core/auth/testdata/token-validation-fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	// JWTs are stored with '~' in place of '.' (secret scanners flag JWT-shaped literals); restore them.
	raw = bytes.ReplaceAll(raw, []byte("~"), []byte("."))
	var fx e2eFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	cases := map[string]bool{"valid": true, "namespace_role_grant": true, "revoked_token": true, "revoked_user": true, "no_permission": true, "wildcard_grant": true}
	ran := 0
	for _, tk := range fx.Tokens {
		if !cases[tk.Name] {
			continue
		}
		ran++
		t.Run(tk.Name, func(t *testing.T) {
			users := []any{}
			for _, u := range tk.RevocationList.RevokedUsers {
				users = append(users, map[string]any{"id": u.ID, "revoked_at": time.Unix(u.RevokedAt, 0).UTC().Format(time.RFC3339)})
			}
			rlJSON, _ := json.Marshal(map[string]any{
				"revoked_tokens": map[string]any{"m": tk.RevocationList.Bloom.M, "k": tk.RevocationList.Bloom.K, "bits": tk.RevocationList.Bloom.Bits},
				"revoked_users":  users,
			})
			f := &tvHTTP{body: map[string]string{
				"/iam/v3/oauth/jwks":           string(fx.JWKS),
				"/iam/v3/oauth/revocationlist": string(rlJSON),
				"/iam/v3/oauth/token":          tokenJSON,
				"/iam/v4/oauth/token":          tokenJSON,
			}}
			for _, r := range tk.RolePermissions {
				perms := []map[string]any{}
				for _, p := range r.Permissions {
					perms = append(perms, map[string]any{"resource": p.Resource, "action": p.Action})
				}
				b, _ := json.Marshal(map[string]any{"permissions": perms})
				if r.Kind == "role" {
					f.body["/iam/v3/admin/roles/"+r.RoleID] = string(b)
				} else {
					f.body["/iam/v3/admin/namespaces/"+*r.Namespace+"/roleoverride/"+r.RoleID+"/permissions"] = string(b)
				}
			}
			for _, nc := range tk.NamespaceContexts {
				var m struct {
					Namespace string `json:"namespace"`
				}
				_ = json.Unmarshal(nc, &m)
				f.body["/basic/v1/admin/namespaces/"+m.Namespace+"/context"] = string(nc)
			}
			opts := auth.TokenValidatorOptions{}
			if tk.ValidatorOptions.ExpectedIssuer != nil {
				opts.ExpectedIssuer = *tk.ValidatorOptions.ExpectedIssuer
			}
			if tk.ValidatorOptions.ExpectedAudience != nil {
				opts.ExpectedAudience = *tk.ValidatorOptions.ExpectedAudience
			}
			opts.RequirePermissionsClaim = tk.ValidatorOptions.RequirePermissionsClaim
			// No token held: the validator logs in lazily for the admin calls.
			v, err := NewIamTokenValidator(tvClient(t, f, false), opts, WithJWTValidation(false))
			if err != nil {
				t.Fatal(err)
			}
			vo := auth.ValidateOptions{AdditionalHeaders: http.Header{"X-Trace": []string{"e2e"}}}
			if p := tk.Options.Permission; p != nil {
				vo.Permission = &auth.Permission{Resource: p.Resource, Action: p.Action}
			}
			if tk.Options.Namespace != nil {
				vo.Namespace = *tk.Options.Namespace
			}
			if tk.Options.UserID != nil {
				vo.UserID = *tk.Options.UserID
			}
			_, verr := v.Validate(context.Background(), tk.JWT, vo)
			got := "Ok"
			if verr != nil {
				var ve *auth.ValidationError
				if !errors.As(verr, &ve) {
					t.Fatalf("unexpected error type: %v", verr)
				}
				got = string(ve.Outcome)
			}
			if got != tk.Expected {
				t.Fatalf("outcome = %s (%v), want %s", got, verr, tk.Expected)
			}
			for _, p := range []string{"/iam/v3/oauth/jwks", "/iam/v3/oauth/revocationlist"} {
				if r := f.last(p); r == nil || r.Header.Get("X-Trace") != "e2e" {
					t.Fatalf("%s must carry additional headers: %v", p, r)
				}
			}
		})
	}
	if ran != len(cases) {
		t.Fatalf("ran %d fixture tokens, want %d", ran, len(cases))
	}
}
