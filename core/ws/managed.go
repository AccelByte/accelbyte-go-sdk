// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package ws

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// State is the connection state machine of a ManagedConnection (Swappable-Interfaces §7).
type State int

const (
	StateDisconnected State = iota
	StateConnecting
	StateConnected
	StateDisconnecting
	// StateReconnecting: the link dropped and the reconnect loop is running. Send fails
	// like in any state other than StateConnected.
	StateReconnecting
)

func (s State) String() string {
	switch s {
	case StateDisconnected:
		return "Disconnected"
	case StateConnecting:
		return "Connecting"
	case StateConnected:
		return "Connected"
	case StateDisconnecting:
		return "Disconnecting"
	case StateReconnecting:
		return "Reconnecting"
	}
	return "Unknown"
}

// CloseAction overrides the reconnect decision for one close code.
type CloseAction int

const (
	CloseDefault   CloseAction = iota // follow the policy
	CloseReconnect                    // always try to reconnect
	CloseStop                         // never reconnect; the connection ends and OnClose fires
)

// DefaultReconnectTotalTimeout is the total time one outage may take when a policy leaves
// TotalTimeout unset (Settings-Spec ws_reconnect_total_timeout_secs default).
const DefaultReconnectTotalTimeout = 60 * time.Second

// ReconnectPolicy says whether and how often a dropped connection is re-established.
type ReconnectPolicy struct {
	// MaxAttempts bounds consecutive failed attempts of one outage; 0 (or less) never reconnects.
	MaxAttempts int
	// TotalTimeout bounds one outage from the first drop; 0 = DefaultReconnectTotalTimeout.
	TotalTimeout time.Duration
	// BaseDelay is the first retry delay; it grows by Multiplier up to MaxDelay.
	BaseDelay time.Duration
	MaxDelay  time.Duration
	// Multiplier defaults to 2.
	Multiplier float64
	// Jitter is the +- fraction applied to each delay (0.25 = +-25%).
	Jitter float64
	// CodeActions overrides the decision per close code (e.g. 1008 -> CloseStop).
	CodeActions map[int]CloseAction
}

// ClientDefaultPolicy is the default for Lobby and Chat: 10 attempts within 60 s in total, with
// backoff (1s base, 30s cap, +-25% jitter), and no reconnect after the application close codes
// 4001 to 4004 (the server closed the connection on purpose).
func ClientDefaultPolicy() ReconnectPolicy {
	return ReconnectPolicy{
		MaxAttempts: 10, TotalTimeout: DefaultReconnectTotalTimeout,
		BaseDelay: time.Second, MaxDelay: 30 * time.Second, Multiplier: 2, Jitter: 0.25,
		CodeActions: map[int]CloseAction{4001: CloseStop, 4002: CloseStop, 4003: CloseStop, 4004: CloseStop},
	}
}

// ServerDefaultPolicy is the default for DSHub and Watchdog: the same budget as ClientDefaultPolicy
// (10 attempts, 60 s in total, same backoff), but it retries whatever the close code.
func ServerDefaultPolicy() ReconnectPolicy {
	p := ClientDefaultPolicy()
	p.CodeActions = nil
	return p
}

// PolicyFromSettings returns def with the reconnect fields of the configured WebSocket
// settings applied; nil settings return def unchanged.
func PolicyFromSettings(def ReconnectPolicy, s *accelbyte.WebSocketSettings) ReconnectPolicy {
	if s == nil {
		return def
	}
	def.MaxAttempts = s.ReconnectMaxAttempts
	def.TotalTimeout = s.ReconnectTotalTimeout
	def.BaseDelay = s.ReconnectBaseDelay
	def.MaxDelay = s.ReconnectMaxDelay
	return def
}

// Delay returns the wait before 1-based attempt, with jitter applied.
func (p ReconnectPolicy) Delay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	mult := p.Multiplier
	if mult < 1 {
		mult = 2
	}
	d := float64(p.BaseDelay) * math.Pow(mult, float64(attempt-1))
	if p.MaxDelay > 0 && d > float64(p.MaxDelay) {
		d = float64(p.MaxDelay)
	}
	if p.Jitter > 0 {
		d *= 1 + p.Jitter*(2*randFloat64()-1)
	}
	if d < 0 {
		d = 0
	}
	return time.Duration(d)
}

