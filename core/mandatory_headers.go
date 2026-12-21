// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"time"
)

const (
	// HeaderTraceID is the per-request trace header.
	HeaderTraceID = "X-Amzn-Trace-Id"
	// HeaderFlightID is the per-client flight header.
	HeaderFlightID = "x-flight-id"
	// HeaderNamespace is the per-client namespace header.
	HeaderNamespace = "Namespace"

	defaultTraceIDVersion = "1"
)

// NewTraceID returns "Root=<version>-<8 hex unix epoch seconds>-<24 hex random>".
// An empty version means "1".
func NewTraceID(version string) string {
	if version == "" {
		version = defaultTraceIDVersion
	}
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail in practice; fall back to a time-derived value.
		n := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(n >> (uint(i%8) * 8))
		}
	}
	return fmt.Sprintf("Root=%s-%08x-%s", version, uint32(time.Now().Unix()), hex.EncodeToString(b[:]))
}

// newUUIDv4 returns a random RFC 4122 version 4 UUID.
func newUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		n := time.Now().UnixNano()
		for i := range b {
			b[i] = byte(n >> (uint(i%8) * 8))
		}
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// FlightID returns the current x-flight-id value. Safe for concurrent use.
func (c *Client) FlightID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.flightID
}

// SetFlightID replaces the x-flight-id value; the next request carries it. An empty id
// stops the header from being sent. Safe for concurrent use.
func (c *Client) SetFlightID(id string) {
	c.mu.Lock()
	c.flightID = id
	c.mu.Unlock()
}

// NamespaceHeader returns the current Namespace header value: the namespace set by
// SetNamespaceHeader (the IAM wrapper sets it from the stored token), else the configured
// namespace. Safe for concurrent use.
func (c *Client) NamespaceHeader() string {
	c.mu.RLock()
	ns := c.nsHeader
	c.mu.RUnlock()
	if ns != "" {
		return ns
	}
	return c.cp.Namespace()
}

// SetNamespaceHeader replaces the Namespace header value; the next request carries it. An
// empty ns reverts to the configured namespace. Safe for concurrent use.
func (c *Client) SetNamespaceHeader(ns string) {
	c.mu.Lock()
	c.nsHeader = ns
	c.mu.Unlock()
}

// TraceIDConfig reports whether X-Amzn-Trace-Id is generated and with which version.
func (c *Client) TraceIDConfig() (enabled bool, version string) {
	enabled = c.cfg.TraceIDEnabled == nil || *c.cfg.TraceIDEnabled
	version = c.cfg.TraceIDVersion
	if version == "" {
		version = defaultTraceIDVersion
	}
	return enabled, version
}

// newTraceIDForRequest returns a trace id to share by every attempt of one call, or "" when disabled.
func (c *Client) newTraceIDForRequest() string {
	enabled, version := c.TraceIDConfig()
	if !enabled {
		return ""
	}
	return NewTraceID(version)
}

// setMandatoryHeaders adds the trace and flight headers unless the caller already set them.
func (c *Client) setMandatoryHeaders(h http.Header, traceID string) {
	if traceID != "" && h.Get(HeaderTraceID) == "" {
		h.Set(HeaderTraceID, traceID)
	}
	if fid := c.FlightID(); fid != "" && h.Get(HeaderFlightID) == "" {
		h.Set(HeaderFlightID, fid)
	}
	if ns := c.NamespaceHeader(); ns != "" && h.Get(HeaderNamespace) == "" {
		h.Set(HeaderNamespace, ns)
	}
}
