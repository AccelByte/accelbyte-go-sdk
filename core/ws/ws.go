// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package ws provides the default WebSocket connection primitive.
// It wraps nhooyr.io/websocket and satisfies the accelbyte.WebSocketConnection interface.
// Heartbeat and reconnect live in ManagedConnection, which wraps any WebSocketConnection.
package ws

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/internal/urlscheme"
	"nhooyr.io/websocket"
)

// Option configures DefaultWebSocketConnection at construction time.
type Option func(*DefaultWebSocketConnection)

// WithHTTPClient sets the HTTP client used for the WebSocket dial handshake.
// Use this in tests to supply a TLS-trusting client for a local TLS test server.
// Production code should not need this — the default transport is correct for wss://.
func WithHTTPClient(c *http.Client) Option {
	return func(conn *DefaultWebSocketConnection) {
		conn.httpClient = c
	}
}

// WithAllowPlainScheme lets this connection dial a plain ws or http URL. It is the one narrow
// opt-in of the Settings-Spec rule "no plain http/ws anywhere except the watchdog target":
// only the AMS watchdog wrapper sets it, because its target is not derived from base_url or
// service_urls. Every other connection keeps rejecting plain schemes, for any host.
func WithAllowPlainScheme() Option {
	return func(conn *DefaultWebSocketConnection) { conn.allowPlain = true }
}

// connection holds the live state for a single dial/close lifecycle.
// Each Connect call allocates a fresh value; readLoop holds only its own value,
// never the parent struct — eliminating data races on conn/cancel and preventing
// reconnect races where a new c.active would pollute intentionality checks.
//
// Invariants:
//   - writeMu serializes all Write calls; nhooyr allows one concurrent writer.
//   - closed is set via CAS before any teardown; both close() and closeUnintentional()
//     use it as a once-guard so exactly one path owns teardown.
//   - closeOnce guarantees the onClose callback fires at most once regardless of
//     which path wins the CAS.
//   - done is closed by readLoop on exit; callers can wait on it to know the goroutine
//     has finished and will not invoke any more callbacks.
type connection struct {
	conn      *websocket.Conn
	writeMu   sync.Mutex   // serializes Write; Read is single-owner via readLoop
	cancel    context.CancelFunc
	closeOnce sync.Once
	closed    atomic.Bool
	done      chan struct{} // closed when readLoop exits
}

// close is the intentional-shutdown path (called by DefaultWebSocketConnection.Close).
// It sets closed via CAS (winning over any racing closeUnintentional), sends the
// close frame, fires onClose exactly once, and cancels the read context.
// If closeUnintentional already ran (CAS loses), returns nil — peer won the race,
// not an error from the caller's perspective.
func (c *connection) close(code websocket.StatusCode, reason string, onClose func(int, string)) error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil // peer already closed; not our error
	}
	err := c.conn.Close(code, reason)
	c.closeOnce.Do(func() {
		if onClose != nil {
			onClose(int(code), reason)
		}
	})
	c.cancel()
	if err != nil {
		return &accelbyte.Error{
			Kind:    accelbyte.ErrorKindNetworkUnreachable,
			Source:  accelbyte.ErrorSourceWebSocket,
			Message: "ws: close failed",
			Cause:   err,
		}
	}
	return nil
}

// closeUnintentional is the network-error path (called by readLoop).
// Returns true if this call won the CAS and owns teardown (unintentional close).
// Returns false if close() already ran (CAS lost) — intentional shutdown won and
// readLoop must NOT fire OnError.
func (c *connection) closeUnintentional(err error, onClose func(int, string)) bool {
	if !c.closed.CompareAndSwap(false, true) {
		return false // intentional close won
	}
	c.closeOnce.Do(func() {
		if onClose != nil {
			onClose(int(websocket.CloseStatus(err)), err.Error())
		}
	})
	c.cancel()
	return true
}

