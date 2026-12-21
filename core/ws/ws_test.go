// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package ws_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	ws "github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
	"nhooyr.io/websocket"
)

// echoServer starts a TLS test server that upgrades to WebSocket and echoes messages.
func echoServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		for {
			_, msg, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			if err := conn.Write(context.Background(), websocket.MessageText, msg); err != nil {
				return
			}
		}
	}))
}

// abruptServer accepts the upgrade then immediately closes with an abnormal status,
// producing an unclean disconnect on the client side.
func abruptServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.Close(websocket.StatusInternalError, "server error")
	}))
}

// slowDialServer accepts TCP but never completes the WebSocket handshake,
// making the client dial block until its context is cancelled.
// The returned channel is closed when the server has received the client's request,
// so callers can wait for a deterministic point before calling Close().
func slowDialServer(t *testing.T) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	reached := make(chan struct{})
	var once sync.Once
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(reached) }) // safe against HTTP retries
		<-r.Context().Done()
	}))
	return srv, reached
}

// wsURL converts a TLS test server URL (https://...) to its wss:// equivalent.
func wsURL(srv *httptest.Server) string {
	return "wss" + strings.TrimPrefix(srv.URL, "https")
}

// newConn returns a DefaultWebSocketConnection configured to trust the TLS test
// server's self-signed certificate. All tests must use this instead of
// ws.NewDefaultWebSocketConnection() directly when connecting to a local TLS server.
func newConn(srv *httptest.Server) accelbyte.WebSocketConnection {
	return ws.NewDefaultWebSocketConnection(ws.WithHTTPClient(srv.Client()))
}

func TestWebSocketConnectAndSend(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	conn := newConn(srv)
	received := make(chan []byte, 1)
	conn.OnMessage(func(msg []byte) { received <- msg })

	ctx := context.Background()
	if err := conn.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	if err := conn.Send(ctx, []byte("hello")); err != nil {
		t.Fatal(err)
	}

	select {
	case msg := <-received:
		if string(msg) != "hello" {
			t.Fatalf("expected hello, got %s", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for echo")
	}
}

func TestWebSocketOnClose_IntentionalClose(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	raw := newConn(srv).(*ws.DefaultWebSocketConnection)

	type closeResult struct {
		code   int
		reason string
	}
	closedCh := make(chan closeResult, 1)
	raw.OnClose(func(code int, reason string) {
		closedCh <- closeResult{code, reason}
	})

	ctx := context.Background()
	if err := raw.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}

	done := ws.ReadLoopDone(raw)
	if err := raw.Close(ctx); err != nil {
		t.Fatal(err)
	}

	select {
	case result := <-closedCh:
		if result.code != int(websocket.StatusNormalClosure) {
			t.Fatalf("expected code %d, got %d", websocket.StatusNormalClosure, result.code)
		}
		if result.reason != "normal closure" {
			t.Fatalf("expected reason 'normal closure', got %q", result.reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnClose not called after Close()")
	}

	// Wait for readLoop to exit before the test ends.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop did not exit")
	}
}

func TestWebSocketOnError_UnintentionalDisconnect(t *testing.T) {
	srv := abruptServer(t)
	defer srv.Close()

	conn := newConn(srv)

	errCh := make(chan error, 1)
	closedCh := make(chan int, 1)
	conn.OnError(func(err error) { errCh <- err })
	conn.OnClose(func(code int, _ string) { closedCh <- code })

	ctx := context.Background()
	if err := conn.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}

	// Server closes abnormally — client should see OnError AND OnClose.
	select {
	case <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("OnError not called after server disconnect")
	}
	select {
	case code := <-closedCh:
		if code == int(websocket.StatusNormalClosure) {
			t.Fatalf("unintentional close must not report StatusNormalClosure, got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnClose not called after server disconnect")
	}
}

func TestWebSocketOnError_SuppressedOnIntentionalClose(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	raw := newConn(srv).(*ws.DefaultWebSocketConnection)

	onErrCalled := make(chan struct{}, 1)
	closedCh := make(chan struct{}, 1)
	raw.OnError(func(_ error) { onErrCalled <- struct{}{} })
	raw.OnClose(func(_ int, _ string) { closedCh <- struct{}{} })

	ctx := context.Background()
	if err := raw.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}

	done := ws.ReadLoopDone(raw)
	if err := raw.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// Wait for OnClose (deterministic — fired by close() before cancel()).
	select {
	case <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("OnClose not called")
	}

	// Wait for readLoop to fully exit — after this, no more callbacks are possible.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop did not exit")
	}

	// Now assert deterministically: readLoop exited without firing OnError.
	select {
	case <-onErrCalled:
		t.Fatal("OnError must not be called for an intentional close")
	default:
		// Correct: channel is empty.
	}
}