// ReconnectAttempt is delivered to OnReconnectAttempt before each wait.
type ReconnectAttempt struct {
	Attempt int           // 1-based within the current outage
	Delay   time.Duration // wait before this attempt
	Code    int           // close code that started the outage (-1 if none)
}

// Pinger is implemented by a connection that can send a WebSocket ping and wait for the
// pong. ManagedConnection uses it for the heartbeat when available.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Default settings of a ManagedConnection.
const (
	DefaultPingInterval           = 4 * time.Second
	DefaultMassiveOutageThreshold = 30 * time.Second
)

// ManagedConnection wraps a WebSocketConnection with a heartbeat, reconnect with backoff
// under a ReconnectPolicy, token/header injection on every (re)connect and a massive
// outage event (Porting §6a, Core-Requirements WebSocket). It implements
// accelbyte.WebSocketConnection, so it drops in wherever a generated *WsService takes a
// connection. It is safe for concurrent use.
//
// Semantics:
//   - Connect dials once; a failure is returned and nothing is retried. ctx bounds only
//     that first dial: the connection then lives until Close (it is not tied to ctx).
//   - A drop that Close did not cause starts the reconnect loop. OnMessage keeps working;
//     OnClose fires once, when the connection is finally over (Close, a CloseStop code,
//     or the policy gave up); OnError sees transient errors. Use OnDisconnected and
//     OnReconnected to observe individual drops.
//   - Close never reconnects, is idempotent, and ends a running reconnect loop.
//   - Send fails with ErrorKindConfigError unless the state is StateConnected.
type ManagedConnection struct {
	factory func() accelbyte.WebSocketConnection

	policy         ReconnectPolicy
	pingInterval   time.Duration
	heartbeatMsg   []byte
	outageAfter    time.Duration
	headerProvider func(ctx context.Context) (http.Header, error)
	serviceHeaders func(ctx context.Context) (http.Header, error) // set by a generated WS service
	logger         accelbyte.Logger

	mu       sync.Mutex
	state    State
	gen      uint64 // bumped on every connect and drop; stale callbacks compare against it
	inner    accelbyte.WebSocketConnection
	url      string
	headers  http.Header
	life     context.Context // cancelled by Close; governs every dial and wait
	lifeStop context.CancelFunc
	hbStop   context.CancelFunc
	outage   *time.Timer
	closed   *sync.Once // fires the final OnClose once per Connect cycle

	onMsg          func([]byte)
	onErr          func(error)
	onClose        func(int, string)
	onDisconnected func(code int, reason string)
	onReconnected  func()
	onGaveUp       func()
	onAttempt      func(ReconnectAttempt)
	onOutage       func(down time.Duration)
}

// ManagedOption configures a ManagedConnection.
type ManagedOption func(*ManagedConnection)

// WithPolicy sets the reconnect policy (default ClientDefaultPolicy).
func WithPolicy(p ReconnectPolicy) ManagedOption { return func(m *ManagedConnection) { m.policy = p } }

// WithPingInterval sets the heartbeat interval; 0 disables it (default DefaultPingInterval).
func WithPingInterval(d time.Duration) ManagedOption {
	return func(m *ManagedConnection) { m.pingInterval = d }
}

// WithHeartbeatMessage sends msg as a text frame on every heartbeat tick when the inner
// connection cannot ping (does not implement Pinger). A failed send counts as a dead link.
func WithHeartbeatMessage(msg []byte) ManagedOption {
	return func(m *ManagedConnection) { m.heartbeatMsg = msg }
}

// WithMassiveOutageThreshold sets how long a connection may stay down before OnMassiveOutage
// fires (once per outage); 0 disables it (default DefaultMassiveOutageThreshold).
func WithMassiveOutageThreshold(d time.Duration) ManagedOption {
	return func(m *ManagedConnection) { m.outageAfter = d }
}

// WithHeaderProvider supplies headers on every connect and reconnect; they replace headers of
// the same name given to Connect. Use TokenHeaders to inject the current access token, so a
// reconnect after a token refresh authenticates with the fresh token.
func WithHeaderProvider(f func(ctx context.Context) (http.Header, error)) ManagedOption {
	return func(m *ManagedConnection) { m.headerProvider = f }
}

