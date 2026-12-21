// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package wsmanaged is the shared part of the managed WebSocket wrappers (Porting Guide 6a):
// the options every wrapper accepts, the reconnecting connection each one owns, and the cache
// that makes Get return the same service for the same client.
package wsmanaged

import (
	"context"
	"net/http"
	"sync"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
)

// Settings is what a wrapper builds its connection from.
type Settings struct {
	Factory func() accelbyte.WebSocketConnection
	Managed []ws.ManagedOption
	// AllowPlain lets the default connection dial a plain ws URL (watchdog target only).
	AllowPlain bool
}

// Option customises a managed WebSocket wrapper.
type Option func(*Settings)

// WithConnection supplies the inner connection for every dial (a custom socket or a test stub).
// It is honoured only by the call of Get that creates the service.
func WithConnection(factory func() accelbyte.WebSocketConnection) Option {
	return func(s *Settings) { s.Factory = factory }
}

// WithPlainScheme lets the default connection dial a plain ws URL. Only the watchdog wrapper
// uses it: its target is not derived from base_url or service_urls. It has no effect on a
// factory supplied with WithConnection.
func WithPlainScheme() Option {
	return func(s *Settings) { s.AllowPlain = true }
}

// WithPolicy replaces the default reconnect policy (ClientDefault for Lobby and Chat,
// ServerDefault for DSHub and Watchdog).
func WithPolicy(p ws.ReconnectPolicy) Option {
	return func(s *Settings) { s.Managed = append(s.Managed, ws.WithPolicy(p)) }
}

// WithPingInterval sets the heartbeat interval; 0 disables it (default 4s).
func WithPingInterval(d time.Duration) Option {
	return func(s *Settings) { s.Managed = append(s.Managed, ws.WithPingInterval(d)) }
}

// WithMassiveOutageThreshold sets how long the connection may stay down before the massive
// outage event fires; 0 disables it (default 30 seconds).
func WithMassiveOutageThreshold(d time.Duration) Option {
	return func(s *Settings) { s.Managed = append(s.Managed, ws.WithMassiveOutageThreshold(d)) }
}

// WithLogger sets the logger for reconnect and heartbeat diagnostics.
func WithLogger(l accelbyte.Logger) Option {
	return func(s *Settings) { s.Managed = append(s.Managed, ws.WithLogger(l)) }
}

// Build returns the reconnecting connection for a wrapper whose default policy is def.
func Build(def ws.ReconnectPolicy, opts []Option) *ws.ManagedConnection {
	var s Settings
	s.Factory = func() accelbyte.WebSocketConnection {
		if s.AllowPlain {
			return ws.NewDefaultWebSocketConnection(ws.WithAllowPlainScheme())
		}
		return ws.NewDefaultWebSocketConnection()
	}
	// The default policy goes first so an explicit WithPolicy wins.
	s.Managed = append(s.Managed, ws.WithPolicy(def))
	for _, o := range opts {
		o(&s)
	}
	return ws.NewManaged(s.Factory, s.Managed...)
}

// BuildFor is Build with the WebSocket settings configured on sdk (Config.WebSocket) applied
// to the default policy, heartbeat interval and massive-outage threshold. Explicit opts still win.
func BuildFor(sdk *accelbyte.Client, def ws.ReconnectPolicy, opts []Option) *ws.ManagedConnection {
	// Last option: wraps whichever factory the caller chose, so every dial applies service_urls.
	opts = append(append([]Option(nil), opts...), withServiceURLs(sdk))
	cs := sdk.WebSocketSettings()
	if cs == nil {
		return Build(def, opts)
	}
	pre := []Option{WithPingInterval(cs.PingInterval), WithMassiveOutageThreshold(cs.MassiveOutage)}
	return Build(ws.PolicyFromSettings(def, cs), append(pre, opts...))
}

// withServiceURLs wraps the connection factory so every Connect URL goes through the
// service_urls override rule (WebSocket flavour) of sdk.
func withServiceURLs(sdk *accelbyte.Client) Option {
	return func(s *Settings) {
		inner := s.Factory
		s.Factory = func() accelbyte.WebSocketConnection {
			c := &serviceURLConn{WebSocketConnection: inner(), sdk: sdk}
			if p, ok := c.WebSocketConnection.(ws.Pinger); ok {
				return &serviceURLPingConn{serviceURLConn: c, pinger: p} // keep the heartbeat of a Pinger
			}
			return c
		}
	}
}

// serviceURLPingConn is serviceURLConn over an inner connection that implements ws.Pinger.
type serviceURLPingConn struct {
	*serviceURLConn
	pinger ws.Pinger
}

func (c *serviceURLPingConn) Ping(ctx context.Context) error { return c.pinger.Ping(ctx) }

// serviceURLConn rewrites the dial URL with the service_urls override; everything else is delegated.
type serviceURLConn struct {
	accelbyte.WebSocketConnection
	sdk *accelbyte.Client
}

func (c *serviceURLConn) Connect(ctx context.Context, url string, headers http.Header) error {
	return c.WebSocketConnection.Connect(ctx, c.sdk.ResolveServiceURL(url, true), headers)
}

type key struct {
	sdk  *accelbyte.Client
	kind string
}

var cache sync.Map // key -> *entry

// entry builds its value once, so concurrent first calls of Cached create one service.
type entry struct {
	once sync.Once
	v    any
}

// Cached returns the service stored for (sdk, kind), creating it with build on the first call.
// Options of later calls are ignored: the first call decides the connection.
func Cached[T any](sdk *accelbyte.Client, kind string, build func() T) T {
	k := key{sdk, kind}
	e, ok := cache.Load(k)
	if !ok {
		e, _ = cache.LoadOrStore(k, &entry{})
	}
	en := e.(*entry)
	en.once.Do(func() { en.v = build() })
	return en.v.(T)
}

// ForgetIf drops the cached service of (sdk, kind) only when it is v, so disconnecting an
// uncached service made with New never evicts the one Get handed out.
func ForgetIf(sdk *accelbyte.Client, kind string, v any) {
	k := key{sdk, kind}
	e, ok := cache.Load(k)
	if !ok {
		return
	}
	en := e.(*entry)
	done := false
	en.once.Do(func() { done = true }) // never built: nothing is cached to compare
	if !done && en.v == v {
		cache.CompareAndDelete(k, e)
	}
}

// Forget drops the cached service of (sdk, kind), so the next Get creates a new one.
func Forget(sdk *accelbyte.Client, kind string) { cache.Delete(key{sdk, kind}) }
