// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	basicmodels "github.com/AccelByte/accelbyte-go-sdk/services/basic/v2/models"
	iammodels "github.com/AccelByte/accelbyte-go-sdk/services/iam/v2/models"
)

// NewIamTokenValidator builds an auth.TokenValidator whose JWKS, revocation list, role permissions
// and namespace context come from the AGS IAM and Basic services behind sdk.
//
//   - JWKS and the revocation list use the client credentials of sdk (no token needed).
//   - Role and namespace-context lookups are admin calls and need a bearer token. When sdk holds
//     none at all, the provider logs in once with iam.New(sdk, opts...).OAuth2().LoginClient
//     (client credentials; the wrapper serialises concurrent logins) and then proceeds. A failed
//     login is returned as an error, never as an empty result, so the validator maps it to
//     Unavailable (or Insufficient permissions under FailOpen). A token the sdk already holds is
//     used as is, even if expired and not refreshable: the validator never logs in over it and
//     never replaces a user session; the admin call then fails and the validator reports
//     Unavailable. The client credentials need the permissions to
//     read roles and namespace context (ADMIN:ROLE [READ], ADMIN:NAMESPACE:{namespace}:NAMESPACE [READ]).
//   - Headers set with auth.WithAdditionalHeaders on the validation context (ValidateOptions.
//     AdditionalHeaders) are sent on every call, JWKS included, except Authorization, which is
//     never overridden. A header with several values is sent as one comma-joined value.
//
// The calls go through Client.Dispatch (like the wrapper JWKS fetch) rather than the generated
// operations: those cannot carry per-request headers, and the revocation list needs exact uint64
// bits and a revoked_at that may be a number or an RFC 3339 string. opts are passed to New for the
// lazy login (for example WithJWTValidation).
func NewIamTokenValidator(sdk *accelbyte.Client, o auth.TokenValidatorOptions, opts ...Option) (*auth.TokenValidator, error) {
	if sdk == nil {
		return nil, errors.New("iam: NewIamTokenValidator: sdk client must not be nil")
	}
	// Always on: a bool option cannot tell unset from false, so a caller cannot opt out.
	o.RequirePermissionsClaim = true
	c := newAPICaller(sdk, opts...)
	jwt := auth.NewJwtValidator(auth.NewJwksCacheFunc(func(ctx context.Context) (int, []byte, error) {
		resp, err := sdk.Dispatch(ctx, &accelbyte.Request{
			Method:  "GET",
			Path:    "/iam/v3/oauth/jwks",
			Headers: requestHeaders(ctx),
			Auth:    accelbyte.AuthNone,
		})
		if err != nil {
			return 0, nil, err
		}
		return resp.StatusCode, resp.Body, nil
	}, -1, sdk.Log()))
	p := auth.Providers{
		Revocation:        &revocationProvider{c: c},
		Roles:             &rolePermissionProvider{c: c},
		NamespaceContexts: &namespaceContextProvider{c: c},
	}
	return auth.NewTokenValidator(jwt, p, o, sdk.Log()), nil
}

// apiCaller sends the validator's GET requests.
type apiCaller struct {
	sdk   *accelbyte.Client
	login func(ctx context.Context) error // nil: no lazy login
}

// newAPICaller wires the lazy client-credentials login (one wrapper per validator).
func newAPICaller(sdk *accelbyte.Client, opts ...Option) *apiCaller {
	w := New(sdk, opts...)
	return &apiCaller{sdk: sdk, login: func(ctx context.Context) error {
		_, err := w.OAuth2().LoginClient(ctx)
		return err
	}}
}

// requestHeaders is Accept plus the additional headers of ctx (never Authorization).
func requestHeaders(ctx context.Context) map[string]string {
	headers := map[string]string{"Accept": "application/json"}
	for k, vals := range auth.AdditionalHeadersFrom(ctx) {
		if strings.EqualFold(k, "Authorization") {
			continue
		}
		headers[k] = strings.Join(vals, ", ")
	}
	return headers
}

// ensureToken makes sure the sdk holds a bearer token, logging in with client credentials only
// when no token is stored at all. A stored token, even an expired one, is never replaced: the
// request then fails (or the credential manager refreshes it) through the normal credential path.
func (c *apiCaller) ensureToken(ctx context.Context) error {
	creds := c.sdk.Credentials()
	if h, ok := creds.(accelbyte.TokenHolder); ok {
		if h.HasToken() {
			return nil
		}
	} else if _, err := creds.GetToken(ctx); err == nil {
		return nil
	}
	if c.login == nil {
		return errors.New("token validator: no admin token available and no login configured")
	}
	if err := c.login(ctx); err != nil {
		return fmt.Errorf("token validator: admin token login failed: %w", err)
	}
	if _, err := c.sdk.Credentials().GetToken(ctx); err != nil {
		return fmt.Errorf("token validator: admin token unavailable after login: %w", err)
	}
	return nil
}