// SetHeaderProvider lets a generated WS service supply its own connect headers (access token,
// session id, protocol headers) on every connect and reconnect. They are applied after, and
// replace headers of the same name from, WithHeaderProvider. The service calls it from its
// constructor when the connection implements it; callers need not.
func (m *ManagedConnection) SetHeaderProvider(f func(ctx context.Context) (http.Header, error)) {
	m.mu.Lock()
	m.serviceHeaders = f
	m.mu.Unlock()
}

// WithLogger sets the logger for reconnect and heartbeat diagnostics.
func WithLogger(l accelbyte.Logger) ManagedOption { return func(m *ManagedConnection) { m.logger = l } }

// TokenHeaders returns a header provider that sets "Authorization: Bearer <token>" from the
// credential manager at call time.
func TokenHeaders(creds accelbyte.CredentialManager) func(ctx context.Context) (http.Header, error) {
	return func(ctx context.Context) (http.Header, error) {
		tok, err := creds.GetToken(ctx)
		if err != nil {
			return nil, err
		}
		h := http.Header{}
		h.Set("Authorization", "Bearer "+tok)
		return h, nil
	}
}

// NewManaged builds a ManagedConnection. factory returns a fresh inner connection for every
// dial attempt (for example func() accelbyte.WebSocketConnection { return
// ws.NewDefaultWebSocketConnection() }); a fresh one per attempt keeps stale callbacks of a
// dead link away from the live one.
func NewManaged(factory func() accelbyte.WebSocketConnection, opts ...ManagedOption) *ManagedConnection {
	m := &ManagedConnection{
		factory: factory, policy: ClientDefaultPolicy(),
		pingInterval: DefaultPingInterval, outageAfter: DefaultMassiveOutageThreshold,
		closed: new(sync.Once),
	}
	for _, o := range opts {
		o(m)
	}
	if m.logger == nil {
		m.logger = noopLogger{}
	}
	return m
}

// State returns the current state.
func (m *ManagedConnection) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// OnMessage, OnError and OnClose implement accelbyte.WebSocketConnection; see the type doc.
func (m *ManagedConnection) OnMessage(fn func([]byte)) { m.mu.Lock(); m.onMsg = fn; m.mu.Unlock() }
func (m *ManagedConnection) OnError(fn func(error))    { m.mu.Lock(); m.onErr = fn; m.mu.Unlock() }
func (m *ManagedConnection) OnClose(fn func(int, string)) {
	m.mu.Lock()
	m.onClose = fn
	m.mu.Unlock()
}

// OnDisconnected is called for every drop the connection did not cause itself, with the close
// code (-1 if none) and reason, before reconnecting starts.
func (m *ManagedConnection) OnDisconnected(fn func(code int, reason string)) {
	m.mu.Lock()
	m.onDisconnected = fn
	m.mu.Unlock()
}

// OnReconnected is called after a successful reconnect.
func (m *ManagedConnection) OnReconnected(fn func()) {
	m.mu.Lock()
	m.onReconnected = fn
	m.mu.Unlock()
}

// OnGaveUp is called once per outage when the reconnect policy stops retrying (attempts exhausted, total
// timeout, or a close code it does not retry), after OnClose. The connection stays closed until the next
// Connect. It is not called for an explicit Close.
func (m *ManagedConnection) OnGaveUp(fn func()) {
	m.mu.Lock()
	m.onGaveUp = fn
	m.mu.Unlock()
}

// OnReconnectAttempt is called before each wait of the reconnect loop.
func (m *ManagedConnection) OnReconnectAttempt(fn func(ReconnectAttempt)) {
	m.mu.Lock()
	m.onAttempt = fn
	m.mu.Unlock()
}

// OnMassiveOutage is called once per outage when the connection has been down for the
// configured threshold; down is the time since the drop.
func (m *ManagedConnection) OnMassiveOutage(fn func(down time.Duration)) {
	m.mu.Lock()
	m.onOutage = fn
	m.mu.Unlock()
}

