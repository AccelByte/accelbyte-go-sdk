// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package ws

import (
	"context"
	"net/http"
	"sync"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// StubConnection is an in-memory WebSocketConnection for tests: no network I/O. It records
// what is sent, lets a test deliver messages with Inject and simulate a server-side drop
// with Drop. It also implements Pinger. It is safe for concurrent use.
type StubConnection struct {
	// ConnectFn, when set, decides each Connect: return an error to fail the dial.
	ConnectFn func(url string, headers http.Header) error
	// PingFn, when set, decides each Ping.
	PingFn func() error

	mu        sync.Mutex
	connected bool
	urls      []string
	headers   []http.Header
	sent      [][]byte
	onMsg     func([]byte)
	onErr     func(error)
	onClose   func(int, string)
}

// NewStubConnection returns a disconnected stub.
func NewStubConnection() *StubConnection { return &StubConnection{} }

func (s *StubConnection) Connect(_ context.Context, url string, headers http.Header) error {
	s.mu.Lock()
	fn := s.ConnectFn
	s.mu.Unlock()
	if fn != nil {
		if err := fn(url, headers); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.connected {
		return &accelbyte.Error{Kind: accelbyte.ErrorKindConfigError, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: already connected; call Close before reconnecting"}
	}
	s.connected = true
	s.urls = append(s.urls, url)
	s.headers = append(s.headers, headers.Clone())
	return nil
}

func (s *StubConnection) Send(_ context.Context, msg []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.connected {
		return &accelbyte.Error{Kind: accelbyte.ErrorKindConfigError, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: not connected"}
	}
	s.sent = append(s.sent, append([]byte(nil), msg...))
	return nil
}

// Close disconnects and calls OnClose(1000, ...). Closing a disconnected stub is a no-op.
func (s *StubConnection) Close(_ context.Context) error {
	s.mu.Lock()
	was := s.connected
	s.connected = false
	fn := s.onClose
	s.mu.Unlock()
	if was && fn != nil {
		fn(1000, "normal closure")
	}
	return nil
}

func (s *StubConnection) Ping(_ context.Context) error {
	s.mu.Lock()
	fn, conn := s.PingFn, s.connected
	s.mu.Unlock()
	if !conn {
		return &accelbyte.Error{Kind: accelbyte.ErrorKindConfigError, Source: accelbyte.ErrorSourceWebSocket, Message: "ws: not connected"}
	}
	if fn != nil {
		return fn()
	}
	return nil
}

func (s *StubConnection) OnMessage(fn func([]byte))    { s.mu.Lock(); s.onMsg = fn; s.mu.Unlock() }
func (s *StubConnection) OnError(fn func(error))       { s.mu.Lock(); s.onErr = fn; s.mu.Unlock() }
func (s *StubConnection) OnClose(fn func(int, string)) { s.mu.Lock(); s.onClose = fn; s.mu.Unlock() }

// Inject delivers msg to the OnMessage handler as if the server sent it.
func (s *StubConnection) Inject(msg []byte) {
	s.mu.Lock()
	fn := s.onMsg
	s.mu.Unlock()
	if fn != nil {
		fn(msg)
	}
}

// Drop simulates the server (or network) ending the connection: OnError then OnClose(code).
func (s *StubConnection) Drop(code int, reason string) {
	s.mu.Lock()
	was := s.connected
	s.connected = false
	onErr, onClose := s.onErr, s.onClose
	s.mu.Unlock()
	if !was {
		return
	}
	if onErr != nil {
		onErr(&accelbyte.Error{Kind: accelbyte.ErrorKindNetworkUnreachable, Source: accelbyte.ErrorSourceWebSocket, Message: reason})
	}
	if onClose != nil {
		onClose(code, reason)
	}
}

// Connected reports whether the stub is connected.
func (s *StubConnection) Connected() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.connected }

// Sent returns a copy of every message sent so far.
func (s *StubConnection) Sent() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.sent...)
}

// Dialed returns the URLs and headers of every successful Connect.
func (s *StubConnection) Dialed() ([]string, []http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.urls...), append([]http.Header(nil), s.headers...)
}

var (
	_ accelbyte.WebSocketConnection = (*StubConnection)(nil)
	_ Pinger                        = (*StubConnection)(nil)
)
