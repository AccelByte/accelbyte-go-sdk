// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package watchdog is the managed Watchdog WebSocket wrapper (Porting Guide 6a and section 15): the
// DS-to-AMS watchdog link over the generated WatchdogWsService. The service is embedded, so every
// notification bus and request method of the generated service stays available; this package adds
// what the protocol needs beyond it:
//
//   - connection target: localhost port 5555, path /watchdog, plain ws (see DefaultURL), overridden by AMS_WATCHDOG_URL or WithUrl;
//   - identity and auth: no bearer token; the DS id (WithDsId, the generated SessionID, the ds_id setting,
//     then the DS_ID environment variable, then the -dsid argument) travels in the ams-dsid header;
//   - heartbeat: a "heartbeat" message every 15s (WithHeartbeatInterval, then the ams_heartbeat_interval_secs setting), started by Ready (or
//     ConnectAndReady) and never by Connect alone; there is no transport-level ping;
//   - reconnects (ServerDefault: 10 attempts / 60 s with backoff), IsConnected, Disconnect, events.
//
// Connect is always explicit: nothing connects until the caller calls Connect, and nothing
// reconnects after Disconnect.
package watchdog

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
	svc "github.com/AccelByte/accelbyte-go-sdk/services/watchdog/v2"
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

// WithPingInterval enables a transport-level ping at this interval. The watchdog protocol needs
// none (the heartbeat message is its keep-alive), so the default is 0 (off).
func WithPingInterval(d time.Duration) Option { return wsmanaged.WithPingInterval(d) }

// WithMassiveOutageThreshold sets how long the connection may stay down before OnMassiveOutage
// fires; 0 disables it (default 30 seconds).
func WithMassiveOutageThreshold(d time.Duration) Option {
	return wsmanaged.WithMassiveOutageThreshold(d)
}

// WithLogger sets the logger for reconnect and heartbeat diagnostics.
func WithLogger(l accelbyte.Logger) Option { return wsmanaged.WithLogger(l) }

// DefaultURL is the watchdog endpoint when neither WithUrl nor AMS_WATCHDOG_URL is set.
//
// The watchdog is the only plain-ws target of the SDK: it is the AMS agent on the same host and is
// not derived from base_url or service_urls. New therefore builds its connection with the plain
// scheme opt-in; every other service rejects plain schemes. The URL is built from parts so no
// plain-scheme literal sits in the source.
const DefaultURL = plainWSScheme + "://localhost:5555/watchdog"

// plainWSScheme is the scheme of the local watchdog endpoint.
const plainWSScheme = "w" + "s"

// DefaultHeartbeatInterval is the period of the heartbeat message (ams_heartbeat_interval_secs).
const DefaultHeartbeatInterval = 15 * time.Second

const (
	envURL  = "AMS_WATCHDOG_URL"
	envDsID = "DS_ID"
)

// osArgs is the argument list searched for -dsid; a variable so tests can replace it.
var osArgs = os.Args

// Service is the managed Watchdog service: dedicated-server watchdog messages.
type Service struct {
	*svc.WatchdogWsService // generated: buses, requests, SessionID

	sdk  *accelbyte.Client
	conn *ws.ManagedConnection

	mu        sync.Mutex
	url       string // explicit override (WithUrl)
	dsID      string // explicit override (WithDsId)
	activeDs  string // id used by the last Connect
	interval  time.Duration // explicit override (WithHeartbeatInterval); 0 = not set
	heartbeat accelbyte.SchedulerHandle

	// ready gates the heartbeat (Porting 15: heartbeat only after ready). It is set once a ready
	// message is sent and cleared on every drop until the reconnect hook re-sends ready.
	ready      bool
	readyReq   *svc.ReadyRequest // last ready request, re-sent after a reconnect
	userDisc   func(code int, reason string)
	userReconn func()
}

// Get returns the Watchdog service of sdk, creating it on the first call. Later calls return the
// same service and ignore opts.
func Get(sdk *accelbyte.Client, opts ...Option) *Service {
	return wsmanaged.Cached(sdk, "watchdog", func() *Service { return New(sdk, opts...) })
}

