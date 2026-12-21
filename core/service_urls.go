// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import "strings"

// ServiceURLProvider is the optional ConfigProvider extension that exposes the per-service URL
// overrides (Settings-Spec "Per-Service URL Overrides"). A provider without it has no overrides.
type ServiceURLProvider interface {
	ServiceURLs() map[string]string
}

// serviceURLSegmentKeys maps URL path segments that differ from the Settings-Spec key.
var serviceURLSegmentKeys = map[string]string{
	"game-telemetry": "gametelemetry",
	"agreement":      "legal",
	"login-queue":    "loginqueue",
}

// serviceURLCandidates returns the service_urls keys to try for a path segment, in order: the
// segment itself, its canonical key, then the other spellings.
func serviceURLCandidates(segment string) []string {
	key := segment
	if k, ok := serviceURLSegmentKeys[segment]; ok {
		key = k
	}
	out := []string{segment}
	add := func(s string) {
		for _, e := range out {
			if e == s {
				return
			}
		}
		out = append(out, s)
	}
	add(key)
	for seg, k := range serviceURLSegmentKeys {
		if k == key {
			add(seg)
		}
	}
	return out
}

// toWSScheme maps an https URL to wss; every other URL (wss, and plain http or ws) is returned
// unchanged. A plain scheme is never upgraded or produced: it stays visible so config validation
// (Settings.Validate) and the dial path (ws.DefaultWebSocketConnection.Connect) reject it with
// the "insecure scheme is not allowed" ConfigError.
func toWSScheme(u string) string {
	if strings.HasPrefix(u, "https://") {
		return "wss://" + u[len("https://"):]
	}
	return u
}

// ResolveServiceURL applies the Settings-Spec per-service URL override rule to rawURL.
//
// rawURL is returned unchanged unless it starts with baseURL (trailing slashes ignored) plus "/".
// The service is the first path segment after the base; the first non-empty serviceURLs entry for
// the segment, its canonical key or its aliases replaces "<baseURL>/<service>". Query string,
// namespace and headers are never touched. With websocket true the base also matches in its
// wss form; an https override is mapped to wss and a wss override is kept. A plain http or ws
// override is kept as given and is rejected by config validation and by the dial path.
func ResolveServiceURL(baseURL, rawURL string, serviceURLs map[string]string, websocket bool) string {
	if len(serviceURLs) == 0 || baseURL == "" {
		return rawURL
	}
	base := strings.TrimRight(baseURL, "/") + "/"
	prefixes := []string{base}
	if websocket {
		if w := toWSScheme(base); w != base {
			prefixes = append(prefixes, w)
		}
	}
	for _, prefix := range prefixes {
		if !strings.HasPrefix(rawURL, prefix) {
			continue
		}
		rest := rawURL[len(prefix):]
		end := strings.IndexAny(rest, "/?")
		if end < 0 {
			end = len(rest)
		}
		service, tail := rest[:end], rest[end:]
		if service == "" {
			return rawURL
		}
		for _, key := range serviceURLCandidates(service) {
			override := serviceURLs[key]
			if override == "" {
				continue
			}
			if websocket {
				override = toWSScheme(override)
			}
			return strings.TrimRight(override, "/") + tail
		}
		return rawURL
	}
	return rawURL
}

// ResolveServiceURL applies the configured service_urls overrides to rawURL (see the package
// function). It is the single rewrite point used by Dispatch, the http builder and the managed
// WebSocket wrappers.
func (c *Client) ResolveServiceURL(rawURL string, websocket bool) string {
	p, ok := c.cp.(ServiceURLProvider)
	if !ok {
		return rawURL
	}
	return ResolveServiceURL(c.cp.BaseURL(), rawURL, p.ServiceURLs(), websocket)
}
