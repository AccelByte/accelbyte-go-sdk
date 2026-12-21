// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package ws_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
	"nhooyr.io/websocket"
)

// stubFactory hands out StubConnections and remembers them.
type stubFactory struct {
	mu    sync.Mutex
	stubs []*ws.StubConnection
	// connectFn is installed on every new stub (nil = always succeed).
	connectFn func(attempt int) error
}

func (f *stubFactory) New() accelbyte.WebSocketConnection {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := ws.NewStubConnection()
	n := len(f.stubs)
	fn := f.connectFn
	s.ConnectFn = func(string, http.Header) error {
		if fn != nil {
			return fn(n)
		}
		return nil
	}
	f.stubs = append(f.stubs, s)
	return s
}

func (f *stubFactory) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.stubs) }
func (f *stubFactory) at(i int) *ws.StubConnection {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stubs[i]
}

func fastPolicy(max int) ws.ReconnectPolicy {
	return ws.ReconnectPolicy{MaxAttempts: max, BaseDelay: 2 * time.Millisecond, MaxDelay: 10 * time.Millisecond, Multiplier: 2}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

type events struct {
	mu                          sync.Mutex
	closes, reconnected, outage int
	disc                        []int
	attempts                    []ws.ReconnectAttempt
	msgs                        []string
	closeCodes                  []int
}

func (e *events) attach(m *ws.ManagedConnection) {
	m.OnClose(func(code int, _ string) {
		e.mu.Lock()
		e.closes++
		e.closeCodes = append(e.closeCodes, code)
		e.mu.Unlock()
	})
	m.OnDisconnected(func(code int, _ string) { e.mu.Lock(); e.disc = append(e.disc, code); e.mu.Unlock() })
	m.OnReconnected(func() { e.mu.Lock(); e.reconnected++; e.mu.Unlock() })
	m.OnReconnectAttempt(func(a ws.ReconnectAttempt) { e.mu.Lock(); e.attempts = append(e.attempts, a); e.mu.Unlock() })
	m.OnMassiveOutage(func(time.Duration) { e.mu.Lock(); e.outage++; e.mu.Unlock() })
	m.OnMessage(func(b []byte) { e.mu.Lock(); e.msgs = append(e.msgs, string(b)); e.mu.Unlock() })
}

func (e *events) get(f func(*events) int) int { e.mu.Lock(); defer e.mu.Unlock(); return f(e) }

func TestManagedFirstConnectFailureIsReturnedAndNotRetried(t *testing.T) {
	f := &stubFactory{connectFn: func(int) error { return errors.New("refused") }}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(5)), ws.WithPingInterval(0))
	if err := m.Connect(context.Background(), "wss://x", nil); err == nil {
		t.Fatal("want the dial error")
	}
	time.Sleep(30 * time.Millisecond)
	if f.count() != 1 || m.State() != ws.StateDisconnected {
		t.Fatalf("dials=%d state=%v", f.count(), m.State())
	}
	if err := m.Send(context.Background(), []byte("x")); err == nil {
		t.Fatal("Send must fail while disconnected")
	}
}

func TestManagedReconnectsAfterDropAndKeepsDelivering(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(5)), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	if err := m.Connect(context.Background(), "wss://lobby", http.Header{"X-Static": {"1"}}); err != nil {
		t.Fatal(err)
	}
	f.at(0).Inject([]byte("one"))
	f.at(0).Drop(1006, "boom")

	eventually(t, "reconnect", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })
	if m.State() != ws.StateConnected || f.count() != 2 {
		t.Fatalf("state=%v dials=%d", m.State(), f.count())
	}
	f.at(1).Inject([]byte("two"))
	if err := m.Send(context.Background(), []byte("hello")); err != nil || len(f.at(1).Sent()) != 1 {
		t.Fatalf("Send after reconnect: %v", err)
	}
	urls, hdrs := f.at(1).Dialed()
	if urls[0] != "wss://lobby" || hdrs[0].Get("X-Static") != "1" {
		t.Fatalf("reconnect must reuse url and headers: %v %v", urls, hdrs)
	}
	if got := ev.get(func(e *events) int { return len(e.msgs) }); got != 2 {
		t.Fatalf("messages = %d, want 2 (OnMessage must survive a reconnect)", got)
	}
	if ev.get(func(e *events) int { return e.closes }) != 0 {
		t.Fatal("OnClose must not fire for a drop that was recovered")
	}
	if ev.disc[0] != 1006 || ev.attempts[0].Attempt != 1 || ev.attempts[0].Code != 1006 {
		t.Fatalf("events: disc=%v attempts=%v", ev.disc, ev.attempts)
	}
}

