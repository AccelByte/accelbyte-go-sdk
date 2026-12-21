// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import "strings"

// replaceResource substitutes {namespace} and {userId}; an empty value leaves the
// placeholder untouched.
func replaceResource(resource, namespace, userID string) string {
	if namespace != "" {
		resource = strings.ReplaceAll(resource, "{namespace}", namespace)
	}
	if userID != "" {
		resource = strings.ReplaceAll(resource, "{userId}", userID)
	}
	return resource
}

func actionGranted(granted, wanted int) bool {
	return wanted != 0 && granted&wanted == wanted
}

// matchPermissions reports whether any granted permission covers resource with action.
// It is a port of Go SDK v0.87.1 validatePermissions with one deliberate change: the
// action must be fully granted ((granted & wanted) == wanted, wanted != 0), also for a
// lone "*" resource. The namespace context type is compared case-insensitively (the
// backend sends "Game"). ctxs maps a namespace to its context for the "studio-" prefix rule.
func matchPermissions(perms []Permission, resource string, action int, ctxs map[string]NamespaceContext) bool {
	required := strings.Split(resource, ":")
	for _, p := range perms {
		has := strings.Split(p.Resource, ":")
		hl, rl := len(has), len(required)
		minLen := hl
		if rl < minLen {
			minLen = rl
		}
		matches := true
		for i := 0; i < minLen; i++ {
			s1, s2 := has[i], required[i]
			if s1 == s2 || s1 == "*" {
				continue
			}
			if strings.HasSuffix(s1, "-") && i > 0 && has[i-1] == "NAMESPACE" {
				if strings.Contains(s2, "-") {
					if len(strings.Split(s2, "-")) == 2 && strings.HasPrefix(s2, s1) {
						continue
					}
				}
				if s1 == s2+"-" {
					continue
				}
				if c, ok := ctxs[s2]; ok && strings.EqualFold(c.Type, TypeGame) && c.StudioNamespace != "" && strings.HasPrefix(s1, c.StudioNamespace) {
					continue
				}
			}
			matches = false
			break
		}
		if !matches {
			continue
		}
		if hl < rl {
			if has[hl-1] != "*" {
				continue
			}
			if hl < 2 {
				if actionGranted(p.Action, action) {
					return true
				}
				continue
			}
			if seg := has[hl-2]; seg == "NAMESPACE" || seg == "USER" {
				continue
			}
		} else if hl > rl {
			extraOK := true
			for i := rl; i < hl; i++ {
				if has[i] != "*" {
					extraOK = false
					break
				}
			}
			if !extraOK {
				continue
			}
		}
		if actionGranted(p.Action, action) {
			return true
		}
	}
	return false
}
