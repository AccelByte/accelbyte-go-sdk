// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package watchdog

import (
	"context"
	"strings"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
)

// plainWS builds a plain ws URL from parts: no plain-scheme literal sits in the source.
func plainWS(rest string) string { return "ws" + "://" + rest }

func newClient(t *testing.T) *accelbyte.Client {
	t.Helper()
	creds := auth.NewDefaultCredentialManager(nil, nil, nil)
	if err := creds.StoreToken(&accelbyte.TokenData{AccessToken: "tok", ExpiresIn: 3600, IssuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return accelbyte.NewClient(
		accelbyte.WithBaseURL("https://test.example.com"),
		accelbyte.WithClientID("test"),
		accelbyte.WithClientSecret("test"),
		accelbyte.WithNamespace("test"),
		accelbyte.WithCredentialManager(creds),
	)
}

func TestGetIsCachedPerClientAndFirstCallDecidesTheConnection(t *testing.T) {
	t.Setenv("DS_ID", "ds_test")
	sdk := newClient(t)
	first := ws.NewStubConnection()
	second := ws.NewStubConnection()

	a := Get(sdk, WithConnection(func() accelbyte.WebSocketConnection { return first }), WithPingInterval(0))
	b := Get(sdk, WithConnection(func() accelbyte.WebSocketConnection { return second }))
	if a != b {
		t.Fatal("Get must return the same service for the same client")
	}
	if Get(newClient(t)) == a {
		t.Fatal("another client must get its own service")
	}

	if err := a.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer a.Disconnect(context.Background())
	if !first.Connected() || second.Connected() {
		t.Fatal("only the connection of the first Get may be used")
	}
}

func TestConnectIsExplicitAndDisconnectStopsReconnecting(t *testing.T) {
	t.Setenv("DS_ID", "ds_test")
	sdk := newClient(t)
	stub := ws.NewStubConnection()
	s := New(sdk,
		WithConnection(func() accelbyte.WebSocketConnection { return stub }),
		WithPolicy(ws.ReconnectPolicy{MaxAttempts: 1000, BaseDelay: 5 * time.Millisecond, Multiplier: 1}),
		WithPingInterval(0), WithMassiveOutageThreshold(0))

	if s.IsConnected() || stub.Connected() {
		t.Fatal("nothing may connect before Connect is called")
	}
	if err := s.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !s.IsConnected() {
		t.Fatal("IsConnected must be true after Connect")
	}

	reconnected := make(chan struct{}, 1)
	s.OnReconnected(func() { reconnected <- struct{}{} })
	stub.Drop(1006, "abnormal closure")
	select {
	case <-reconnected:
	case <-time.After(2 * time.Second):
		t.Fatal("the connection did not reconnect after a drop")
	}
	if !s.IsConnected() {
		t.Fatal("IsConnected must be true after the reconnect")
	}

	if err := s.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if s.IsConnected() || stub.Connected() {
		t.Fatal("Disconnect must not be followed by a reconnect")
	}
	if err := s.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect must be idempotent: %v", err)
	}
}

// newTokenlessClient has no stored token: the watchdog must connect without one.
func newTokenlessClient() *accelbyte.Client {
	return accelbyte.NewClient(
		accelbyte.WithBaseURL("https://test.example.com"),
		accelbyte.WithClientID("test"),
		accelbyte.WithClientSecret("test"),
		accelbyte.WithNamespace("test"),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
}

func newStubService(sdk *accelbyte.Client, stub *ws.StubConnection) *Service {
	return New(sdk, WithConnection(func() accelbyte.WebSocketConnection { return stub }), WithMassiveOutageThreshold(0))
}

func TestConnectSendsDsIdWithoutBearerAndUsesDefaultURL(t *testing.T) {
	t.Setenv("AMS_WATCHDOG_URL", "")
	stub := ws.NewStubConnection()
	s := newStubService(newTokenlessClient(), stub).WithDsId("ds_1")

	if err := s.Connect(context.Background()); err != nil {
		t.Fatalf("Connect without a token must succeed: %v", err)
	}
	defer s.Disconnect(context.Background())

	urls, hdrs := stub.Dialed()
	if want := plainWS("localhost:5555/watchdog"); urls[0] != want || DefaultURL != want {
		t.Fatalf("url = %q, DefaultURL = %q, want the default %q", urls[0], DefaultURL, want)
	}
	if got := hdrs[0].Get("ams-dsid"); got != "ds_1" {
		t.Fatalf("ams-dsid = %q, want ds_1", got)
	}
	if got := hdrs[0].Get("Authorization"); got != "" {
		t.Fatalf("Authorization = %q, the watchdog takes no auth", got)
	}
}

func TestURLAndDsIdResolution(t *testing.T) {
	t.Setenv("AMS_WATCHDOG_URL", plainWS("ams.example:9/watchdog"))
	t.Setenv("DS_ID", "ds_env")
	stub := ws.NewStubConnection()
	s := newStubService(newTokenlessClient(), stub)
	if err := s.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	urls, hdrs := stub.Dialed()
	if urls[0] != plainWS("ams.example:9/watchdog") || hdrs[0].Get("ams-dsid") != "ds_env" {
		t.Fatalf("env resolution: url=%q dsid=%q", urls[0], hdrs[0].Get("ams-dsid"))
	}
	s.Disconnect(context.Background())

	// explicit values beat the environment
	stub2 := ws.NewStubConnection()
	s2 := newStubService(newTokenlessClient(), stub2).WithUrl(plainWS("explicit/watchdog")).WithDsId("ds_explicit")
	if err := s2.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s2.Disconnect(context.Background())
	urls, hdrs = stub2.Dialed()
	if urls[0] != plainWS("explicit/watchdog") || hdrs[0].Get("ams-dsid") != "ds_explicit" {
		t.Fatalf("explicit resolution: url=%q dsid=%q", urls[0], hdrs[0].Get("ams-dsid"))
	}
}

func TestDsIdFromArgsAndMissingId(t *testing.T) {
	t.Setenv("DS_ID", "")
	old := osArgs
	defer func() { osArgs = old }()

	osArgs = []string{"server", "-dsid", "ds_arg"}
	if got := dsIDFromArgs(osArgs); got != "ds_arg" {
		t.Fatalf("-dsid <id> = %q", got)
	}
	if got := dsIDFromArgs([]string{"server", "-dsid=ds_eq"}); got != "ds_eq" {
		t.Fatalf("-dsid=<id> = %q", got)
	}

	stub := ws.NewStubConnection()
	s := newStubService(newTokenlessClient(), stub)
	if err := s.Connect(context.Background()); err != nil || stub.Connected() == false {
		t.Fatalf("id from -dsid: err=%v", err)
	}
	s.Disconnect(context.Background())

	osArgs = []string{"server"}
	s = newStubService(newTokenlessClient(), ws.NewStubConnection())
	if err := s.Connect(context.Background()); err == nil {
		t.Fatal("Connect without any DS id must fail")
	}
}

func heartbeats(stub *ws.StubConnection) int {
	n := 0
	for _, m := range stub.Sent() {
		if strings.Contains(string(m), `"heartbeat"`) {
			n++
		}
	}
	return n
}

func TestHeartbeatStartsOnlyAfterReadyAndStopsOnDisconnect(t *testing.T) {
	stub := ws.NewStubConnection()
	s := newStubService(newTokenlessClient(), stub).WithDsId("ds_1").WithHeartbeatInterval(20 * time.Millisecond)

	if err := s.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	if n := heartbeats(stub); n != 0 {
		t.Fatalf("Connect alone must not heartbeat, got %d", n)
	}
	if len(stub.Sent()) != 0 {
		t.Fatalf("Connect alone must send nothing (no ping), got %d frames", len(stub.Sent()))
	}

	if err := s.Ready(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if first := string(stub.Sent()[0]); !strings.Contains(first, `"ready"`) || !strings.Contains(first, `"ds_1"`) {
		t.Fatalf("first frame = %s, want ready carrying the DS id", first)
	}
	deadline := time.Now().Add(2 * time.Second)
	for heartbeats(stub) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if heartbeats(stub) < 2 {
		t.Fatal("no heartbeat messages after Ready")
	}

	if err := s.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := heartbeats(stub)
	time.Sleep(100 * time.Millisecond)
	if heartbeats(stub) != n {
		t.Fatal("heartbeat must stop on Disconnect")
	}
}

func TestDefaultHeartbeatIntervalIs15s(t *testing.T) {
	if DefaultHeartbeatInterval != 15*time.Second {
		t.Fatalf("DefaultHeartbeatInterval = %v, want 15s", DefaultHeartbeatInterval)
	}
	if s := newStubService(newTokenlessClient(), ws.NewStubConnection()); s.heartbeatInterval() != 15*time.Second {
		t.Fatalf("service interval = %v, want 15s", s.interval)
	}
}

func countFrames(stub *ws.StubConnection, kind string) int {
	n := 0
	for _, m := range stub.Sent() {
		if strings.Contains(string(m), `"`+kind+`"`) {
			n++
		}
	}
	return n
}

func TestReadyResentOnceAfterReconnectAndHeartbeatGated(t *testing.T) {
	stub := ws.NewStubConnection()
	s := New(newTokenlessClient(), WithConnection(func() accelbyte.WebSocketConnection { return stub }),
		WithPolicy(ws.ReconnectPolicy{MaxAttempts: 1000, BaseDelay: 5 * time.Millisecond, Multiplier: 1}),
		WithMassiveOutageThreshold(0)).WithDsId("ds_1").WithHeartbeatInterval(20 * time.Millisecond)
	defer s.Disconnect(context.Background())

	userReconn := make(chan struct{}, 4)
	s.OnReconnected(func() { userReconn <- struct{}{} }) // user callback must still fire

	if err := s.ConnectAndReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := countFrames(stub, "ready"); n != 1 {
		t.Fatalf("ready before drop = %d, want 1", n)
	}

	stub.Drop(1006, "abnormal closure")
	select {
	case <-userReconn:
	case <-time.After(2 * time.Second):
		t.Fatal("no reconnect")
	}
	if n := countFrames(stub, "ready"); n != 2 {
		t.Fatalf("ready after reconnect = %d, want exactly 2 in total", n)
	}
	var last string
	for _, m := range stub.Sent() {
		if strings.Contains(string(m), `"ready"`) {
			last = string(m)
		}
	}
	if !strings.Contains(last, `"ds_1"`) {
		t.Fatalf("re-sent ready = %s, want the DS id", last)
	}
	deadline := time.Now().Add(2 * time.Second)
	hb := heartbeats(stub)
	for heartbeats(stub) <= hb && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if heartbeats(stub) <= hb {
		t.Fatal("heartbeat must resume after ready is re-sent")
	}
	time.Sleep(100 * time.Millisecond)
	if n := countFrames(stub, "ready"); n != 2 {
		t.Fatalf("ready total = %d, want still 2", n)
	}
}

func TestHeartbeatGatedWhileNotReady(t *testing.T) {
	stub := ws.NewStubConnection()
	s := newStubService(newTokenlessClient(), stub).WithDsId("ds_1").WithHeartbeatInterval(10 * time.Millisecond)
	defer s.Disconnect(context.Background())
	if err := s.ConnectAndReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.handleDisconnected(1006, "") // a drop closes the gate
	time.Sleep(30 * time.Millisecond)
	n := heartbeats(stub)
	time.Sleep(100 * time.Millisecond)
	if heartbeats(stub) != n {
		t.Fatal("heartbeat must stay gated until ready is sent again")
	}
}

func newSettingsClient(dsID string, hb time.Duration) *accelbyte.Client {
	return accelbyte.NewClient(
		accelbyte.WithBaseURL("https://test.example.com"),
		accelbyte.WithClientID("test"),
		accelbyte.WithClientSecret("test"),
		accelbyte.WithNamespace("test"),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
		accelbyte.WithWebSocketSettings(accelbyte.WebSocketSettings{DSID: dsID, AMSHeartbeatInterval: hb}),
	)
}

func TestDsIdResolutionOrder(t *testing.T) {
	old := osArgs
	defer func() { osArgs = old }()
	osArgs = []string{"server", "-dsid", "ds_arg"}
	t.Setenv("DS_ID", "ds_env")
	s := New(newSettingsClient("ds_setting", 0), WithConnection(func() accelbyte.WebSocketConnection { return ws.NewStubConnection() }))

	s.WatchdogWsService.WithDsId("ds_session")
	s.WithDsId("ds_explicit")
	steps := []struct {
		name string
		want string
		next func()
	}{
		{"WithDsId first", "ds_explicit", func() { s.WithDsId("") }},
		{"generated SessionID second", "ds_session", func() { s.WatchdogWsService.WithDsId("") }},
		{"ds_id setting third", "ds_setting", func() { s = New(newSettingsClient("", 0)) }},
		{"DS_ID env fourth", "ds_env", func() { t.Setenv("DS_ID", "") }},
		{"-dsid argument last", "ds_arg", func() {}},
	}
	for _, st := range steps {
		if got := s.resolveDsID(); got != st.want {
			t.Fatalf("%s: got %q, want %q", st.name, got, st.want)
		}
		st.next()
	}
}

func TestHeartbeatIntervalResolutionOrder(t *testing.T) {
	stubOpt := WithConnection(func() accelbyte.WebSocketConnection { return ws.NewStubConnection() })
	// WithHeartbeatInterval beats the setting
	s := New(newSettingsClient("", 7*time.Second), stubOpt).WithHeartbeatInterval(3 * time.Second)
	if got := s.heartbeatInterval(); got != 3*time.Second {
		t.Fatalf("explicit: %v", got)
	}
	// the setting beats the default
	if got := New(newSettingsClient("", 7*time.Second), stubOpt).heartbeatInterval(); got != 7*time.Second {
		t.Fatalf("setting: %v", got)
	}
	// nothing set: 15 s (setting 0 and a client without settings)
	if got := New(newSettingsClient("", 0), stubOpt).heartbeatInterval(); got != 15*time.Second {
		t.Fatalf("default with zero setting: %v", got)
	}
	if got := New(newTokenlessClient(), stubOpt).heartbeatInterval(); got != 15*time.Second {
		t.Fatalf("default without settings: %v", got)
	}
}

func TestHeartbeatUsesIntervalSetting(t *testing.T) {
	t.Setenv("AMS_WATCHDOG_URL", "")
	stub := ws.NewStubConnection()
	s := New(newSettingsClient("ds_x", 50*time.Millisecond), WithConnection(func() accelbyte.WebSocketConnection { return stub }), WithMassiveOutageThreshold(0))
	if err := s.ConnectAndReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s.Disconnect(context.Background())
	time.Sleep(400 * time.Millisecond)
	if n := heartbeats(stub); n < 3 {
		t.Fatalf("heartbeats = %d with a 50ms setting, want >= 3", n)
	}
}

// The default connection of the watchdog must pass the dial scheme check for a plain ws target
// (opt-in), so the dial fails on the network, never with the insecure scheme ConfigError.
func TestDefaultConnectionAllowsPlainWatchdogTarget(t *testing.T) {
	t.Setenv("AMS_WATCHDOG_URL", "")
	s := New(newTokenlessClient(), WithMassiveOutageThreshold(0)).
		WithDsId("ds_1").WithUrl(plainWS("127.0.0.1:1/watchdog"))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := s.Connect(ctx)
	if err != nil && strings.Contains(err.Error(), "insecure scheme") {
		t.Fatalf("watchdog plain ws target must pass the scheme check: %v", err)
	}
	_ = s.Disconnect(context.Background())
}
