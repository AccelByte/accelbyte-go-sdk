// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package urlscheme holds the URL scheme rules of the Settings-Spec: https and wss are the
// secure schemes; plain http and ws are never accepted, for any host (loopback included).
// Schemes are compared on the parsed URL, never by a literal prefix.
package urlscheme

import (
	"net/url"
	"strings"
)

// Scheme tokens.
const (
	HTTP  = "http"
	HTTPS = "https"
	WS    = "ws"
	WSS   = "wss"
)

// Parse returns the lower-case scheme and the host name (no port, no brackets) of an absolute
// URL. ok is false when raw does not parse or has no scheme or no host.
func Parse(raw string) (scheme, host string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", "", false
	}
	return strings.ToLower(u.Scheme), u.Hostname(), true
}

// NotSecure reports whether raw carries a scheme other than https or wss (plain http or ws
// included, and ftp, file and so on). A value with no scheme or that does not parse is not
// reported here.
func NotSecure(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return false
	}
	s := strings.ToLower(u.Scheme)
	return s != HTTPS && s != WSS
}

// Insecure reports whether raw is a plain http or ws URL, whatever its host. Unparseable
// values and other schemes are not reported here.
func Insecure(raw string) bool {
	scheme, _, ok := Parse(raw)
	return ok && (scheme == HTTP || scheme == WS)
}