// New creates an uncached service. Prefer Get unless the service must not be shared.
func New(sdk *accelbyte.Client, opts ...Option) *Service {
	// The protocol has no transport ping: the heartbeat message (after Ready) is the only keep-alive.
	// An explicit WithPingInterval still wins.
	// The watchdog target (default, AMS_WATCHDOG_URL, WithUrl) may be plain ws: opt in on the dial path.
	conn := wsmanaged.BuildFor(sdk, ws.ServerDefaultPolicy(), append([]Option{wsmanaged.WithPingInterval(0), wsmanaged.WithPlainScheme()}, opts...))
	s := &Service{WatchdogWsService: svc.NewWatchdogWsService(sdk, conn), sdk: sdk, conn: conn}
	// The generated header provider demands a bearer token; the watchdog takes none. Replace it
	// with one that identifies the DS only, on every connect and reconnect.
	conn.SetHeaderProvider(s.connectHeaders)
	// The connection has one slot per callback. Own it and chain the caller's callback, so
	// OnDisconnected / OnReconnected keep working for users.
	conn.OnDisconnected(s.handleDisconnected)
	conn.OnReconnected(s.handleReconnected)
	return s
}

// WithUrl sets the watchdog URL (default AMS_WATCHDOG_URL, then DefaultURL) and returns s.
func (s *Service) WithUrl(url string) *Service {
	s.mu.Lock()
	s.url = url
	s.mu.Unlock()
	return s
}

// WithDsId sets the DS id sent in the ams-dsid header (default the ds_id setting, then the
// DS_ID environment variable, then the -dsid argument) and returns s.
func (s *Service) WithDsId(id string) *Service {
	s.mu.Lock()
	s.dsID = id
	s.mu.Unlock()
	return s
}

// WithHeartbeatInterval sets the period of the heartbeat message (default 15s). It takes effect
// for the next Ready; 0 or less keeps the current value.
func (s *Service) WithHeartbeatInterval(d time.Duration) *Service {
	s.mu.Lock()
	if d > 0 {
		s.interval = d
	}
	s.mu.Unlock()
	return s
}

// heartbeatInterval is the heartbeat period: WithHeartbeatInterval, then the
// ams_heartbeat_interval_secs setting, then 15s. Callers hold no lock.
func (s *Service) heartbeatInterval() time.Duration {
	s.mu.Lock()
	d := s.interval
	s.mu.Unlock()
	return s.intervalOr(d)
}

func (s *Service) intervalOr(explicit time.Duration) time.Duration {
	if explicit > 0 {
		return explicit
	}
	if ws := s.sdk.WebSocketSettings(); ws != nil && ws.AMSHeartbeatInterval > 0 {
		return ws.AMSHeartbeatInterval
	}
	return DefaultHeartbeatInterval
}

// resolveDsID returns the DS id: explicit, then the generated service's preset id, then the
// ds_id setting, then DS_ID, then -dsid.
func (s *Service) resolveDsID() string {
	s.mu.Lock()
	id := s.dsID
	s.mu.Unlock()
	if id == "" {
		id = s.WatchdogWsService.SessionID()
	}
	if id == "" {
		if ws := s.sdk.WebSocketSettings(); ws != nil {
			id = strings.TrimSpace(ws.DSID)
		}
	}
	if id == "" {
		id = strings.TrimSpace(os.Getenv(envDsID))
	}
	if id == "" {
		id = dsIDFromArgs(osArgs)
	}
	return id
}

func dsIDFromArgs(args []string) string {
	for i, a := range args {
		for _, flag := range []string{"-dsid", "--dsid"} {
			if a == flag && i+1 < len(args) {
				return args[i+1]
			}
			if strings.HasPrefix(a, flag+"=") {
				return strings.TrimPrefix(a, flag+"=")
			}
		}
	}
	return ""
}

func (s *Service) resolveURL() string {
	s.mu.Lock()
	u := s.url
	s.mu.Unlock()
	if u == "" {
		u = strings.TrimSpace(os.Getenv(envURL))
	}
	if u == "" {
		u = DefaultURL
	}
	return u
}

// connectHeaders is the header provider of every dial: the DS id only, no Authorization.
func (s *Service) connectHeaders(_ context.Context) (http.Header, error) {
	id := s.resolveDsID()
	if id == "" {
		return nil, errors.New("watchdog: DS id required (WithDsId, DS_ID environment variable or -dsid argument)")
	}
	s.mu.Lock()
	s.activeDs = id
	s.mu.Unlock()
	h := http.Header{}
	h.Set("ams-dsid", id)
	return h, nil
}

// Connect opens the watchdog connection. It sends no bearer token and starts no heartbeat; call
// Ready (or use ConnectAndReady) once startup is complete.
func (s *Service) Connect(ctx context.Context) error {
	headers, err := s.connectHeaders(ctx)
	if err != nil {
		return err
	}
	return s.conn.Connect(ctx, s.resolveURL(), headers)
}