// getJSON sends one GET through Dispatch with the provider context's additional headers and
// returns the 200 body. Any other status or transport failure is an error.
func (c *apiCaller) getJSON(ctx context.Context, authType accelbyte.AuthType, path string, pathParams map[string]string) ([]byte, error) {
	if authType == accelbyte.AuthBearer {
		if err := c.ensureToken(ctx); err != nil {
			return nil, err
		}
	}
	resp, err := c.sdk.Dispatch(ctx, &accelbyte.Request{
		Method:        "GET",
		Path:          path,
		PathParams:    pathParams,
		Headers:       requestHeaders(ctx),
		Auth:          authType,
		ExpectedCodes: []int{200},
	})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// revocationProvider serves GET /iam/v3/oauth/revocationlist.
type revocationProvider struct{ c *apiCaller }

type revocationBody struct {
	RevokedTokens *struct {
		M    *uint64  `json:"m"`
		K    uint64   `json:"k"`
		Bits []uint64 `json:"bits"`
	} `json:"revoked_tokens"`
	RevokedUsers []struct {
		ID        string          `json:"id"`
		RevokedAt json.RawMessage `json:"revoked_at"`
	} `json:"revoked_users"`
}

func (p *revocationProvider) Get(ctx context.Context) (*auth.RevocationList, error) {
	body, err := p.c.getJSON(ctx, accelbyte.AuthBasic, "/iam/v3/oauth/revocationlist", nil)
	if err != nil {
		return nil, err
	}
	var rb revocationBody
	if err := json.Unmarshal(body, &rb); err != nil {
		return nil, fmt.Errorf("token validator: decode revocation list: %w", err)
	}
	out := &auth.RevocationList{}
	if rb.RevokedTokens != nil {
		out.Filter = auth.BloomParams{M: rb.RevokedTokens.M, K: rb.RevokedTokens.K, Bits: rb.RevokedTokens.Bits}
	}
	for _, u := range rb.RevokedUsers {
		at, err := parseRevokedAt(u.RevokedAt)
		if err != nil {
			return nil, fmt.Errorf("token validator: revoked user %q: %w", u.ID, err)
		}
		out.RevokedUsers = append(out.RevokedUsers, auth.RevokedUser{ID: u.ID, RevokedAt: at})
	}
	return out, nil
}

// parseRevokedAt accepts epoch seconds (number) or an RFC 3339 string and returns epoch seconds.
func parseRevokedAt(raw json.RawMessage) (int64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return 0, errors.New("missing revoked_at")
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, err
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64); err == nil {
			return n, nil
		}
		t, err := time.Parse(time.RFC3339, str)
		if err != nil {
			return 0, fmt.Errorf("bad revoked_at %q: %w", str, err)
		}
		return t.Unix(), nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, err
	}
	if i, err := n.Int64(); err == nil {
		return i, nil
	}
	f, err := n.Float64()
	if err != nil {
		return 0, err
	}
	return int64(f), nil
}

// rolePermissionProvider serves the role (wildcard namespace) and role-override endpoints.
type rolePermissionProvider struct{ c *apiCaller }

func (p *rolePermissionProvider) GetRole(ctx context.Context, roleID string) ([]auth.Permission, error) {
	body, err := p.c.getJSON(ctx, accelbyte.AuthBearer, "/iam/v3/admin/roles/{roleId}", map[string]string{"roleId": roleID})
	if err != nil {
		return nil, err
	}
	var r iammodels.ModelRoleResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("token validator: decode role %q: %w", roleID, err)
	}
	perms := make([]auth.Permission, 0, len(r.Permissions))
	for _, x := range r.Permissions {
		if x != nil {
			perms = append(perms, auth.Permission{Resource: x.Resource, Action: int(x.Action)})
		}
	}
	return perms, nil
}

func (p *rolePermissionProvider) GetRoleOverride(ctx context.Context, namespace, roleID string) ([]auth.Permission, error) {
	body, err := p.c.getJSON(ctx, accelbyte.AuthBearer, "/iam/v3/admin/namespaces/{namespace}/roleoverride/{roleId}/permissions",
		map[string]string{"namespace": namespace, "roleId": roleID})
	if err != nil {
		return nil, err
	}
	var r iammodels.ModelRolePermissionResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("token validator: decode role override %q/%q: %w", namespace, roleID, err)
	}
	perms := make([]auth.Permission, 0, len(r.Permissions))
	for _, x := range r.Permissions {
		if x != nil {
			perms = append(perms, auth.Permission{Resource: x.Resource, Action: int(x.Action)})
		}
	}
	return perms, nil
}

// namespaceContextProvider serves GET /basic/v1/admin/namespaces/{namespace}/context.
type namespaceContextProvider struct{ c *apiCaller }

func (p *namespaceContextProvider) Get(ctx context.Context, namespace string) (*auth.NamespaceContext, error) {
	body, err := p.c.getJSON(ctx, accelbyte.AuthBearer, "/basic/v1/admin/namespaces/{namespace}/context", map[string]string{"namespace": namespace})
	if err != nil {
		return nil, err
	}
	var c basicmodels.NamespaceContext
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, fmt.Errorf("token validator: decode namespace context %q: %w", namespace, err)
	}
	deref := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	return &auth.NamespaceContext{
		Namespace:          deref(c.Namespace),
		Type:               deref(c.Type),
		PublisherNamespace: deref(c.PublisherNamespace),
		StudioNamespace:    deref(c.StudioNamespace),
	}, nil
}

var (
	_ auth.RevocationListProvider   = (*revocationProvider)(nil)
	_ auth.RolePermissionProvider   = (*rolePermissionProvider)(nil)
	_ auth.NamespaceContextProvider = (*namespaceContextProvider)(nil)
)