func TestWebSocketSend_NotConnected(t *testing.T) {
	conn := ws.NewDefaultWebSocketConnection()
	err := conn.Send(context.Background(), []byte("hello"))
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Kind != accelbyte.ErrorKindConfigError {
		t.Fatalf("expected ErrorKindConfigError, got %v", sdkErr.Kind)
	}
}

func TestWebSocketClose_NotConnected(t *testing.T) {
	conn := ws.NewDefaultWebSocketConnection()
	err := conn.Close(context.Background())
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Kind != accelbyte.ErrorKindConfigError {
		t.Fatalf("expected ErrorKindConfigError, got %v", sdkErr.Kind)
	}
}

func TestWebSocketConnect_AlreadyConnected(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	conn := newConn(srv)
	ctx := context.Background()

	if err := conn.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	err := conn.Connect(ctx, wsURL(srv), nil)
	if err == nil {
		t.Fatal("expected error on second Connect, got nil")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Kind != accelbyte.ErrorKindConfigError {
		t.Fatalf("expected ErrorKindConfigError, got %v", sdkErr.Kind)
	}
}

func TestWebSocketClose_DuringDial(t *testing.T) {
	srv, dialReached := slowDialServer(t)
	defer srv.Close()

	raw := newConn(srv).(*ws.DefaultWebSocketConnection)

	ctx := context.Background()
	dialErr := make(chan error, 1)
	go func() {
		dialErr <- raw.Connect(ctx, wsURL(srv), nil)
	}()

	// Wait until the server has received the client's request — the dial is now in flight.
	select {
	case <-dialReached:
	case <-time.After(2 * time.Second):
		t.Fatal("server never received dial request")
	}

	// Close() while dial is in progress must abort the dial.
	if err := raw.Close(ctx); err != nil {
		t.Fatalf("Close during dial returned error: %v", err)
	}

	// Connect must now return an error (dial aborted).
	select {
	case err := <-dialErr:
		if err == nil {
			t.Fatal("expected Connect to fail after dial aborted, got nil")
		}
		var sdkErr *accelbyte.Error
		if !errors.As(err, &sdkErr) {
			t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
		}
		if sdkErr.Kind != accelbyte.ErrorKindCancelled {
			t.Fatalf("expected ErrorKindCancelled, got %v", sdkErr.Kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Connect did not return after dial aborted")
	}

	// No connection is left open after aborted dial.
	if err := raw.Close(ctx); err == nil {
		t.Fatal("expected error on Close after aborted dial, got nil")
	}
}

// TestWebSocketClose_RacingFastDial exercises the case where Close() is called while
// Connect() is dialing a fast server that completes before dialCancel() takes effect.
// The dialAbort flag ensures Connect() discards the raw connection in this race — no
// orphaned socket or goroutine is left open regardless of scheduling order.
func TestWebSocketClose_RacingFastDial(t *testing.T) {
	srv := echoServer(t) // fast server — completes handshake immediately
	defer srv.Close()

	const iterations = 200
	for i := range iterations {
		raw := newConn(srv).(*ws.DefaultWebSocketConnection)
		ctx := context.Background()

		connectErr := make(chan error, 1)
		go func() { connectErr <- raw.Connect(ctx, wsURL(srv), nil) }()

		// Call Close() immediately without any synchronization — the dial may or may not
		// have completed. Both outcomes are valid; what must never happen is that both
		// Connect() and Close() succeed while a live connection remains open.
		closeErr := raw.Close(ctx)

		connectResult := <-connectErr

		switch {
		case connectResult == nil && closeErr == nil:
			// Both succeeded — impossible if dialAbort is working: Connect published
			// active, then Close should have found it and closed it. This combination
			// is actually valid when the race goes: Connect fully completes (sets active),
			// Close picks up active and closes it. Verify nothing is left open.
			if err := raw.Close(ctx); err == nil {
				t.Fatalf("iteration %d: second Close() succeeded — active connection leaked", i)
			}
		case connectResult != nil && closeErr == nil:
			// Dial was aborted (either by cancel or dialAbort flag). No connection left.
			var sdkErr *accelbyte.Error
			if !errors.As(connectResult, &sdkErr) {
				t.Fatalf("iteration %d: expected *accelbyte.Error from Connect, got %T: %v", i, connectResult, connectResult)
			}
			// After aborted dial, Close() must return "not connected".
			if err := raw.Close(ctx); err == nil {
				t.Fatalf("iteration %d: Close() after aborted dial returned nil — connection leaked", i)
			}
		case connectResult == nil && closeErr != nil:
			// Close() ran before the Connect goroutine was scheduled (pre-connect Close).
			// Connect() then ran unimpeded and installed active. This is valid — it is
			// NOT the dial-races-Close scenario we're testing, just unfortunate scheduling.
			// The live connection is our responsibility; clean it up and move on.
			// A failed close handshake ("ws: close failed", peer dropped the socket first)
			// still tears the connection down (closed flag set, read context cancelled),
			// so it is not a leak. Only other errors fail the test.
			if err := raw.Close(ctx); err != nil {
				var sdkErr *accelbyte.Error
				if !errors.As(err, &sdkErr) || sdkErr.Message != "ws: close failed" {
					t.Fatalf("iteration %d: pre-connect Close scenario, cleanup Close failed: %v", i, err)
				}
			}
			continue
		default:
			// Both errored — fine, nothing open.
		}
		// Invariant: after any handled outcome, no connection must remain open.
		if err := raw.Close(ctx); err == nil {
			t.Fatalf("iteration %d: connectResult=%v closeErr=%v — extra Close() succeeded, connection leaked", i, connectResult, closeErr)
		}
	}
}

func TestWebSocketReconnect(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	raw := newConn(srv).(*ws.DefaultWebSocketConnection)
	ctx := context.Background()

	// Track all OnClose and OnError invocations across both rounds.
	var closeCount, errCount atomic.Int32
	raw.OnClose(func(_ int, _ string) { closeCount.Add(1) })
	raw.OnError(func(_ error) { errCount.Add(1) })

	for round := range 2 {
		received := make(chan []byte, 1)
		raw.OnMessage(func(msg []byte) { received <- msg })

		if err := raw.Connect(ctx, wsURL(srv), nil); err != nil {
			t.Fatalf("round %d: Connect failed: %v", round, err)
		}

		done := ws.ReadLoopDone(raw)

		if err := raw.Send(ctx, []byte("ping")); err != nil {
			t.Fatalf("round %d: Send failed: %v", round, err)
		}
		select {
		case got := <-received:
			if string(got) != "ping" {
				t.Fatalf("round %d: expected ping, got %q", round, got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("round %d: timeout waiting for echo", round)
		}

		if err := raw.Close(ctx); err != nil {
			t.Fatalf("round %d: Close failed: %v", round, err)
		}

		// Wait for readLoop to exit — deterministic quiescence, no sleep needed.
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("round %d: readLoop did not exit", round)
		}

		wantClose := int32(round + 1)
		if n := closeCount.Load(); n != wantClose {
			t.Fatalf("round %d: expected %d OnClose calls, got %d (stale/spurious close?)", round, wantClose, n)
		}
		if n := errCount.Load(); n != 0 {
			t.Fatalf("round %d: expected 0 OnError calls, got %d (spurious error from old readLoop?)", round, n)
		}
	}
}

func TestWebSocketReconnect_AfterUnintentionalDisconnect(t *testing.T) {
	srv := abruptServer(t)
	defer srv.Close()

	raw := newConn(srv).(*ws.DefaultWebSocketConnection)
	ctx := context.Background()

	disconnected := make(chan struct{}, 1)
	raw.OnError(func(_ error) { disconnected <- struct{}{} })

	if err := raw.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}

	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("OnError not called after server disconnect")
	}

	// After unintentional disconnect, Connect must succeed without calling Close first.
	echoSrv := echoServer(t)
	defer echoSrv.Close()

	received := make(chan []byte, 1)
	raw.OnMessage(func(msg []byte) { received <- msg })

	if err := raw.Connect(ctx, wsURL(echoSrv), nil); err != nil {
		t.Fatalf("Connect after unintentional disconnect failed: %v", err)
	}
	defer raw.Close(ctx)

	if err := raw.Send(ctx, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-received:
		if string(msg) != "hello" {
			t.Fatalf("expected hello, got %s", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for echo after reconnect")
	}
}

func TestWebSocketSend_AfterClose(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	conn := newConn(srv)
	ctx := context.Background()

	if err := conn.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}

	err := conn.Send(ctx, []byte("after close"))
	if err == nil {
		t.Fatal("expected error after Close, got nil")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Kind != accelbyte.ErrorKindConfigError {
		t.Fatalf("expected ErrorKindConfigError, got %v", sdkErr.Kind)
	}
}

func TestWebSocketClose_AfterClose(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	conn := newConn(srv)
	ctx := context.Background()

	if err := conn.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}

	err := conn.Close(ctx)
	if err == nil {
		t.Fatal("expected error on second Close, got nil")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Kind != accelbyte.ErrorKindConfigError {
		t.Fatalf("expected ErrorKindConfigError, got %v", sdkErr.Kind)
	}
}

func TestWebSocketSend_WriteFailure(t *testing.T) {
	srv := abruptServer(t)
	defer srv.Close()

	conn := newConn(srv)

	disconnected := make(chan struct{})
	conn.OnError(func(_ error) { close(disconnected) })

	ctx := context.Background()
	if err := conn.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}

	select {
	case <-disconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not disconnect")
	}

	err := conn.Send(ctx, []byte("after disconnect"))
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Source != accelbyte.ErrorSourceWebSocket {
		t.Fatalf("expected ErrorSourceWebSocket, got %v", sdkErr.Source)
	}
}

func TestWebSocketSend_Concurrent(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	conn := newConn(srv)
	conn.OnMessage(func(_ []byte) {}) // drain messages

	ctx := context.Background()
	if err := conn.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	const goroutines = 20
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for i := range goroutines {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := conn.Send(ctx, []byte("msg")); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Errorf("concurrent Send error: %v", err)
	}
}

func TestWebSocketConnect_CtxCancellationClosesConnection(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	raw := newConn(srv).(*ws.DefaultWebSocketConnection)

	errCh := make(chan error, 1)
	closedCh := make(chan struct{}, 1)
	raw.OnError(func(err error) { errCh <- err })
	raw.OnClose(func(_ int, _ string) { closedCh <- struct{}{} })

	ctx, cancel := context.WithCancel(context.Background())
	if err := raw.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}

	done := ws.ReadLoopDone(raw)
	cancel()

	select {
	case <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("OnError not called after ctx cancellation")
	}
	select {
	case <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("OnClose not called after ctx cancellation")
	}

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop did not exit after ctx cancellation")
	}
}

func TestWebSocketOnClose_ExactlyOnce(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	raw := newConn(srv).(*ws.DefaultWebSocketConnection)

	var callCount atomic.Int32
	closedCh := make(chan struct{}, 1)
	raw.OnClose(func(_ int, _ string) {
		callCount.Add(1)
		select {
		case closedCh <- struct{}{}:
		default:
		}
	})

	ctx := context.Background()
	if err := raw.Connect(ctx, wsURL(srv), nil); err != nil {
		t.Fatal(err)
	}

	done := ws.ReadLoopDone(raw)
	raw.Close(ctx)

	select {
	case <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("OnClose not called")
	}

	// Wait for readLoop to exit — after this, no further callbacks are possible.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop did not exit")
	}

	if n := callCount.Load(); n != 1 {
		t.Fatalf("OnClose called %d times, expected exactly 1", n)
	}
}