func TestManagedSendFailsWhileReconnecting(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n >= 1 {
			return errors.New("down")
		}
		return nil
	}}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(1000)), ws.WithPingInterval(0))
	if err := m.Connect(context.Background(), "wss://x", nil); err != nil {
		t.Fatal(err)
	}
	f.at(0).Drop(1006, "x")
	eventually(t, "Reconnecting", func() bool { return m.State() == ws.StateReconnecting })
	if err := m.Send(context.Background(), []byte("x")); err == nil {
		t.Fatal("Send while reconnecting must fail")
	}
	_ = m.Close(context.Background())
}

func TestManagedBackoffGrowsAndInjectsFreshHeaders(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n >= 1 && n <= 3 { // first reconnect attempts fail
			return errors.New("down")
		}
		return nil
	}}
	var tokens atomic.Int32
	hp := func(context.Context) (http.Header, error) {
		h := http.Header{}
		h.Set("Authorization", "Bearer t"+string(rune('0'+tokens.Add(1))))
		return h, nil
	}
	pol := ws.ReconnectPolicy{MaxAttempts: 10, BaseDelay: 4 * time.Millisecond, MaxDelay: 12 * time.Millisecond, Multiplier: 2}
	m := ws.NewManaged(f.New, ws.WithPolicy(pol), ws.WithPingInterval(0), ws.WithHeaderProvider(hp))
	var ev events
	ev.attach(m)
	if err := m.Connect(context.Background(), "wss://x", nil); err != nil {
		t.Fatal(err)
	}
	f.at(0).Drop(1006, "x")
	eventually(t, "reconnected", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })

	ev.mu.Lock()
	delays := []time.Duration{}
	for _, a := range ev.attempts {
		delays = append(delays, a.Delay)
	}
	ev.mu.Unlock()
	want := []time.Duration{4 * time.Millisecond, 8 * time.Millisecond, 12 * time.Millisecond, 12 * time.Millisecond}
	if len(delays) != 4 {
		t.Fatalf("attempts = %v", delays)
	}
	for i := range want {
		if delays[i] != want[i] {
			t.Fatalf("delays = %v, want %v", delays, want)
		}
	}
	// the provider ran for the first dial and for every reconnect attempt
	if tokens.Load() != 5 {
		t.Fatalf("header provider calls = %d, want 5", tokens.Load())
	}
	_, hdrs := f.at(f.count() - 1).Dialed()
	if hdrs[0].Get("Authorization") != "Bearer t5" {
		t.Fatalf("final dial Authorization = %q", hdrs[0].Get("Authorization"))
	}
}

func TestManagedPolicyGivesUpAfterMaxAttempts(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n >= 1 {
			return errors.New("down")
		}
		return nil
	}}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(3)), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1011, "server error")
	eventually(t, "give up", func() bool { return ev.get(func(e *events) int { return e.closes }) == 1 })
	if m.State() != ws.StateDisconnected || f.count() != 4 || len(ev.attempts) != 3 {
		t.Fatalf("state=%v dials=%d attempts=%d", m.State(), f.count(), len(ev.attempts))
	}
	if ev.closeCodes[0] != 1011 {
		t.Fatalf("final close code = %v", ev.closeCodes)
	}
	// after giving up the connection can be started again
	f.connectFn = nil
	if err := m.Connect(context.Background(), "wss://x", nil); err != nil {
		t.Fatalf("Connect after give-up: %v", err)
	}
	_ = m.Close(context.Background())
}

func TestManagedServerPolicyReconnectsWithinBudget(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n >= 1 && n <= 3 {
			return errors.New("down")
		}
		return nil
	}}
	p := ws.ServerDefaultPolicy()
	p.BaseDelay, p.MaxDelay = time.Millisecond, 2*time.Millisecond
	m := ws.NewManaged(f.New, ws.WithPolicy(p), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1006, "x")
	eventually(t, "reconnected after 3 failures", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })
	_ = m.Close(context.Background())
}

