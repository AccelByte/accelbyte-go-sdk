// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package logredact is the one place that turns HTTP traffic into log text (Settings-Spec
// section 5, "Body logging and redaction"). The SDK core redacts before a Logger sees anything:
// header values, URLs, error texts and request/response bodies all pass through here.
// The package imports only the standard library, so the root package and core/http can both use it.
package logredact

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"
)

// MaxBodyBytes is the most bytes of one body that are ever logged.
const MaxBodyBytes = 4096

// Mask replaces a redacted value.
const Mask = "***"

// builtinKeys are the body keys whose value is masked at any depth. Keys are compared after
// normalizeKey (lower case, '_' and '-' removed).
var builtinKeys = []string{
	// credentials
	"password", "newPassword", "clientSecret", "accessToken", "refreshToken", "idToken",
	"token", "code", "codeVerifier", "secret", "apiKey", "privateKey", "otp", "mfaCode",
	"ticket", "loginQueueTicket", "linkingToken", "mfaToken",
	// personal data
	"email", "emailAddress", "phoneNumber", "dateOfBirth", "birthDate", "address",
	"userName", "displayName", "uniqueDisplayName", "ip", "ipAddress", "deviceId",
}

// sensitiveQuery are the URL query parameters whose value is logged as Mask (exact,
// case-insensitive names).
var sensitiveQuery = map[string]bool{
	"access_token": true, "refresh_token": true, "id_token": true, "token": true, "code": true,
	"code_verifier": true, "client_secret": true, "password": true, "api_key": true, "signature": true,
}

// sensitiveHeaders are masked completely; Authorization is handled separately (scheme kept).
var sensitiveHeaders = map[string]bool{
	"proxy-authorization": true, "cookie": true, "set-cookie": true, "x-api-key": true, "x-auth-token": true,
}

// Redactor masks body keys: the built-in list plus the consumer's extra keys (log_redact_keys).
// The zero value and a nil *Redactor use the built-in list only.
type Redactor struct {
	keys map[string]bool
}

// New returns a Redactor with the built-in keys plus extra. Extra keys are additive: the
// built-in list cannot be removed.
func New(extra ...string) *Redactor {
	r := &Redactor{keys: make(map[string]bool, len(builtinKeys)+len(extra))}
	for _, k := range builtinKeys {
		r.keys[normalizeKey(k)] = true
	}
	for _, k := range extra {
		if n := normalizeKey(k); n != "" {
			r.keys[n] = true
		}
	}
	return r
}

var defaultRedactor = New()

func (r *Redactor) isMasked(key string) bool {
	if r == nil || r.keys == nil {
		return defaultRedactor.keys[normalizeKey(key)]
	}
	return r.keys[normalizeKey(key)]
}

func normalizeKey(k string) string {
	k = strings.ToLower(k)
	return strings.NewReplacer("_", "", "-", "").Replace(k)
}

// HeaderValue returns the log text of one header value. Authorization keeps its scheme
// ("Bearer ***", "Basic ***"); other sensitive headers are Mask; an empty value stays empty.
func HeaderValue(name string, values []string) string {
	v := strings.Join(values, ",")
	if strings.TrimSpace(v) == "" {
		return ""
	}
	lower := strings.ToLower(name)
	if lower == "authorization" {
		scheme := strings.Fields(v)[0]
		if strings.EqualFold(scheme, "Bearer") || strings.EqualFold(scheme, "Basic") {
			return scheme + " " + Mask
		}
		return Mask
	}
	if sensitiveHeaders[lower] {
		return Mask
	}
	return v
}

// Headers returns the log text of every header, keyed by its name.
func Headers(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		out[k] = HeaderValue(k, v)
	}
	return out
}

// HeaderSet returns a clone of h with the sensitive values replaced (the input is not mutated).
func HeaderSet(h http.Header) http.Header {
	out := h.Clone()
	if out == nil {
		return http.Header{}
	}
	for k, v := range out {
		lower := strings.ToLower(k)
		if lower == "authorization" || sensitiveHeaders[lower] {
			out[k] = []string{HeaderValue(k, v)}
		}
	}
	return out
}

