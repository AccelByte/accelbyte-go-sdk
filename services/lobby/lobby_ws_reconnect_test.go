// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package lobby_test

import (
	"context"
	"strings"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
	"github.com/AccelByte/accelbyte-go-sdk/services/lobby/v2"
)

// A LobbyWsService on a ws.ManagedConnection fails in-flight requests when the link drops,
// resends the session id and a fresh token on the reconnect, and accepts requests again.
func TestLobbyOverManagedConnection_RearmsAndResendsSessionID(t *testing.T) {
	creds := auth.NewDefaultCredentialManager(nil, nil, nil)
	if err := creds.StoreToken(&accelbyte.TokenData{AccessToken: "tok-1", ExpiresIn: 3600, IssuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	sdk := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://test.example.com"),
		accelbyte.WithClientID("test"),
		accelbyte.WithClientSecret("test"),
		accelbyte.WithNamespace("test"),
		accelbyte.WithCredentialManager(creds),
	)

	stub := ws.NewStubConnection()
	managed := ws.NewManaged(
		func() accelbyte.WebSocketConnection { return stub },
		ws.WithPolicy(ws.ReconnectPolicy{MaxAttempts: 1000, BaseDelay: 5 * time.Millisecond, Multiplier: 1}),
		ws.WithPingInterval(0),
		ws.WithMassiveOutageThreshold(0),
	)
	svc := lobby.NewLobbyWsService(sdk, managed)

	ctx := context.Background()
	if err := svc.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	stub.Inject([]byte("type: connectNotif\nlobbySessionID: sess-1\n"))
	if svc.SessionID() != "sess-1" {
		t.Fatalf("session id = %q", svc.SessionID())
	}

	// A request in flight when the link drops fails with "connection closed".
	errCh := make(chan error, 1)
	go func() {
		_, err := svc.UserMetric(ctx)
		errCh <- err
	}()
	waitUntil(t, func() bool { return len(stub.Sent()) == 1 }, "request sent")
	stub.Drop(1006, "abnormal closure")
	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "connection closed") {
			t.Fatalf("in-flight request error = %v, want connection closed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight request not failed by the drop")
	}

	// A new token is used on the reconnect, together with the session id.
	if err := creds.StoreToken(&accelbyte.TokenData{AccessToken: "tok-2", ExpiresIn: 3600, IssuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { _, h := stub.Dialed(); return len(h) == 2 }, "reconnect")
	_, hdrs := stub.Dialed()
	if got := hdrs[1].Get("Authorization"); got != "Bearer tok-2" {
		t.Errorf("reconnect Authorization = %q, want Bearer tok-2", got)
	}
	if got := hdrs[1].Get("X-Ab-LobbySessionId"); got != "sess-1" {
		t.Errorf("reconnect session header = %q, want sess-1", got)
	}

	// After the reconnect, requests wait for a reply again instead of failing at once.
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	_, err := svc.UserMetric(short)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("request after reconnect error = %v, want context cancellation", err)
	}
	_ = managed.Close(ctx)
}

func waitUntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