func TestManagedServerPolicyGivesUpAfterTenAttempts(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n >= 1 {
			return errors.New("down")
		}
		return nil
	}}
	p := ws.ServerDefaultPolicy()
	p.BaseDelay, p.MaxDelay = time.Millisecond, 2*time.Millisecond
	if p.MaxAttempts != 10 || p.TotalTimeout != time.Minute {
		t.Fatalf("ServerDefaultPolicy budget = %d attempts / %v, want 10 / 1m", p.MaxAttempts, p.TotalTimeout)
	}
	m := ws.NewManaged(f.New, ws.WithPolicy(p), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1006, "x")
	eventually(t, "gave up", func() bool { return ev.get(func(e *events) int { return e.closes }) == 1 })
	if f.count() != 11 || ev.get(func(e *events) int { return e.reconnected }) != 0 {
		t.Fatalf("dials = %d, want 1 + 10 attempts", f.count())
	}
}

func TestManagedZeroTotalTimeoutUsesDefault(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPolicy(ws.ReconnectPolicy{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond}), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1006, "x")
	eventually(t, "reconnected", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })
	_ = m.Close(context.Background())
}

// recLogger records Warn entries (message and fields) for assertions.
type recLogger struct {
	mu    sync.Mutex
	warns []recEntry
}

type recEntry struct {
	msg    string
	fields map[string]any
}

func (r *recLogger) Info(string, ...accelbyte.LogField)  {}
func (r *recLogger) Debug(string, ...accelbyte.LogField) {}
func (r *recLogger) Error(string, ...accelbyte.LogField) {}
func (r *recLogger) Trace(string, ...accelbyte.LogField) {}
func (r *recLogger) Warn(msg string, fields ...accelbyte.LogField) {
	e := recEntry{msg: msg, fields: map[string]any{}}
	for _, f := range fields {
		e.fields[f.Key] = f.Value
	}
	r.mu.Lock()
	r.warns = append(r.warns, e)
	r.mu.Unlock()
}

func (r *recLogger) withMsg(msg string) []recEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []recEntry
	for _, e := range r.warns {
		if e.msg == msg {
			out = append(out, e)
		}
	}
	return out
}

func TestManagedReconnectAttemptLogsWarn(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n == 1 || n == 2 { // the first two reconnect attempts fail
			return errors.New("down")
		}
		return nil
	}}
	rec := &recLogger{}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(5)), ws.WithPingInterval(0), ws.WithLogger(rec))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1006, "x")
	eventually(t, "reconnected", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })
	attempts := rec.withMsg("websocket reconnect attempt")
	if len(attempts) != 3 {
		t.Fatalf("warn entries per attempt = %d, want 3", len(attempts))
	}
	for i, e := range attempts {
		if e.fields["attempt"] != i+1 || e.fields["max_attempts"] != 5 || e.fields["code"] != 1006 {
			t.Fatalf("attempt %d fields = %v", i+1, e.fields)
		}
		if _, ok := e.fields["delay_ms"]; !ok {
			t.Fatalf("attempt %d has no delay_ms: %v", i+1, e.fields)
		}
	}
	if len(rec.withMsg("websocket reconnect failed")) != 2 {
		t.Fatalf("failed attempts must also warn")
	}
	_ = m.Close(context.Background())
}

func TestManagedTotalTimeoutGivesUp(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n >= 1 {
			return errors.New("down")
		}
		return nil
	}}
	p := ws.ReconnectPolicy{MaxAttempts: 1000, TotalTimeout: 40 * time.Millisecond, BaseDelay: 5 * time.Millisecond, MaxDelay: 5 * time.Millisecond}
	m := ws.NewManaged(f.New, ws.WithPolicy(p), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1006, "x")
	eventually(t, "timeout give-up", func() bool { return ev.get(func(e *events) int { return e.closes }) == 1 })
}