// URL returns raw with the values of the sensitive query parameters replaced by Mask, the
// password of the userinfo dropped and the fragment removed. A value that does not parse is
// replaced entirely.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<unparsable url>"
	}
	u.Fragment = ""
	u.RawFragment = ""
	if u.User != nil {
		if _, hasPw := u.User.Password(); hasPw {
			u.User = url.User(u.User.Username())
		}
	}
	if u.RawQuery != "" {
		parts := strings.Split(u.RawQuery, "&")
		for i, p := range parts {
			name, _, _ := strings.Cut(p, "=")
			dec, err := url.QueryUnescape(name)
			if err != nil {
				dec = name
			}
			if sensitiveQuery[strings.ToLower(dec)] {
				parts[i] = name + "=" + Mask
			}
		}
		u.RawQuery = strings.Join(parts, "&")
	}
	return u.String()
}

// ErrorText returns msg with every occurrence of rawURL replaced by its redacted form. Use it
// on any error text that may embed the request URL (net/http does).
func ErrorText(msg, rawURL string) string {
	if rawURL == "" {
		return msg
	}
	return strings.ReplaceAll(msg, rawURL, URL(rawURL))
}

// Body returns the log text of one request or response body. It returns "" for an empty body.
//
//   - A path containing "/oauth/" or "/logout" gives "<N bytes>" (never the content).
//   - application/json (and +json) and application/x-www-form-urlencoded are parsed and
//     redacted; masked keys are replaced by Mask at any depth.
//   - Any other content type gives "<N bytes, content-type>".
//   - A body that does not parse gives "<N bytes, unparsed>".
//   - At most MaxBodyBytes of the redacted text are returned, followed by
//     "...(truncated, N bytes)" when cut.
func (r *Redactor) Body(contentType, path string, body []byte) string {
	n := len(body)
	if n == 0 {
		return ""
	}
	if strings.Contains(path, "/oauth/") || strings.Contains(path, "/logout") {
		return fmt.Sprintf("<%d bytes>", n)
	}
	media := mediaType(contentType)
	var text string
	switch {
	case media == "application/json" || strings.HasSuffix(media, "+json"):
		t, ok := r.jsonText(body)
		if !ok {
			return fmt.Sprintf("<%d bytes, unparsed>", n)
		}
		text = t
	case media == "application/x-www-form-urlencoded":
		t, ok := r.formText(body)
		if !ok {
			return fmt.Sprintf("<%d bytes, unparsed>", n)
		}
		text = t
	default:
		if media == "" {
			media = "no content-type"
		}
		return fmt.Sprintf("<%d bytes, %s>", n, media)
	}
	return capped(text, n)
}

func mediaType(contentType string) string {
	mt := strings.TrimSpace(contentType)
	if i := strings.IndexByte(mt, ';'); i >= 0 {
		mt = mt[:i]
	}
	return strings.ToLower(strings.TrimSpace(mt))
}

func (r *Redactor) jsonText(body []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", false // trailing data: not a single JSON value
	}
	masked := r.maskJSON(v)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(masked); err != nil {
		return "", false
	}
	return strings.TrimRight(buf.String(), "\n"), true
}

func (r *Redactor) maskJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if r.isMasked(k) {
				x[k] = Mask
				continue
			}
			x[k] = r.maskJSON(val)
		}
		return x
	case []any:
		for i, val := range x {
			x[i] = r.maskJSON(val)
		}
		return x
	}
	return v
}

func (r *Redactor) formText(body []byte) (string, bool) {
	vals, err := url.ParseQuery(string(body))
	if err != nil {
		return "", false
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		for _, v := range vals[k] {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(url.QueryEscape(k))
			b.WriteByte('=')
			if r.isMasked(k) {
				b.WriteString(Mask)
			} else {
				b.WriteString(url.QueryEscape(v))
			}
		}
	}
	return b.String(), true
}

// capped keeps at most MaxBodyBytes of text (cut on a rune boundary) and appends the truncation
// marker with the original body size n.
func capped(text string, n int) string {
	if len(text) <= MaxBodyBytes {
		return text
	}
	cut := MaxBodyBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + fmt.Sprintf("...(truncated, %d bytes)", n)
}
