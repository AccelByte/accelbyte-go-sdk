// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package lobby is the managed Lobby WebSocket wrapper (Porting Guide 6a): a stable, reconnect-aware
// entry point over the generated LobbyWsService. The service is embedded, so every notification bus,
// request method and SessionID of the generated service is available unchanged; this package adds
// only what a raw service lacks: a reconnecting connection (ClientDefault: a fixed number of retries with backoff),
// IsConnected, Disconnect, reconnect events and a per-client cache.
//
// Connect is always explicit: nothing connects until the caller calls Connect, and nothing
// reconnects after Disconnect.
package lobby

import (
	"context"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
	svc "github.com/AccelByte/accelbyte-go-sdk/services/lobby/v2"
	"github.com/AccelByte/accelbyte-go-sdk/wrappers/v2/internal/wsmanaged"
)

// Option customises the service created by Get or New.
type Option = wsmanaged.Option

// WithConnection supplies the inner connection of every dial. Only the call of Get that creates
// the service honours it.
func WithConnection(factory func() accelbyte.WebSocketConnection) Option {
	return wsmanaged.WithConnection(factory)
}

// WithPolicy replaces the default reconnect policy.
func WithPolicy(p ws.ReconnectPolicy) Option { return wsmanaged.WithPolicy(p) }

// WithPingInterval sets the heartbeat interval; 0 disables it (default 4s).
func WithPingInterval(d time.Duration) Option { return wsmanaged.WithPingInterval(d) }

// WithMassiveOutageThreshold sets how long the connection may stay down before OnMassiveOutage
// fires; 0 disables it (default 5 minutes).
func WithMassiveOutageThreshold(d time.Duration) Option {
	return wsmanaged.WithMassiveOutageThreshold(d)
}

// WithLogger sets the logger for reconnect and heartbeat diagnostics.
func WithLogger(l accelbyte.Logger) Option { return wsmanaged.WithLogger(l) }

// Service is the managed Lobby service: friends, presence, chat, parties and notifications.
type Service struct {
	*svc.LobbyWsService // generated: buses, requests, Connect, SessionID

	conn *ws.ManagedConnection
	sdk  *accelbyte.Client
}

// Get returns the Lobby service of sdk, creating it on the first call. Later calls return the
// same service and ignore opts.
func Get(sdk *accelbyte.Client, opts ...Option) *Service {
	return wsmanaged.Cached(sdk, "lobby", func() *Service { return New(sdk, opts...) })
}

// New creates an uncached service. Prefer Get unless the service must not be shared.
func New(sdk *accelbyte.Client, opts ...Option) *Service {
	conn := wsmanaged.BuildFor(sdk, ws.ClientDefaultPolicy(), opts)
	return &Service{LobbyWsService: svc.NewLobbyWsService(sdk, conn), conn: conn, sdk: sdk}
}

// IsConnected reports whether the link is up (not connecting, reconnecting or closed).
func (s *Service) IsConnected() bool { return s.conn.State() == ws.StateConnected }

// State returns the connection state.
func (s *Service) State() ws.State { return s.conn.State() }

// Disconnect closes the connection and stops reconnecting. It is idempotent.
func (s *Service) Disconnect(ctx context.Context) error {
	wsmanaged.ForgetIf(s.sdk, "lobby", s)
	return s.LobbyWsService.Close(ctx)
}

// OnDisconnected is called for every drop the connection did not cause itself, before the
// reconnect loop starts.
func (s *Service) OnDisconnected(fn func(code int, reason string)) { s.conn.OnDisconnected(fn) }

// OnReconnected is called after a successful reconnect.
func (s *Service) OnReconnected(fn func()) { s.conn.OnReconnected(fn) }

// OnGaveUp is called once per outage when the reconnect policy stops retrying; the connection stays
// closed until the next Connect.
func (s *Service) OnGaveUp(fn func()) { s.conn.OnGaveUp(fn) }

// OnReconnectAttempt is called before each wait of the reconnect loop.
func (s *Service) OnReconnectAttempt(fn func(ws.ReconnectAttempt)) { s.conn.OnReconnectAttempt(fn) }

// OnMassiveOutage is called once per outage when the connection has been down for the threshold.
func (s *Service) OnMassiveOutage(fn func(down time.Duration)) { s.conn.OnMassiveOutage(fn) }