func TestManagedCloseCodeOverrides(t *testing.T) {
	p := fastPolicy(5)
	p.CodeActions = map[int]ws.CloseAction{1008: ws.CloseStop}
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPolicy(p), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1008, "policy violation")
	eventually(t, "final close", func() bool { return ev.get(func(e *events) int { return e.closes }) == 1 })
	time.Sleep(20 * time.Millisecond)
	if f.count() != 1 || ev.closeCodes[0] != 1008 {
		t.Fatalf("CloseStop must not reconnect: dials=%d codes=%v", f.count(), ev.closeCodes)
	}

	// CloseReconnect wins over a policy that would not reconnect
	p2 := fastPolicy(0)
	p2.CodeActions = map[int]ws.CloseAction{1001: ws.CloseReconnect}
	f2 := &stubFactory{}
	m2 := ws.NewManaged(f2.New, ws.WithPolicy(p2), ws.WithPingInterval(0))
	var ev2 events
	ev2.attach(m2)
	_ = m2.Connect(context.Background(), "wss://x", nil)
	f2.at(0).Drop(1001, "going away")
	eventually(t, "forced reconnect", func() bool { return ev2.get(func(e *events) int { return e.reconnected }) == 1 })
	f2.at(1).Drop(1006, "x") // no override: MaxAttempts 0 => ends
	eventually(t, "close", func() bool { return ev2.get(func(e *events) int { return e.closes }) == 1 })
}

func TestManagedGaveUpFiresOncePerOutageAfterOnClose(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n >= 1 {
			return errors.New("down")
		}
		return nil
	}}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(2)), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	var mu sync.Mutex
	gaveUp, closesAtGiveUp := 0, -1
	m.OnGaveUp(func() {
		mu.Lock()
		gaveUp++
		closesAtGiveUp = ev.get(func(e *events) int { return e.closes })
		mu.Unlock()
	})
	if err := m.Connect(context.Background(), "wss://x", nil); err != nil {
		t.Fatal(err)
	}
	f.at(0).Drop(1006, "boom")

	eventually(t, "give up", func() bool { mu.Lock(); defer mu.Unlock(); return gaveUp == 1 })
	mu.Lock()
	defer mu.Unlock()
	if closesAtGiveUp != 1 || ev.get(func(e *events) int { return e.reconnected }) != 0 {
		t.Fatalf("closes at give-up = %d, want 1 (OnClose runs first)", closesAtGiveUp)
	}
}

func TestDefaultPoliciesAndTheirCloseCodes(t *testing.T) {
	client := ws.ClientDefaultPolicy()
	for _, code := range []int{4001, 4002, 4003, 4004} {
		if client.CodeActions[code] != ws.CloseStop {
			t.Fatalf("ClientDefaultPolicy must stop on %d", code)
		}
	}
	if len(client.CodeActions) != 4 {
		t.Fatalf("unexpected client code actions: %v", client.CodeActions)
	}
	if server := ws.ServerDefaultPolicy(); len(server.CodeActions) != 0 {
		t.Fatalf("ServerDefaultPolicy retries on any code, got %v", server.CodeActions)
	}
}

func TestManagedClientDefaultStopsAtAnApplicationCloseCode(t *testing.T) {
	f := &stubFactory{}
	p := ws.ClientDefaultPolicy()
	p.BaseDelay, p.MaxDelay = time.Millisecond, 2*time.Millisecond
	m := ws.NewManaged(f.New, ws.WithPolicy(p), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	gaveUp := make(chan struct{}, 1)
	m.OnGaveUp(func() { gaveUp <- struct{}{} })
	_ = m.Connect(context.Background(), "wss://x", nil)

	f.at(0).Drop(4002, "server going away")

	select {
	case <-gaveUp:
	case <-time.After(3 * time.Second):
		t.Fatal("close code 4002 must end the connection")
	}
	if f.count() != 1 || ev.get(func(e *events) int { return e.reconnected }) != 0 {
		t.Fatalf("no reconnect expected, dials=%d", f.count())
	}
}

func TestManagedGaveUpIsNotFiredByAnExplicitClose(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(5)), ws.WithPingInterval(0))
	gaveUp := make(chan struct{}, 1)
	m.OnGaveUp(func() { gaveUp <- struct{}{} })
	_ = m.Connect(context.Background(), "wss://x", nil)
	_ = m.Close(context.Background())
	select {
	case <-gaveUp:
		t.Fatal("an explicit Close is not a give-up")
	case <-time.After(30 * time.Millisecond):
	}
}

