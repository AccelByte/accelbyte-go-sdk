// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import (
	"encoding/base64"
	"testing"
)

func TestParseAccessTokenMalformed(t *testing.T) {
	f := loadFixtures(t)
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	cases := map[string]string{
		"empty":            f.token(t, "empty_string").JWT,
		"two_parts":        f.token(t, "malformed_two_parts").JWT,
		"four_parts":       "a.b.c.d",
		"non_base64":       "a.!!!.c",
		"non_json_payload": "a." + enc("not json") + ".c",
		"json_null":        "a." + enc("null") + ".c",
		"json_array":       "a." + enc("[1]") + ".c",
		"wrong_types":      "a." + enc(`{"permissions":"x"}`) + ".c",
	}
	for name, tok := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("panic: %v", r)
				}
			}()
			c, err := ParseAccessToken(tok)
			if err == nil || c != nil {
				t.Fatalf("want error and nil claims, got %+v, %v", c, err)
			}
		})
	}
}

func TestParseAccessTokenFields(t *testing.T) {
	f := loadFixtures(t)
	c, err := ParseAccessToken(f.token(t, "namespace_role_grant").JWT)
	if err != nil {
		t.Fatal(err)
	}
	if c.Namespace != "testns" || c.Subject != "user-0001" || c.ExpiresAt != 4102444800 || c.IssuedAt != 1700000000 ||
		c.ClientID != "client-0001" || c.Issuer != "https://iam.test.example" || len(c.Audience) != 1 ||
		len(c.NamespaceRoles) != 1 || c.NamespaceRoles[0] != (NamespaceRole{RoleID: "role-ns-1", Namespace: "testns"}) {
		t.Fatalf("unexpected claims %+v", c)
	}
	c, err = ParseAccessToken(f.token(t, "wildcard_grant").JWT)
	if err != nil || len(c.Permissions) != 1 || c.Permissions[0] != (Permission{Resource: "ADMIN:NAMESPACE:*:USER:*", Action: 6}) {
		t.Fatalf("permissions: %+v %v", c, err)
	}
	c, err = ParseAccessToken(f.token(t, "valid").JWT)
	if err != nil || c.ParentNamespace != "testpub" {
		t.Fatalf("parent namespace: %+v %v", c, err)
	}
	c, err = ParseAccessToken(f.token(t, "extend_namespace_mismatch").JWT)
	if err != nil || c.ExtendNamespace != "othergame" {
		t.Fatalf("extend namespace: %+v %v", c, err)
	}
}