// TestWebSocketConnect_CancelableParentCtx_NoLeak verifies that repeated Connect/Close
// cycles against a cancelable parent context do not accumulate goroutines or context
// registrations. context.Background() masks this class of leak because its Done() is
// nil and WithCancel never registers a child; this test uses a real cancelable parent.
func TestWebSocketConnect_CancelableParentCtx_NoLeak(t *testing.T) {
	srv := echoServer(t)
	defer srv.Close()

	parentCtx, parentCancel := context.WithCancel(context.Background())
	defer parentCancel()

	conn := newConn(srv)
	conn.OnMessage(func(_ []byte) {})

	// Warm up: let the runtime settle before measuring.
	for range 3 {
		if err := conn.Connect(parentCtx, wsURL(srv), nil); err != nil {
			t.Fatal(err)
		}
		if err := conn.Close(parentCtx); err != nil {
			t.Fatal(err)
		}
	}
	runtime.GC()
	runtime.Gosched()
	baseline := runtime.NumGoroutine()

	const cycles = 50
	for i := range cycles {
		if err := conn.Connect(parentCtx, wsURL(srv), nil); err != nil {
			t.Fatalf("cycle %d: Connect failed: %v", i, err)
		}
		if err := conn.Close(parentCtx); err != nil {
			t.Fatalf("cycle %d: Close failed: %v", i, err)
		}
	}
	runtime.GC()
	runtime.Gosched()
	after := runtime.NumGoroutine()

	// Allow a small tolerance for background runtime goroutines.
	const tolerance = 5
	if after > baseline+tolerance {
		t.Fatalf("goroutine leak detected: baseline=%d after=%d (delta=%d > tolerance=%d)",
			baseline, after, after-baseline, tolerance)
	}
}

