// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import "testing"

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestPermissionCases(t *testing.T) {
	for _, c := range loadFixtures(t).PermissionCases {
		t.Run(c.Name, func(t *testing.T) {
			ctxs := map[string]NamespaceContext{}
			if c.NamespaceContext != nil {
				ctxs[c.TokenNamespace] = NamespaceContext{
					Namespace:          c.NamespaceContext.Namespace,
					Type:               c.NamespaceContext.Type,
					PublisherNamespace: c.NamespaceContext.PublisherNamespace,
					StudioNamespace:    c.NamespaceContext.StudioNamespace,
				}
			}
			wanted := replaceResource(c.WantedResource, deref(c.Namespace), deref(c.UserID))
			got := matchPermissions([]Permission{{Resource: c.GrantedResource, Action: c.GrantedAction}}, wanted, c.WantedAction, ctxs)
			if got != c.Expected {
				t.Fatalf("matchPermissions(%q %d vs %q %d) = %v, want %v", c.GrantedResource, c.GrantedAction, wanted, c.WantedAction, got, c.Expected)
			}
		})
	}
}