func TestManagedExplicitCloseDoesNotReconnect(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(5)), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(context.Background()); err != nil { // idempotent
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if f.count() != 1 || m.State() != ws.StateDisconnected {
		t.Fatalf("dials=%d state=%v", f.count(), m.State())
	}
	if ev.get(func(e *events) int { return e.closes }) != 1 || ev.closeCodes[0] != 1000 || len(ev.disc) != 0 {
		t.Fatalf("closes=%d codes=%v disc=%v", ev.closes, ev.closeCodes, ev.disc)
	}
}

func TestManagedCloseStopsReconnectLoop(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n >= 1 {
			return errors.New("down")
		}
		return nil
	}}
	p := ws.ReconnectPolicy{MaxAttempts: 1000, BaseDelay: 5 * time.Millisecond, MaxDelay: 5 * time.Millisecond}
	m := ws.NewManaged(f.New, ws.WithPolicy(p), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1006, "x")
	eventually(t, "loop running", func() bool { return f.count() >= 3 })
	_ = m.Close(context.Background())
	n := f.count()
	time.Sleep(40 * time.Millisecond)
	if f.count() > n+1 {
		t.Fatalf("reconnect loop kept dialing after Close: %d -> %d", n, f.count())
	}
	if ev.get(func(e *events) int { return e.closes }) != 1 {
		t.Fatalf("OnClose fired %d times", ev.closes)
	}
}

func TestManagedHeartbeatPingFailureTriggersReconnect(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(5)), ws.WithPingInterval(5*time.Millisecond))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	var pings atomic.Int32
	f.at(0).PingFn = func() error {
		if pings.Add(1) >= 3 {
			return errors.New("no pong")
		}
		return nil
	}
	eventually(t, "reconnect after dead heartbeat", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })
	if pings.Load() < 3 || f.count() != 2 {
		t.Fatalf("pings=%d dials=%d", pings.Load(), f.count())
	}
	if !strings.Contains(m.State().String(), "Connected") {
		t.Fatalf("state=%v", m.State())
	}
	_ = m.Close(context.Background())
}

// textOnly hides Ping so the managed connection falls back to the heartbeat message.
type textOnly struct{ accelbyte.WebSocketConnection }

func TestManagedHeartbeatMessageFallback(t *testing.T) {
	var stubs []*ws.StubConnection
	var mu sync.Mutex
	factory := func() accelbyte.WebSocketConnection {
		s := ws.NewStubConnection()
		mu.Lock()
		stubs = append(stubs, s)
		mu.Unlock()
		return textOnly{s}
	}
	m := ws.NewManaged(factory, ws.WithPolicy(fastPolicy(3)), ws.WithPingInterval(5*time.Millisecond), ws.WithHeartbeatMessage([]byte("hb")))
	_ = m.Connect(context.Background(), "wss://x", nil)
	mu.Lock()
	first := stubs[0]
	mu.Unlock()
	eventually(t, "heartbeat frames", func() bool { return len(first.Sent()) >= 2 })
	if string(first.Sent()[0]) != "hb" {
		t.Fatalf("heartbeat payload = %q", first.Sent()[0])
	}
	_ = m.Close(context.Background())
}

func TestManagedNoHeartbeatWithoutPingerOrMessage(t *testing.T) {
	var s *ws.StubConnection
	m := ws.NewManaged(func() accelbyte.WebSocketConnection { s = ws.NewStubConnection(); return textOnly{s} },
		ws.WithPingInterval(2*time.Millisecond))
	_ = m.Connect(context.Background(), "wss://x", nil)
	time.Sleep(20 * time.Millisecond)
	if len(s.Sent()) != 0 {
		t.Fatal("nothing may be sent without a Pinger or heartbeat message")
	}
	_ = m.Close(context.Background())
}