// TestWebSocketConnect_DialFailure_NetworkUnreachable dials a port that is guaranteed
// to refuse connections (bind then immediately close the listener). The dial must fail
// with ErrorKindNetworkUnreachable — not ErrorKindCancelled — confirming that
// ctxErrorKind is evaluated before dialCancel() on the error path.
func TestWebSocketConnect_DialFailure_NetworkUnreachable(t *testing.T) {
	// Bind a listener to claim an ephemeral port, then immediately close it so
	// the port is unreachable. This produces a genuine "connection refused" error.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to allocate port: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	conn := ws.NewDefaultWebSocketConnection()
	err = conn.Connect(context.Background(), "wss://"+addr, nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Kind != accelbyte.ErrorKindNetworkUnreachable {
		t.Fatalf("expected ErrorKindNetworkUnreachable, got %v", sdkErr.Kind)
	}
}

// TestWebSocketConnect_DialFailure_Timeout dials a slow server with a short-deadline
// context and no explicit Close(). The dial must fail with ErrorKindTimeout — not
// ErrorKindCancelled — confirming that ctxErrorKind reads the parent ctx deadline,
// not the already-cancelled dialCtx.
func TestWebSocketConnect_DialFailure_Timeout(t *testing.T) {
	srv, _ := slowDialServer(t)
	defer srv.Close()

	// Short deadline — the slow server will not upgrade within this window.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	conn := newConn(srv)
	err := conn.Connect(ctx, wsURL(srv), nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var sdkErr *accelbyte.Error
	if !errors.As(err, &sdkErr) {
		t.Fatalf("expected *accelbyte.Error, got %T: %v", err, err)
	}
	if sdkErr.Kind != accelbyte.ErrorKindTimeout {
		t.Fatalf("expected ErrorKindTimeout, got %v", sdkErr.Kind)
	}
}