// DefaultWebSocketConnection wraps nhooyr.io/websocket.
// It provides no reconnect or heartbeat logic — those are wrapper-layer concerns.
// Reconnect is supported: call Close (or let the connection drop), then Connect again.
//
// URL scheme: production callers MUST use the secure WebSocket scheme (wss).
// The plaintext scheme must not be used outside of local test environments.
//
// Callback registration (OnMessage, OnError, OnClose) MUST be done before calling
// Connect. Events dispatched before a handler is registered are silently discarded.
//
// Callbacks are not connection-scoped: OnMessage, OnError, and OnClose are single
// fields shared across reconnects. A wrapper-layer reconnect implementation must
// independently track which connection generation a callback belongs to (e.g., via a
// generation counter or token captured when Connect is called) to correctly ignore
// delayed callbacks from a previous, already-replaced connection.
//
// Read limit: nhooyr.io/websocket defaults to 32 KiB per message. A message
// exceeding the limit causes Read to error, which is treated as an unintentional
// close. Use a custom WebSocketConnection implementation for larger messages.
//
// Close ctx: nhooyr.io/websocket's close handshake does not accept a context, so
// Close() respects the caller's ctx only for bounding the wait — the close frame is
// always sent; if ctx expires before the handshake completes, Close returns
// ErrorKindTimeout/ErrorKindCancelled but the frame was already dispatched.
type DefaultWebSocketConnection struct {
	mu         sync.Mutex
	active     *connection        // nil when not connected or connecting
	dialCancel context.CancelFunc // non-nil while Connect's dial is in flight; always called (by Close or by Connect itself) once Dial returns
	connecting bool               // true while dial is in progress
	allowPlain bool               // WithAllowPlainScheme: the watchdog target may be plain ws
	dialAbort  bool               // set by Close() to signal a racing Connect() to discard its rawConn
	httpClient *http.Client       // optional; nil uses nhooyr default (suitable for wss://)
	onMsg      func([]byte)
	onErr      func(error)
	onClose    func(int, string)
	// Invariant (enforced under mu throughout Connect and Close):
	//   connecting == true  iff  dialCancel != nil  (both transition together, always under mu)
	//   active != nil       implies  dialCancel == nil  and  connecting == false
	//   dialCancel != nil   implies  active == nil
	//   All three may be zero simultaneously (idle / not connected).
	//   dialAbort is set by Close() when connecting==true; Connect() checks it before
	//   publishing active, ensuring no orphaned connection if the dial wins the race.
}