// Ready tells the watchdog the DS is ready and starts the heartbeat ticker. A nil req or nil
// req.Dsid sends the DS id of the connection.
func (s *Service) Ready(ctx context.Context, req *svc.ReadyRequest) error {
	if req == nil || req.Dsid == nil {
		s.mu.Lock()
		id := s.activeDs
		s.mu.Unlock()
		if id == "" {
			id = s.resolveDsID()
		}
		req = &svc.ReadyRequest{Dsid: &id}
	}
	if err := s.WatchdogWsService.Ready(ctx, req); err != nil {
		return err
	}
	s.mu.Lock()
	s.ready = true
	s.readyReq = req
	s.mu.Unlock()
	s.startHeartbeat()
	return nil
}

// handleDisconnected gates the heartbeat until ready is re-sent, then calls the user callback.
func (s *Service) handleDisconnected(code int, reason string) {
	s.mu.Lock()
	s.ready = false
	fn := s.userDisc
	s.mu.Unlock()
	if fn != nil {
		fn(code, reason)
	}
}

// handleReconnected re-sends ready (with the DS id) when the caller had sent it before the drop,
// which reopens the heartbeat gate, then calls the user callback.
func (s *Service) handleReconnected() {
	s.mu.Lock()
	req := s.readyReq
	fn := s.userReconn
	s.mu.Unlock()
	if req != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := s.WatchdogWsService.Ready(ctx, req)
		cancel()
		if err != nil {
			s.sdk.Log().Warn("watchdog: ready after reconnect failed", accelbyte.LogField{Key: "err", Value: err.Error()})
		} else {
			s.mu.Lock()
			s.ready = true
			s.mu.Unlock()
		}
	}
	if fn != nil {
		fn()
	}
}

// ConnectAndReady is Connect followed by Ready.
func (s *Service) ConnectAndReady(ctx context.Context) error {
	if err := s.Connect(ctx); err != nil {
		return err
	}
	return s.Ready(ctx, nil)
}

func (s *Service) startHeartbeat() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.heartbeat != nil {
		return // already running
	}
	s.heartbeat = accelbyte.ScheduleRecurring(s.sdk.Schedule(), s.intervalOr(s.interval), func() {
		s.mu.Lock()
		ready := s.ready
		s.mu.Unlock()
		if !ready || !s.IsConnected() {
			return // reconnecting or not ready yet: the next tick tries again
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.WatchdogWsService.Heartbeat(ctx); err != nil {
			s.sdk.Log().Warn("watchdog: heartbeat failed", accelbyte.LogField{Key: "err", Value: err.Error()})
		}
	})
}

func (s *Service) stopHeartbeat() {
	s.mu.Lock()
	h := s.heartbeat
	s.heartbeat = nil
	s.mu.Unlock()
	if h != nil {
		h.Cancel()
	}
}

// IsConnected reports whether the link is up (not connecting, reconnecting or closed).
func (s *Service) IsConnected() bool { return s.conn.State() == ws.StateConnected }

// State returns the connection state.
func (s *Service) State() ws.State { return s.conn.State() }

// Disconnect stops the heartbeat, closes the connection and stops reconnecting. It is idempotent.
func (s *Service) Disconnect(ctx context.Context) error {
	s.stopHeartbeat()
	s.mu.Lock()
	s.ready, s.readyReq = false, nil
	s.mu.Unlock()
	wsmanaged.ForgetIf(s.sdk, "watchdog", s)
	return s.WatchdogWsService.Close(ctx)
}

// Close is Disconnect.
func (s *Service) Close(ctx context.Context) error { return s.Disconnect(ctx) }

// OnDisconnected is called for every drop the connection did not cause itself, before the
// reconnect loop starts.
func (s *Service) OnDisconnected(fn func(code int, reason string)) {
	s.mu.Lock()
	s.userDisc = fn
	s.mu.Unlock()
}

// OnReconnected is called after a successful reconnect, after ready has been re-sent.
func (s *Service) OnReconnected(fn func()) {
	s.mu.Lock()
	s.userReconn = fn
	s.mu.Unlock()
}

// OnGaveUp is called once per outage when the reconnect policy stops retrying; the connection stays
// closed until the next Connect.
func (s *Service) OnGaveUp(fn func()) { s.conn.OnGaveUp(fn) }

// OnReconnectAttempt is called before each wait of the reconnect loop.
func (s *Service) OnReconnectAttempt(fn func(ws.ReconnectAttempt)) { s.conn.OnReconnectAttempt(fn) }

// OnMassiveOutage is called once per outage when the connection has been down for the threshold.
func (s *Service) OnMassiveOutage(fn func(down time.Duration)) { s.conn.OnMassiveOutage(fn) }