func TestManagedMassiveOutageFiresOncePerOutage(t *testing.T) {
	var down atomic.Bool
	f := &stubFactory{connectFn: func(int) error {
		if down.Load() {
			return errors.New("down")
		}
		return nil
	}}
	p := ws.ReconnectPolicy{MaxAttempts: 1000, BaseDelay: 3 * time.Millisecond, MaxDelay: 3 * time.Millisecond}
	m := ws.NewManaged(f.New, ws.WithPolicy(p), ws.WithPingInterval(0), ws.WithMassiveOutageThreshold(30*time.Millisecond))
	var ev events
	ev.attach(m)
	_ = m.Connect(context.Background(), "wss://x", nil)
	down.Store(true)
	f.at(0).Drop(1006, "x")
	eventually(t, "massive outage", func() bool { return ev.get(func(e *events) int { return e.outage }) == 1 })
	time.Sleep(60 * time.Millisecond)
	if ev.get(func(e *events) int { return e.outage }) != 1 {
		t.Fatal("OnMassiveOutage must fire once per outage")
	}
	down.Store(false)
	eventually(t, "recovered", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })

	// a short outage below the threshold does not fire
	f.at(f.count()-1).Drop(1006, "blip")
	eventually(t, "second recovery", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 2 })
	time.Sleep(50 * time.Millisecond)
	if ev.get(func(e *events) int { return e.outage }) != 1 {
		t.Fatal("recovered quickly: no new outage event expected")
	}
	_ = m.Close(context.Background())
}

func TestManagedConnectContextCancelsOnlyTheDial(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPingInterval(0))
	ctx, cancel := context.WithCancel(context.Background())
	if err := m.Connect(ctx, "wss://x", nil); err != nil {
		t.Fatal(err)
	}
	cancel() // after the handshake: the connection must stay up
	time.Sleep(20 * time.Millisecond)
	if m.State() != ws.StateConnected {
		t.Fatalf("state = %v; ctx only bounds the first dial", m.State())
	}
	_ = m.Close(context.Background())
}

func TestManagedAlreadyConnected(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPingInterval(0))
	_ = m.Connect(context.Background(), "wss://x", nil)
	var e *accelbyte.Error
	if err := m.Connect(context.Background(), "wss://x", nil); !errors.As(err, &e) || e.Kind != accelbyte.ErrorKindConfigError {
		t.Fatalf("second Connect: %v", err)
	}
	_ = m.Close(context.Background())
}

func TestReconnectPolicyDelay(t *testing.T) {
	p := ws.ReconnectPolicy{BaseDelay: time.Second, MaxDelay: 8 * time.Second, Multiplier: 2}
	for attempt, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 4: 8 * time.Second, 9: 8 * time.Second} {
		if got := p.Delay(attempt); got != want {
			t.Errorf("Delay(%d) = %v, want %v", attempt, got, want)
		}
	}
	p.Jitter = 0.25
	for i := 0; i < 200; i++ {
		d := p.Delay(2)
		if d < 1500*time.Millisecond || d > 2500*time.Millisecond {
			t.Fatalf("jittered delay %v outside +-25%% of 2s", d)
		}
	}
}

func TestManagedServiceHeaderProviderAppliesAfterOption(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPingInterval(0), ws.WithMassiveOutageThreshold(0),
		ws.WithHeaderProvider(func(context.Context) (http.Header, error) {
			return http.Header{"Authorization": {"Bearer from-option"}, "X-Opt": {"1"}}, nil
		}))
	m.SetHeaderProvider(func(context.Context) (http.Header, error) {
		return http.Header{"Authorization": {"Bearer from-service"}}, nil
	})
	if err := m.Connect(context.Background(), "wss://x/ws", nil); err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	_, hdrs := f.stubs[0].Dialed()
	if got := hdrs[0].Get("Authorization"); got != "Bearer from-service" {
		t.Errorf("Authorization = %q, want the service provider to win", got)
	}
	if got := hdrs[0].Get("X-Opt"); got != "1" {
		t.Errorf("X-Opt = %q, option header must survive", got)
	}
}

func TestTokenHeaders(t *testing.T) {
	cm := accelbyte.NewClient().Credentials()
	if _, err := ws.TokenHeaders(cm)(context.Background()); err == nil {
		t.Fatal("no token yet: want an error")
	}
	_ = cm.StoreToken(&accelbyte.TokenData{AccessToken: "abc", ExpiresIn: 3600, IssuedAt: time.Now()})
	h, err := ws.TokenHeaders(cm)(context.Background())
	if err != nil || h.Get("Authorization") != "Bearer abc" {
		t.Fatalf("headers = %v %v", h, err)
	}
}