func notConnected() error {
	return &accelbyte.Error{Kind: accelbyte.ErrorKindConfigError, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: not connected"}
}

// Connect dials url once. See the type doc for how ctx is used.
func (m *ManagedConnection) Connect(ctx context.Context, url string, headers http.Header) error {
	m.mu.Lock()
	if m.state != StateDisconnected {
		m.mu.Unlock()
		return &accelbyte.Error{Kind: accelbyte.ErrorKindConfigError, Source: accelbyte.ErrorSourceWebSocket,
			Message: "ws: already connected; call Close before reconnecting"}
	}
	m.state = StateConnecting
	m.url, m.headers = url, headers.Clone()
	m.life, m.lifeStop = context.WithCancel(context.Background())
	m.closed = new(sync.Once)
	life := m.life
	m.mu.Unlock()

	// ctx aborts only this first dial: if it ends first, life is cancelled and the dial fails.
	stop := context.AfterFunc(ctx, func() {
		m.mu.Lock()
		cancel := m.lifeStop
		m.mu.Unlock()
		cancel()
	})
	err := m.dial(life)
	cancelled := !stop() // true: ctx ended during or right after the dial
	if err == nil && cancelled {
		_ = m.Close(context.Background())
		return &accelbyte.Error{Kind: accelbyte.ErrorKindCancelled, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: connect cancelled", Cause: ctx.Err()}
	}
	if err != nil {
		m.mu.Lock()
		m.state = StateDisconnected
		m.lifeStop()
		m.mu.Unlock()
		return err
	}
	return nil
}

// dial opens one inner connection and installs it. life bounds the dial and the connection.
func (m *ManagedConnection) dial(life context.Context) error {
	m.mu.Lock()
	url, base := m.url, m.headers.Clone()
	hp, sp := m.headerProvider, m.serviceHeaders
	m.mu.Unlock()

	h := base
	if hp != nil {
		extra, err := hp(life)
		if err != nil {
			return &accelbyte.Error{Kind: accelbyte.ErrorKindAuthError, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: header provider failed", Cause: err}
		}
		if h == nil {
			h = http.Header{}
		}
		for k, v := range extra {
			h[k] = v
		}
	}
	if sp != nil {
		extra, err := sp(life)
		if err != nil {
			return &accelbyte.Error{Kind: accelbyte.ErrorKindAuthError, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: header provider failed", Cause: err}
		}
		if h == nil {
			h = http.Header{}
		}
		for k, v := range extra {
			h[k] = v
		}
	}

	inner := m.factory()
	m.mu.Lock()
	m.gen++
	gen := m.gen
	m.mu.Unlock()
	inner.OnMessage(func(b []byte) {
		m.mu.Lock()
		fn, live := m.onMsg, m.gen == gen
		m.mu.Unlock()
		if live && fn != nil {
			m.safeCall("OnMessage", func() { fn(b) })
		}
	})
	inner.OnError(func(err error) {
		m.mu.Lock()
		fn, live := m.onErr, m.gen == gen
		m.mu.Unlock()
		if live && fn != nil {
			m.safeCall("OnError", func() { fn(err) })
		}
	})
	inner.OnClose(func(code int, reason string) { m.drop(gen, code, reason) })

	if err := inner.Connect(life, url, h); err != nil {
		return err
	}

	m.mu.Lock()
	if m.life.Err() != nil || m.gen != gen { // Close raced the dial
		m.mu.Unlock()
		_ = inner.Close(context.Background())
		return &accelbyte.Error{Kind: accelbyte.ErrorKindCancelled, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: connect cancelled"}
	}
	m.inner = inner
	m.state = StateConnected
	m.startHeartbeatLocked(gen, inner)
	m.mu.Unlock()
	return nil
}

// Send writes a text frame; it fails unless the state is StateConnected.
func (m *ManagedConnection) Send(ctx context.Context, msg []byte) error {
	m.mu.Lock()
	inner, ok := m.inner, m.state == StateConnected
	m.mu.Unlock()
	if !ok || inner == nil {
		return notConnected()
	}
	return inner.Send(ctx, msg)
}

// Close ends the connection for good: no reconnect follows, a running reconnect loop stops
// and OnClose fires once. Calling it when already disconnected is a no-op.
func (m *ManagedConnection) Close(ctx context.Context) error {
	m.mu.Lock()
	if m.state == StateDisconnected || m.state == StateDisconnecting {
		m.mu.Unlock()
		return nil
	}
	m.state = StateDisconnecting
	m.gen++ // the inner's own OnClose must not look like a drop
	inner := m.inner
	m.inner = nil
	m.lifeStop()
	m.stopTimersLocked()
	m.mu.Unlock()

	var err error
	if inner != nil {
		err = inner.Close(ctx)
	}
	m.finish(1000, "normal closure")
	return err
}

// finish moves to Disconnected and fires OnClose once.
func (m *ManagedConnection) finish(code int, reason string) {
	m.mu.Lock()
	m.state = StateDisconnected
	m.inner = nil
	m.lifeStop()
	m.stopTimersLocked()
	fn, once := m.onClose, m.closed
	m.mu.Unlock()
	once.Do(func() {
		if fn != nil {
			m.safeCall("OnClose", func() { fn(code, reason) })
		}
	})
}

func (m *ManagedConnection) stopTimersLocked() {
	if m.hbStop != nil {
		m.hbStop()
		m.hbStop = nil
	}
	if m.outage != nil {
		m.outage.Stop()
		m.outage = nil
	}
}

// drop handles an unintended end of connection generation gen. Stale or duplicate reports
// (the heartbeat and the inner OnClose often both fire) are ignored.
func (m *ManagedConnection) drop(gen uint64, code int, reason string) {
	m.mu.Lock()
	if m.gen != gen || m.state != StateConnected {
		m.mu.Unlock()
		return
	}
	m.gen++
	m.state = StateReconnecting
	inner := m.inner
	m.inner = nil
	if m.hbStop != nil {
		m.hbStop()
		m.hbStop = nil
	}
	life := m.life
	started := time.Now()
	if m.outageAfter > 0 {
		m.outage = time.AfterFunc(m.outageAfter, func() { m.fireOutage(started) })
	}
	onDisc := m.onDisconnected
	action := m.policy.CodeActions[code]
	pol := m.policy
	m.mu.Unlock()

	if inner != nil {
		go func() { _ = inner.Close(context.Background()) }() // release the dead socket; its callbacks are stale now
	}
	if onDisc != nil {
		m.safeCall("OnDisconnected", func() { onDisc(code, reason) })
	}
	m.logger.Warn("websocket connection dropped", accelbyte.LogField{Key: "code", Value: code}, accelbyte.LogField{Key: "reason", Value: reason})

	if action == CloseStop || (action != CloseReconnect && pol.MaxAttempts <= 0) {
		stop := "reconnect disabled"
		if action == CloseStop {
			stop = "close code stops reconnect"
		}
		m.logger.Warn("websocket gave up", accelbyte.LogField{Key: "code", Value: code}, accelbyte.LogField{Key: "reason", Value: stop})
		m.finish(code, reason)
		m.fireGaveUp()
		return
	}
	go m.reconnectLoop(life, code, started, action == CloseReconnect)
}

func (m *ManagedConnection) fireOutage(since time.Time) {
	m.mu.Lock()
	fn, still := m.onOutage, m.state == StateReconnecting
	m.mu.Unlock()
	if still {
		m.logger.Warn("websocket massive outage", accelbyte.LogField{Key: "down_ms", Value: time.Since(since).Milliseconds()})
	}
	if still && fn != nil {
		m.safeCall("OnMassiveOutage", func() { fn(time.Since(since)) })
	}
}

// reconnectLoop retries until success, Close, or the policy gives up.
func (m *ManagedConnection) reconnectLoop(life context.Context, code int, started time.Time, forced bool) {
	m.mu.Lock()
	pol := m.policy
	url := m.url
	m.mu.Unlock()
	if forced && pol.MaxAttempts <= 0 {
		pol.MaxAttempts = ClientDefaultPolicy().MaxAttempts // a CloseReconnect override needs a bounded retry budget
	}
	if pol.TotalTimeout <= 0 {
		pol.TotalTimeout = DefaultReconnectTotalTimeout
	}
	for attempt := 1; ; attempt++ {
		if attempt > pol.MaxAttempts {
			m.giveUp(code, "reconnect attempts exhausted")
			return
		}
		delay := pol.Delay(attempt)
		if time.Since(started)+delay > pol.TotalTimeout {
			m.giveUp(code, "reconnect total timeout exceeded")
			return
		}
		m.mu.Lock()
		onAttempt := m.onAttempt
		m.mu.Unlock()
		m.logger.Warn("websocket reconnect attempt",
			accelbyte.LogField{Key: "attempt", Value: attempt},
			accelbyte.LogField{Key: "max_attempts", Value: pol.MaxAttempts},
			accelbyte.LogField{Key: "delay_ms", Value: delay.Milliseconds()},
			accelbyte.LogField{Key: "code", Value: code}) // -1 when the drop had no close code
		if onAttempt != nil {
			m.safeCall("OnReconnectAttempt", func() { onAttempt(ReconnectAttempt{Attempt: attempt, Delay: delay, Code: code}) })
		}
		t := time.NewTimer(delay)
		select {
		case <-life.Done():
			t.Stop()
			return // Close owns the final state
		case <-t.C:
		}
		if err := m.dial(life); err != nil {
			if life.Err() != nil {
				return
			}
			m.logger.Warn("websocket reconnect failed", accelbyte.LogField{Key: "attempt", Value: attempt},
				accelbyte.LogField{Key: "error", Value: redactURL(err.Error(), url)})
			continue
		}
		m.mu.Lock()
		if m.outage != nil {
			m.outage.Stop()
			m.outage = nil
		}
		fn := m.onReconnected
		m.mu.Unlock()
		if fn != nil {
			m.safeCall("OnReconnected", fn)
		}
		return
	}
}

// redactURL replaces the dial URL inside an error text by its form without query string, so
// a token or other query parameter never reaches the log.
func redactURL(text, full string) string {
	if full == "" {
		return text
	}
	safe := full
	if i := strings.IndexByte(full, '?'); i >= 0 {
		safe = full[:i] + "?<redacted>"
	}
	return strings.ReplaceAll(text, full, safe)
}

func (m *ManagedConnection) giveUp(code int, reason string) {
	m.mu.Lock()
	live := m.state == StateReconnecting
	m.mu.Unlock()
	if live {
		m.logger.Warn("websocket reconnect gave up", accelbyte.LogField{Key: "code", Value: code},
			accelbyte.LogField{Key: "reason", Value: reason})
		m.finish(code, reason)
		m.fireGaveUp()
	}
}

func (m *ManagedConnection) fireGaveUp() {
	m.mu.Lock()
	fn := m.onGaveUp
	m.mu.Unlock()
	if fn != nil {
		m.safeCall("OnGaveUp", fn)
	}
}

// safeCall runs a user callback; a panic is recovered and logged (message only, no stack or
// payload) so one faulty listener never breaks the message, reconnect or heartbeat chain.
func (m *ManagedConnection) safeCall(name string, f func()) {
	defer func() {
		if r := recover(); r != nil {
			defer func() { _ = recover() }() // a panicking logger must not escape either
			m.logger.Error("websocket listener panicked",
				accelbyte.LogField{Key: "listener", Value: name},
				accelbyte.LogField{Key: "panic", Value: fmt.Sprintf("%T", r)})
		}
	}()
	f()
}

// startHeartbeatLocked starts the ping loop of generation gen. Caller holds m.mu.
func (m *ManagedConnection) startHeartbeatLocked(gen uint64, inner accelbyte.WebSocketConnection) {
	if m.pingInterval <= 0 {
		return
	}
	pinger, canPing := inner.(Pinger)
	if !canPing && m.heartbeatMsg == nil {
		return
	}
	ctx, cancel := context.WithCancel(m.life)
	m.hbStop = cancel
	interval, msg := m.pingInterval, m.heartbeatMsg
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			pctx, pcancel := context.WithTimeout(ctx, interval)
			var err error
			if canPing {
				err = pinger.Ping(pctx)
			} else {
				err = inner.Send(pctx, msg)
			}
			pcancel()
			if err != nil && ctx.Err() == nil {
				m.drop(gen, -1, "heartbeat failed: "+err.Error())
				return
			}
		}
	}()
}

type noopLogger struct{}

func (noopLogger) Info(string, ...accelbyte.LogField)  {}
func (noopLogger) Debug(string, ...accelbyte.LogField) {}
func (noopLogger) Warn(string, ...accelbyte.LogField)  {}
func (noopLogger) Error(string, ...accelbyte.LogField) {}
func (noopLogger) Trace(string, ...accelbyte.LogField) {}

var _ accelbyte.WebSocketConnection = (*ManagedConnection)(nil)

// randFloat64 returns a uniform value in [0,1) from crypto/rand (reconnect jitter).
func randFloat64() float64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0.5
	}
	return float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53)
}