// NewDefaultWebSocketConnection returns a new DefaultWebSocketConnection satisfying
// the accelbyte.WebSocketConnection interface.
func NewDefaultWebSocketConnection(opts ...Option) accelbyte.WebSocketConnection {
	c := &DefaultWebSocketConnection{}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Connect dials the given WebSocket URL and starts the read loop.
//
// ctx governs the entire connection lifetime: cancelling it closes the connection
// and triggers OnError/OnClose, identical to a network-level disconnect. Use Close
// for a clean shutdown that sends a normal-closure frame.
//
// If Close is called while a dial is in progress, the dial is aborted. Even if the
// dial completes before cancellation takes effect, Connect detects the abort flag
// under lock, closes the raw connection, and returns an error — no connection is left open.
//
// Returns ErrorKindConfigError if already connected or a dial is in progress.
// Register OnMessage, OnError, and OnClose before calling Connect.
func (c *DefaultWebSocketConnection) Connect(ctx context.Context, url string, headers http.Header) error {
	// Only secure schemes may leave the process: plain ws/http is rejected for every host,
	// unless the connection was built with WithAllowPlainScheme (watchdog target only).
	if !c.allowPlain && urlscheme.NotSecure(url) {
		return &accelbyte.Error{
			Kind:    accelbyte.ErrorKindConfigError,
			Source:  accelbyte.ErrorSourceWebSocket,
			Message: "ConfigError: insecure scheme is not allowed",
		}
	}
	// Wrap the caller's ctx with our own cancel so we can abort the dial from Close().
	dialCtx, dialCancel := context.WithCancel(ctx)

	c.mu.Lock()
	if c.active != nil || c.connecting {
		c.mu.Unlock()
		dialCancel()
		return &accelbyte.Error{
			Kind:    accelbyte.ErrorKindConfigError,
			Source:  accelbyte.ErrorSourceWebSocket,
			Message: "ws: already connected; call Close before reconnecting",
		}
	}
	c.connecting = true
	c.dialCancel = dialCancel
	c.dialAbort = false
	c.mu.Unlock()

	dialOpts := &websocket.DialOptions{}
	if headers != nil {
		dialOpts.HTTPHeader = headers
	}
	if c.httpClient != nil {
		dialOpts.HTTPClient = c.httpClient
	}
	rawConn, _, err := websocket.Dial(dialCtx, url, dialOpts)

	if err != nil {
		// Classify the error before releasing anything.
		//
		// dialCtx is context.WithCancel(ctx) — a child of the caller's ctx. When the
		// parent deadline expires, dialCtx.Err() reports Canceled (not DeadlineExceeded),
		// so inspecting dialCtx alone cannot distinguish "parent timed out" from
		// "Close() aborted the dial". The caller's ctx carries the real cause:
		//
		//   ctx.Err()==nil, dialCtx.Err()==nil  → network-level failure (refused, DNS, TLS)
		//   ctx.Err()==DeadlineExceeded          → caller's deadline expired
		//   ctx.Err()==Canceled                  → caller cancelled ctx
		//   ctx.Err()==nil, dialCtx.Err()!=nil   → Close() aborted via dialCancel()
		//
		kind := ctxErrorKind(ctx)
		if kind == accelbyte.ErrorKindNetworkUnreachable && dialCtx.Err() != nil {
			// dialCtx was cancelled (by Close via dialCancel), but the caller's ctx is
			// still live — this is an intentional abort, not a network failure.
			kind = accelbyte.ErrorKindCancelled
		}
		c.mu.Lock()
		c.connecting = false
		c.dialCancel = nil
		c.mu.Unlock()
		dialCancel()
		return &accelbyte.Error{
			Kind:    kind,
			Source:  accelbyte.ErrorSourceWebSocket,
			Message: "ws: dial failed",
			Cause:   err,
		}
	}

	// dialCtx was only needed to abort an in-flight dial. Release it now — the dial
	// has returned so the child context registration in the parent's cancellation tree
	// must be freed regardless of outcome, preventing a context leak on reconnects.
	dialCancel()

	// Dial succeeded. Check under lock whether Close() raced and set dialAbort.
	// If so, discard the raw connection immediately — do not publish it.
	c.mu.Lock()
	aborted := c.dialAbort
	c.connecting = false
	c.dialCancel = nil
	c.dialAbort = false
	if !aborted {
		// readCtx derives from the original caller ctx (not dialCtx, which is now
		// cancelled) so the connection lifetime tracks ctx cancellation as documented.
		readCtx, readCancel := context.WithCancel(ctx)
		active := &connection{conn: rawConn, cancel: readCancel, done: make(chan struct{})}
		// Atomically install active in the same section that clears connecting/dialCancel,
		// so there is never a window where all three are zero while the connection is live.
		c.active = active
		c.mu.Unlock()
		go c.readLoop(readCtx, active)
		return nil
	}
	c.mu.Unlock()

	// Close() already aborted this dial attempt — discard the raw connection.
	rawConn.Close(websocket.StatusNormalClosure, "dial aborted")
	return &accelbyte.Error{
		Kind:    accelbyte.ErrorKindCancelled,
		Source:  accelbyte.ErrorSourceWebSocket,
		Message: "ws: dial aborted by Close()",
	}
}

// ctxErrorKind maps ctx.Err() to the appropriate ErrorKind for dial failures and close timeouts.
func ctxErrorKind(ctx context.Context) accelbyte.ErrorKind {
	switch ctx.Err() {
	case context.Canceled:
		return accelbyte.ErrorKindCancelled
	case context.DeadlineExceeded:
		return accelbyte.ErrorKindTimeout
	default:
		return accelbyte.ErrorKindNetworkUnreachable
	}
}

// readLoop runs in its own goroutine, owning only the connection value passed at launch.
// It never reads c.active, eliminating all reconnect races on intentionality detection.
// It signals active.done on exit so tests and callers can wait for quiescence.
func (c *DefaultWebSocketConnection) readLoop(ctx context.Context, active *connection) {
	defer close(active.done)
	for {
		_, msg, err := active.conn.Read(ctx)
		if err != nil {
			c.mu.Lock()
			onErr := c.onErr
			onClose := c.onClose
			// Clear c.active so Connect() can succeed after an unintentional disconnect
			// without requiring an explicit Close() call first.
			if c.active == active {
				c.active = nil
			}
			c.mu.Unlock()

			// closeUnintentional returns true only if it won the CAS — i.e., this is
			// genuinely unintentional. If close() already won, OnError must not fire:
			// the intentional teardown path owns the error narrative.
			if !active.closeUnintentional(err, onClose) {
				return
			}
			if onErr != nil {
				onErr(err)
			}
			return
		}

		c.mu.Lock()
		fn := c.onMsg
		c.mu.Unlock()
		if fn != nil {
			fn(msg)
		}
	}
}

// Close sends a normal-closure frame and invokes OnClose exactly once.
// If a dial is in progress, it is aborted before returning. If the dial completes
// before cancellation takes effect, the dialAbort flag ensures Connect() discards
// the raw connection — no orphaned socket is left open.
// Safe to call concurrently with an in-flight network disconnect — CAS ensures
// exactly one path owns teardown; the other returns nil.
//
// ctx bounds the close handshake wait. If ctx expires, Close returns
// ErrorKindTimeout or ErrorKindCancelled, but the close frame was already sent.
// A background goroutine continues awaiting the peer's close acknowledgement and
// releases all connection resources within nhooyr.io/websocket's internal timeout
// (~5 s). Callers must not assume resources are released before Close returns
// when using a short-deadline ctx.
func (c *DefaultWebSocketConnection) Close(ctx context.Context) error {
	c.mu.Lock()
	active := c.active
	onClose := c.onClose
	dialCancel := c.dialCancel
	c.active = nil
	c.dialCancel = nil
	if c.connecting {
		// Signal any racing Connect() to discard its rawConn even if the dial succeeds
		// after dialCancel() fires (i.e., before context cancellation is observed).
		c.dialAbort = true
	}
	c.mu.Unlock()

	// Abort any in-flight dial.
	if dialCancel != nil {
		dialCancel()
	}

	if active == nil {
		if dialCancel != nil {
			// Dial was in progress and we aborted it; not an error.
			return nil
		}
		return &accelbyte.Error{
			Kind:    accelbyte.ErrorKindConfigError,
			Source:  accelbyte.ErrorSourceWebSocket,
			Message: "ws: not connected",
		}
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- active.close(websocket.StatusNormalClosure, "normal closure", onClose) }()

	select {
	case err := <-closeDone:
		return err
	case <-ctx.Done():
		return &accelbyte.Error{
			Kind:    ctxErrorKind(ctx),
			Source:  accelbyte.ErrorSourceWebSocket,
			Message: "ws: close timed out",
			Cause:   ctx.Err(),
		}
	}
}

// Send writes a text message to the connection.
// Concurrent Send calls are serialized via a per-connection write mutex,
// satisfying nhooyr.io/websocket's single-concurrent-writer contract.
func (c *DefaultWebSocketConnection) Send(ctx context.Context, msg []byte) error {
	c.mu.Lock()
	active := c.active
	c.mu.Unlock()
	if active == nil {
		return &accelbyte.Error{
			Kind:    accelbyte.ErrorKindConfigError,
			Source:  accelbyte.ErrorSourceWebSocket,
			Message: "ws: not connected",
		}
	}
	active.writeMu.Lock()
	defer active.writeMu.Unlock()
	if err := active.conn.Write(ctx, websocket.MessageText, msg); err != nil {
		kind := accelbyte.ErrorKindNetworkUnreachable
		if ctx.Err() != nil {
			kind = ctxErrorKind(ctx)
		}
		return &accelbyte.Error{
			Kind:    kind,
			Source:  accelbyte.ErrorSourceWebSocket,
			Message: "ws: send failed",
			Cause:   err,
		}
	}
	return nil
}

// OnMessage registers a callback invoked for each incoming message.
func (c *DefaultWebSocketConnection) OnMessage(fn func([]byte)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onMsg = fn
}

// OnError registers a callback invoked when a non-intentional read error occurs.
func (c *DefaultWebSocketConnection) OnError(fn func(error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onErr = fn
}

// OnClose registers a callback invoked when the connection is closed.
func (c *DefaultWebSocketConnection) OnClose(fn func(int, string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onClose = fn
}

// Ping sends a WebSocket ping control frame and waits for the pong; ManagedConnection uses
// it as the heartbeat. The read loop answers the pong, so it must be running (connected).
func (c *DefaultWebSocketConnection) Ping(ctx context.Context) error {
	c.mu.Lock()
	active := c.active
	c.mu.Unlock()
	if active == nil {
		return &accelbyte.Error{Kind: accelbyte.ErrorKindConfigError, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: not connected"}
	}
	if err := active.conn.Ping(ctx); err != nil {
		kind := accelbyte.ErrorKindNetworkUnreachable
		if ctx.Err() != nil {
			kind = ctxErrorKind(ctx)
		}
		return &accelbyte.Error{Kind: kind, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: ping failed", Cause: err}
	}
	return nil
}

var _ Pinger = (*DefaultWebSocketConnection)(nil)