// --- real sockets: Default connection Ping and managed reconnect over nhooyr ---

func TestDefaultConnectionPing(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		ctx := c.CloseRead(context.Background()) // answers pings
		<-ctx.Done()
	}))
	defer srv.Close()
	conn := ws.NewDefaultWebSocketConnection(ws.WithHTTPClient(srv.Client()))
	p, ok := conn.(ws.Pinger)
	if !ok {
		t.Fatal("DefaultWebSocketConnection must implement Pinger")
	}
	if err := p.Ping(context.Background()); err == nil {
		t.Fatal("Ping before Connect must fail")
	}
	if err := conn.Connect(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil); err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	pctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.Ping(pctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestManagedReconnectsOverRealWebSocket(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		n := conns.Add(1)
		if n == 1 { // drop the first connection from the server side
			time.Sleep(30 * time.Millisecond)
			_ = c.Close(websocket.StatusGoingAway, "restart")
			return
		}
		_ = c.Write(r.Context(), websocket.MessageText, []byte("welcome"))
		<-c.CloseRead(context.Background()).Done()
	}))
	defer srv.Close()

	m := ws.NewManaged(func() accelbyte.WebSocketConnection {
		return ws.NewDefaultWebSocketConnection(ws.WithHTTPClient(srv.Client()))
	}, ws.WithPolicy(fastPolicy(5)), ws.WithPingInterval(20*time.Millisecond))
	var ev events
	ev.attach(m)
	if err := m.Connect(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil); err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	eventually(t, "reconnect + welcome", func() bool {
		return ev.get(func(e *events) int { return e.reconnected }) == 1 && ev.get(func(e *events) int { return len(e.msgs) }) == 1
	})
	if conns.Load() != 2 || m.State() != ws.StateConnected {
		t.Fatalf("conns=%d state=%v", conns.Load(), m.State())
	}
	if c := ev.disc[0]; c != int(websocket.StatusGoingAway) && c != -1 { // -1: the heartbeat noticed first
		t.Fatalf("disconnect code = %v", ev.disc)
	}
}

func TestPolicyFromSettings(t *testing.T) {
	def := ws.ClientDefaultPolicy()
	if got := ws.PolicyFromSettings(def, nil); got.MaxAttempts != def.MaxAttempts {
		t.Fatal("nil settings must return the default unchanged")
	}
	got := ws.PolicyFromSettings(def, &accelbyte.WebSocketSettings{
		ReconnectMaxAttempts: 5, ReconnectTotalTimeout: time.Minute,
		ReconnectBaseDelay: 2 * time.Second, ReconnectMaxDelay: 9 * time.Second,
	})
	if got.MaxAttempts != 5 || got.TotalTimeout != time.Minute || got.BaseDelay != 2*time.Second ||
		got.MaxDelay != 9*time.Second || got.Jitter != def.Jitter {
		t.Fatalf("settings not applied: %+v", got)
	}
}

func TestDefaultClientPolicyValues(t *testing.T) {
	p := ws.ClientDefaultPolicy()
	if p.MaxAttempts != 10 || p.BaseDelay != time.Second || p.MaxDelay != 30*time.Second || p.Jitter != 0.25 {
		t.Fatalf("client default policy = %+v", p)
	}
	if len(p.CodeActions) != 4 {
		t.Fatalf("client stop codes = %v, want exactly 4001..4004", p.CodeActions)
	}
	for _, code := range []int{4001, 4002, 4003, 4004} {
		if p.CodeActions[code] != ws.CloseStop {
			t.Fatalf("client policy must stop on %d", code)
		}
	}
}

func TestDefaultServerPolicyValues(t *testing.T) {
	p := ws.ServerDefaultPolicy()
	if p.MaxAttempts != 10 || p.TotalTimeout != time.Minute || p.BaseDelay != time.Second || p.MaxDelay != 30*time.Second || p.Jitter != 0.25 {
		t.Fatalf("server default policy = %+v", p)
	}
	if len(p.CodeActions) != 0 {
		t.Fatalf("server policy must have no stop codes, got %v", p.CodeActions)
	}
}

