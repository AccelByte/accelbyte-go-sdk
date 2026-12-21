// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package lobby

import (
	"context"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
)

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

func TestConnectAppliesServiceURLs(t *testing.T) {
	cases := []struct {
		name      string
		overrides map[string]string
		want      string
	}{
		{"matching", map[string]string{"lobby": "wss://lobby.internal/ws/"}, "wss://lobby.internal/ws/"},
		{"http override mapped to ws", map[string]string{"lobby": "https://lobby.internal/ws"}, "wss://lobby.internal/ws/"},
		{"non matching", map[string]string{"chat": "wss://chat.internal"}, "wss://test.example.com/lobby/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sdk := accelbyte.NewClient(
				accelbyte.WithBaseURL("https://test.example.com"),
				accelbyte.WithCredentialManager(newClient(t).Credentials()),
				accelbyte.WithServiceURLs(c.overrides),
			)
			stub := ws.NewStubConnection()
			s := New(sdk, WithConnection(func() accelbyte.WebSocketConnection { return stub }), WithPingInterval(0), WithMassiveOutageThreshold(0))
			if err := s.Connect(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer s.Disconnect(context.Background())
			urls, _ := stub.Dialed()
			if len(urls) != 1 || urls[0] != c.want {
				t.Fatalf("dialed %v, want [%s]", urls, c.want)
			}
		})
	}
}
