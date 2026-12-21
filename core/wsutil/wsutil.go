// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package wsutil provides primitives for AccelByte WebSocket services:
// awesomeformat parsing/encoding, a generic event bus, deref helpers,
// and URL utilities.
package wsutil

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// ── AwesomeFormat ─────────────────────────────────────────────────────────────

// Message is a parsed awesomeformat frame.
// ID is -1 when the "id" field is absent or unparseable.
// Code is 0 when the "code" field is absent or unparseable.
type Message struct {
	Type   string
	ID     int64
	Code   int
	Fields map[string]string
}

// Parse parses an awesomeformat message (key: value lines separated by '\n').
func Parse(raw string) (*Message, error) {
	r := bufio.NewReader(strings.NewReader(raw))
	m := &Message{ID: -1, Fields: make(map[string]string)}
	for {
		line, err := r.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if line != "" {
			k, v, ok := strings.Cut(line, ": ")
			if !ok {
				// ignore malformed lines
			} else {
				switch k {
				case "type":
					m.Type = v
				case "id":
					if id, err2 := strconv.ParseInt(v, 10, 64); err2 == nil {
						m.ID = id
					}
				case "code":
					if code, err2 := strconv.Atoi(v); err2 == nil {
						m.Code = code
					}
				default:
					m.Fields[k] = v
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("wsutil: parse: %w", err)
		}
	}
	if m.Type == "" {
		return nil, fmt.Errorf("wsutil: parse: missing type")
	}
	return m, nil
}

// Encode builds an awesomeformat message string.
// fields must not include "type" or "id" — those are prepended automatically.
func Encode(msgType string, id int64, fields map[string]string) string {
	var b strings.Builder
	b.WriteString("type: ")
	b.WriteString(msgType)
	b.WriteByte('\n')
	b.WriteString("id: ")
	b.WriteString(strconv.FormatInt(id, 10))
	b.WriteByte('\n')
	for k, v := range fields {
		b.WriteString(k)
		b.WriteString(": ")
		b.WriteString(v)
		b.WriteByte('\n')
	}
	return b.String()
}

// Frame is the normalised dispatch unit after wire-format conversion.
type Frame struct {
	Type    string
	Payload []byte
}

// AwesomeFormatToFrame converts a parsed awesomeformat Message into a Frame
// suitable for switch-case dispatch. The Frame.Payload is the JSON-marshalled
// fields map so callers can unmarshal into typed structs.
func AwesomeFormatToFrame(msg *Message) (*Frame, error) {
	payload, err := json.Marshal(msg.Fields)
	if err != nil {
		return nil, fmt.Errorf("wsutil: marshal frame payload: %w", err)
	}
	return &Frame{Type: msg.Type, Payload: payload}, nil
}

// ── URL helpers ───────────────────────────────────────────────────────────────

// ToWSSURL converts an https base URL to a wss URL and appends suffix.
// Non-https schemes are left unchanged; the underlying dialer will reject them.
func ToWSSURL(baseURL, suffix string) string {
	u := baseURL
	if strings.HasPrefix(u, "https://") {
		u = "wss://" + u[len("https://"):]
	}
	u = strings.TrimRight(u, "/") + suffix
	return u
}

// ── IDGen — atomic monotonic ID generator ────────────────────────────────────

// IDGen generates unique int64 message IDs (1-based, monotonically increasing).
type IDGen struct {
	n atomic.Int64
}

// Next returns the next ID.
func (g *IDGen) Next() int64 {
	return g.n.Add(1)
}

// ── Expected — result-or-error wrapper ───────────────────────────────────────

// Expected carries either a value or an error, used in EventBus payloads.
type Expected[T any] struct {
	Value T
	Err   error
}

// ── EventBus — generic pub/sub ────────────────────────────────────────────────

// subscriber is one registered handler.
type subscriber[T any] struct {
	id string
	fn func(T)
}

// EventBus is a lightweight, goroutine-safe publish-subscribe bus.
// Subscribe and Unsubscribe identify handlers by a caller-supplied string ID.
// Publish calls all handlers synchronously in registration order.
type EventBus[T any] struct {
	mu   sync.RWMutex
	subs []subscriber[T]
	// OnPanic, when set, is told the id of a handler that panicked and the recovered value.
	// A panicking handler never stops the remaining handlers; set before first use.
	OnPanic func(id string, recovered any)
}

// Subscribe registers fn under id. Replaces any existing subscriber with the same id.
func (b *EventBus[T]) Subscribe(id string, fn func(T)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, s := range b.subs {
		if s.id == id {
			b.subs[i].fn = fn
			return
		}
	}
	b.subs = append(b.subs, subscriber[T]{id: id, fn: fn})
}

// Unsubscribe removes the handler registered under id (no-op if not found).
func (b *EventBus[T]) Unsubscribe(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, s := range b.subs {
		if s.id == id {
			b.subs = append(b.subs[:i], b.subs[i+1:]...)
			return
		}
	}
}

// Publish calls all registered handlers with v.
func (b *EventBus[T]) Publish(v T) {
	b.mu.RLock()
	subs := make([]subscriber[T], len(b.subs))
	copy(subs, b.subs)
	b.mu.RUnlock()
	for _, s := range subs {
		b.call(s, v)
	}
}

func (b *EventBus[T]) call(s subscriber[T], v T) {
	defer func() {
		if r := recover(); r != nil && b.OnPanic != nil {
			defer func() { _ = recover() }()
			b.OnPanic(s.id, r)
		}
	}()
	s.fn(v)
}

// DecodeBase64 decodes a Base64 string the server may send unpadded (or URL-safe) and
// returns the decoded text. Padding is added to a multiple of 4 before decoding. When s is
// not valid Base64 it is returned unchanged, so a plain payload is never lost.
func DecodeBase64(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if r := len(s) % 4; r != 0 {
		s += strings.Repeat("=", 4-r)
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return string(b)
		}
	}
	return s
}

// ── AwesomeFormat collection parsers ─────────────────────────────────────────

// ParseList parses an awesomeformat list value of the form "[a,b,c,]" or "[a,b,c]"
// into a []string. Returns nil for an empty or blank value.
func ParseList(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" || s == "[]" {
		return nil
	}
	s = strings.TrimPrefix(s, "[")
	s = strings.TrimSuffix(s, "]")
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ParseJSONMap parses an awesomeformat map value that is an inline JSON object,
// e.g. `{"key":"val","n":1}`. Returns nil for an empty or blank value.
func ParseJSONMap(s string) map[string]any {
	s = strings.TrimSpace(s)
	if s == "" || s == "{}" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

// ParseJSONMapStr parses an inline JSON object whose values are all strings,
// e.g. `{"key":"val"}`. Returns nil for an empty or blank value.
func ParseJSONMapStr(s string) map[string]string {
	s = strings.TrimSpace(s)
	if s == "" || s == "{}" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

// ParseJSONMapInt64 parses an inline JSON object whose values are all numbers,
// e.g. `{"udp":7777,"tcp":7778}`. Returns nil for an empty or blank value.
func ParseJSONMapInt64(s string) map[string]int64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "{}" {
		return nil
	}
	var raw map[string]json.Number
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return nil
	}
	m := make(map[string]int64, len(raw))
	for k, v := range raw {
		n, _ := v.Int64()
		m[k] = n
	}
	return m
}

// ParseJSONMapInt parses an inline JSON object whose values are all numbers,
// e.g. `{"udp":7777}`, into map[string]int. Returns nil for an empty or blank value.
func ParseJSONMapInt(s string) map[string]int {
	raw := ParseJSONMapInt64(s)
	if raw == nil {
		return nil
	}
	m := make(map[string]int, len(raw))
	for k, v := range raw {
		m[k] = int(v)
	}
	return m
}

// ── Deref helpers ─────────────────────────────────────────────────────────────

// DerefStr returns the string pointed to by p, or "" if p is nil.
func DerefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// DerefBool returns the bool pointed to by p, or false if p is nil.
func DerefBool(p *bool) bool {
	if p == nil {
		return false
	}
	return *p
}

// DerefInt returns the int pointed to by p, or 0 if p is nil.
func DerefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// DerefInt32 returns the int32 pointed to by p, or 0 if p is nil.
func DerefInt32(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

// DerefInt64 returns the int64 pointed to by p, or 0 if p is nil.
func DerefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// ParseJSON decodes an inline JSON value (list of objects, typed map, ...) into T.
// Returns the zero value for an empty or invalid value.
func ParseJSON[T any](s string) T {
	var v T
	s = strings.TrimSpace(s)
	if s == "" {
		return v
	}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		var zero T
		return zero
	}
	return v
}