func fastDefault(p ws.ReconnectPolicy) ws.ReconnectPolicy {
	p.BaseDelay, p.MaxDelay = time.Millisecond, 2*time.Millisecond
	return p
}

func TestClientGivesUpOnApplicationCloseCodes(t *testing.T) {
	for _, tc := range []struct {
		code      int
		reconnect bool
	}{
		{4001, false}, {4002, false}, {4003, false}, {4004, false},
		{1006, true}, {4000, true}, {4005, true},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			f := &stubFactory{}
			m := ws.NewManaged(f.New, ws.WithPolicy(fastDefault(ws.ClientDefaultPolicy())), ws.WithPingInterval(0))
			var ev events
			ev.attach(m)
			gaveUp := make(chan struct{}, 1)
			m.OnGaveUp(func() { gaveUp <- struct{}{} })
			_ = m.Connect(context.Background(), "wss://x", nil)
			f.at(0).Drop(tc.code, "x")
			if tc.reconnect {
				eventually(t, "reconnect", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })
				_ = m.Close(context.Background())
				return
			}
			select {
			case <-gaveUp:
			case <-time.After(3 * time.Second):
				t.Fatalf("close code %d must end the connection", tc.code)
			}
			time.Sleep(20 * time.Millisecond)
			if f.count() != 1 || ev.get(func(e *events) int { return e.reconnected }) != 0 {
				t.Fatalf("no reconnect expected after %d, dials=%d", tc.code, f.count())
			}
		})
	}
}

func TestServerPolicyReconnectsOnEveryCode(t *testing.T) {
	for _, code := range []int{1006, 4000, 4001, 4002, 4003, 4004, 4005} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := &stubFactory{}
			m := ws.NewManaged(f.New, ws.WithPolicy(fastDefault(ws.ServerDefaultPolicy())), ws.WithPingInterval(0))
			var ev events
			ev.attach(m)
			_ = m.Connect(context.Background(), "wss://x", nil)
			f.at(0).Drop(code, "x")
			eventually(t, "reconnect", func() bool { return ev.get(func(e *events) int { return e.reconnected }) == 1 })
			_ = m.Close(context.Background())
		})
	}
}

func TestManagedMassiveOutageHandlerGetsMeasuredDuration(t *testing.T) {
	f := &stubFactory{connectFn: func(n int) error {
		if n > 0 {
			return errors.New("down")
		}
		return nil
	}}
	const threshold = 30 * time.Millisecond
	p := ws.ReconnectPolicy{MaxAttempts: 1000, BaseDelay: 3 * time.Millisecond, MaxDelay: 3 * time.Millisecond}
	m := ws.NewManaged(f.New, ws.WithPolicy(p), ws.WithPingInterval(0), ws.WithMassiveOutageThreshold(threshold))
	got := make(chan time.Duration, 1)
	m.OnMassiveOutage(func(d time.Duration) { got <- d })
	_ = m.Connect(context.Background(), "wss://x", nil)
	f.at(0).Drop(1006, "x")
	select {
	case d := <-got:
		// measured from the drop: at least the threshold, and not the threshold constant itself
		if d < threshold || d == threshold || d > 2*time.Second {
			t.Fatalf("outage duration = %v, want a measured value just above %v", d, threshold)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no massive outage event")
	}
	_ = m.Close(context.Background())
}

func TestManagedPanickingListenersDoNotBreakReconnect(t *testing.T) {
	f := &stubFactory{}
	m := ws.NewManaged(f.New, ws.WithPolicy(fastPolicy(5)), ws.WithPingInterval(0))
	var ev events
	ev.attach(m)
	m.OnDisconnected(func(int, string) { panic("disc boom") })
	m.OnReconnectAttempt(func(ws.ReconnectAttempt) { panic("attempt boom") })
	m.OnReconnected(func() { panic("reconnected boom") })
	if err := m.Connect(context.Background(), "wss://lobby", nil); err != nil {
		t.Fatal(err)
	}
	f.at(0).Drop(1006, "boom")
	eventually(t, "reconnect despite panicking listeners", func() bool { return f.count() == 2 && m.State() == ws.StateConnected })
}
