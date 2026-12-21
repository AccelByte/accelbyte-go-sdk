// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Action bits of Permission.Action.
const (
	ActionCreate = 1
	ActionRead   = 2
	ActionUpdate = 4
	ActionDelete = 8
)

// Permission is a resource pattern with an action bitmask.
type Permission struct {
	Resource string `json:"Resource"`
	Action   int    `json:"Action"`
}

// NamespaceRole is a role granted in a namespace ("*" = all namespaces).
type NamespaceRole struct {
	RoleID    string `json:"roleId"`
	Namespace string `json:"namespace"`
}

// Claims is the decoded access token payload.
type Claims struct {
	Namespace       string          `json:"namespace"`
	ParentNamespace string          `json:"parent_namespace"`
	Subject         string          `json:"sub"`
	JTI             string          `json:"jti"`
	IssuedAt        int64           `json:"-"`
	ExpiresAt       int64           `json:"-"`
	Roles           []string        `json:"roles"`
	Permissions     []Permission    `json:"permissions"`
	NamespaceRoles  []NamespaceRole `json:"namespace_roles"`
	ExtendNamespace string          `json:"extend_namespace"`
	Scope           string          `json:"scope"`
	ClientID        string          `json:"client_id"`
	Issuer          string          `json:"iss"`
	Audience        []string        `json:"-"`

	// HasPermissionsClaim is true when the payload has a `permissions` key at all (JSON null
	// counts). IAM omits it on refresh and ID tokens; access tokens always carry it.
	HasPermissionsClaim bool `json:"-"`
}

type claimsWire struct {
	Claims
	Iat float64       `json:"iat"`
	Exp float64       `json:"exp"`
	Aud stringOrSlice `json:"aud"`
}

// ParseAccessToken decodes the payload of a JWT without verifying the signature.
// It never panics; malformed input returns an error.
func ParseAccessToken(token string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("access token: expected 3 dot-separated parts")
	}
	return parseClaimsPayload(parts[1])
}

func parseClaimsPayload(payloadB64 string) (*Claims, error) {
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(payloadB64, "="))
	if err != nil {
		return nil, fmt.Errorf("access token: payload base64: %w", err)
	}
	return parseClaimsJSON(payload)
}

func parseClaimsJSON(payload []byte) (*Claims, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return nil, errors.New("access token: payload is not a JSON object")
	}
	var w claimsWire
	if err := json.Unmarshal(payload, &w); err != nil {
		return nil, fmt.Errorf("access token: payload json: %w", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(payload, &keys); err != nil {
		return nil, fmt.Errorf("access token: payload json: %w", err)
	}
	_, hasPermissions := keys["permissions"]
	c := w.Claims
	c.HasPermissionsClaim = hasPermissions
	c.IssuedAt = int64(w.Iat)
	c.ExpiresAt = int64(w.Exp)
	c.Audience = []string(w.Aud)
	return &c, nil
}
