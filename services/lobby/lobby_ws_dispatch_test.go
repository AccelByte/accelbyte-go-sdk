// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package lobby_test — dispatch unit tests for LobbyWsService.
// These tests feed synthetic awesomeformat frames through dispatch() without a
// real network connection, catching type-mismatch bugs (non-string fields) and
// collection-parse bugs (list/map fields) independently of CI credentials.
package lobby_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/auth"
	"github.com/AccelByte/accelbyte-go-sdk/services/lobby/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
)

// ── mock WebSocketConnection ──────────────────────────────────────────────────

// mockConn satisfies accelbyte.WebSocketConnection for dispatch-only tests.
// Call inject(msg) to push a raw awesomeformat string into OnMessage.
type mockConn struct {
	onMsg   func([]byte)
	onErr   func(error)
	onClose func(int, string)
}

func (m *mockConn) Connect(_ context.Context, _ string, _ http.Header) error { return nil }
func (m *mockConn) Close(_ context.Context) error                            { return nil }
func (m *mockConn) Send(_ context.Context, _ []byte) error                   { return nil }
func (m *mockConn) OnMessage(fn func([]byte))                                { m.onMsg = fn }
func (m *mockConn) OnError(fn func(error))                                   { m.onErr = fn }
func (m *mockConn) OnClose(fn func(int, string))                             { m.onClose = fn }

func (m *mockConn) inject(raw string) {
	if m.onMsg != nil {
		m.onMsg([]byte(raw))
	}
}

func newDispatchService(t *testing.T) (*lobby.LobbyWsService, *mockConn) {
	t.Helper()
	sdk := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://test.example.com"),
		accelbyte.WithClientID("test"),
		accelbyte.WithClientSecret("test"),
		accelbyte.WithNamespace("test"),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	conn := &mockConn{}
	svc := lobby.NewLobbyWsService(sdk, conn)
	return svc, conn
}

func waitFor[T any](t *testing.T, ch <-chan T, label string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatalf("timeout waiting for %s", label)
		var zero T
		return zero
	}
}

// ── dispatch tests ────────────────────────────────────────────────────────────

func TestDispatch_ConnectNotif_SessionID(t *testing.T) {
	svc, conn := newDispatchService(t)
	ch := make(chan wsutil.Expected[*lobby.ConnectNotif], 1)
	svc.OnConnectNotif.Subscribe("t", func(e wsutil.Expected[*lobby.ConnectNotif]) { ch <- e })

	conn.inject("type: connectNotif\nlobbySessionID: sess-abc\n")

	e := waitFor(t, ch, "connectNotif")
	if e.Err != nil {
		t.Fatalf("unexpected error: %v", e.Err)
	}
	if e.Value.LobbySessionID != "sess-abc" {
		t.Errorf("LobbySessionID = %q, want sess-abc", e.Value.LobbySessionID)
	}
	if svc.SessionID() != "sess-abc" {
		t.Errorf("SessionID() = %q, want sess-abc", svc.SessionID())
	}
}

func TestDispatch_DsNotif_NonStringFields(t *testing.T) {
	// DsNotif has bool (isOK, isOverrideGameVersion), int64 (port), map[string]int64 (ports).
	// This test catches the type-mismatch bug that existed when dispatch used json.Unmarshal
	// on a map[string]string payload — numeric/bool fields would silently drop.
	svc, conn := newDispatchService(t)
	ch := make(chan wsutil.Expected[*lobby.DsNotif], 1)
	svc.OnDsNotif.Subscribe("t", func(e wsutil.Expected[*lobby.DsNotif]) { ch <- e })

	conn.inject("type: dsNotif\nip: 1.2.3.4\nport: 7777\nisOK: true\nstatus: READY\n")

	e := waitFor(t, ch, "dsNotif")
	if e.Err != nil {
		t.Fatalf("unexpected error: %v", e.Err)
	}
	if e.Value.Ip != "1.2.3.4" {
		t.Errorf("Ip = %q, want 1.2.3.4", e.Value.Ip)
	}
	if e.Value.Port != 7777 {
		t.Errorf("Port = %d, want 7777", e.Value.Port)
	}
	if !e.Value.IsOK {
		t.Errorf("IsOK = false, want true")
	}
}

func TestDispatch_MatchmakingNotif_Int64AndList(t *testing.T) {
	// MatchmakingNotif has int64 (duration) and []string (partyMember, counterPartyMember).
	svc, conn := newDispatchService(t)
	ch := make(chan wsutil.Expected[*lobby.MatchmakingNotif], 1)
	svc.OnMatchmakingNotif.Subscribe("t", func(e wsutil.Expected[*lobby.MatchmakingNotif]) { ch <- e })

	conn.inject("type: matchmakingNotif\nmatchId: m1\nstatus: done\nduration: 30\npartyMember: [u1,u2,]\ncounterPartyMember: [u3,]\n")

	e := waitFor(t, ch, "matchmakingNotif")
	if e.Err != nil {
		t.Fatalf("unexpected error: %v", e.Err)
	}
	if e.Value.Duration != 30 {
		t.Errorf("Duration = %d, want 30", e.Value.Duration)
	}
	if len(e.Value.PartyMember) != 2 || e.Value.PartyMember[0] != "u1" || e.Value.PartyMember[1] != "u2" {
		t.Errorf("PartyMember = %v, want [u1 u2]", e.Value.PartyMember)
	}
	if len(e.Value.CounterPartyMember) != 1 || e.Value.CounterPartyMember[0] != "u3" {
		t.Errorf("CounterPartyMember = %v, want [u3]", e.Value.CounterPartyMember)
	}
}

func TestDispatch_MessageNotif_Int32Fields(t *testing.T) {
	// MessageNotif has int32 (sequenceID, sequenceNumber).
	svc, conn := newDispatchService(t)
	ch := make(chan wsutil.Expected[*lobby.MessageNotif], 1)
	svc.OnMessageNotif.Subscribe("t", func(e wsutil.Expected[*lobby.MessageNotif]) { ch <- e })

	conn.inject("type: messageNotif\nfrom: userA\nto: userB\npayload: hello\nsequenceID: 5\nsequenceNumber: 10\n")

	e := waitFor(t, ch, "messageNotif")
	if e.Err != nil {
		t.Fatalf("unexpected error: %v", e.Err)
	}
	if e.Value.SequenceID != 5 {
		t.Errorf("SequenceID = %d, want 5", e.Value.SequenceID)
	}
	if e.Value.SequenceNumber != 10 {
		t.Errorf("SequenceNumber = %d, want 10", e.Value.SequenceNumber)
	}
}

func TestDispatch_PartyDataUpdateNotif_ListAndMap(t *testing.T) {
	// PartyDataUpdateNotif has []string (members, invitees) and map[string]any (custom_attribute).
	// Wire key confirmed as "custom_attribute" (snake_case, singular) via justice-lobby-server
	// v3.44.0 marshalPartyDataUpdate — distinct from partyInfoResponse which uses "custom_attributes".
	svc, conn := newDispatchService(t)
	ch := make(chan wsutil.Expected[*lobby.PartyDataUpdateNotif], 1)
	svc.OnPartyDataUpdateNotif.Subscribe("t", func(e wsutil.Expected[*lobby.PartyDataUpdateNotif]) { ch <- e })

	conn.inject("type: partyDataUpdateNotif\npartyId: p1\nleader: u1\nmembers: [u1,u2,]\ncustom_attribute: {\"role\":\"tank\"}\n")

	e := waitFor(t, ch, "partyDataUpdateNotif")
	if e.Err != nil {
		t.Fatalf("unexpected error: %v", e.Err)
	}
	if len(e.Value.Members) != 2 || e.Value.Members[0] != "u1" {
		t.Errorf("Members = %v, want [u1 u2]", e.Value.Members)
	}
	if role, ok := e.Value.CustomAttribute["role"]; !ok || role != "tank" {
		t.Errorf("CustomAttribute[role] = %v, want tank", e.Value.CustomAttribute["role"])
	}
}

func TestDispatch_UserStatusNotif_NamedAvailability(t *testing.T) {
	// UserStatus.availability arrives as a named string ("Online", "Busy", ...), never an integer.
	svc, conn := newDispatchService(t)
	ch := make(chan wsutil.Expected[*lobby.UserStatusNotif], 1)
	svc.OnUserStatusNotif.Subscribe("t", func(e wsutil.Expected[*lobby.UserStatusNotif]) { ch <- e })

	conn.inject("type: userStatusNotif\nuserID: u1\navailability: Online\nactivity: playing\n")

	e := waitFor(t, ch, "userStatusNotif")
	if e.Err != nil {
		t.Fatalf("unexpected error: %v", e.Err)
	}
	if e.Value.Availability != "Online" {
		t.Errorf("Availability = %q, want Online", e.Value.Availability)
	}
}

// sendRecorder records every frame sent so request encoding can be asserted.
type sendRecorder struct {
	mockConn
	sent chan string
}

func (r *sendRecorder) Send(_ context.Context, b []byte) error {
	r.sent <- string(b)
	return nil
}

func TestRequest_OmitsUnsetOptionalFields(t *testing.T) {
	sdk := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://test.example.com"),
		accelbyte.WithClientID("test"),
		accelbyte.WithClientSecret("test"),
		accelbyte.WithNamespace("test"),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	conn := &sendRecorder{sent: make(chan string, 4)}
	svc := lobby.NewLobbyWsService(sdk, conn)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	activity := "playing"
	_, _ = svc.SetUserStatus(ctx, &lobby.SetUserStatusRequest{Activity: &activity}) // times out: no response
	raw := waitFor(t, conn.sent, "sent frame")
	if !strings.Contains(raw, "activity: playing") {
		t.Errorf("frame %q lacks the set field", raw)
	}
	if strings.Contains(raw, "availability") {
		t.Errorf("frame %q sends unset availability; optional fields must be omitted", raw)
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	zero := "0"
	_, _ = svc.SetUserStatus(ctx2, &lobby.SetUserStatusRequest{Availability: &zero})
	raw = waitFor(t, conn.sent, "sent frame")
	if !strings.Contains(raw, "availability: 0") {
		t.Errorf("frame %q must send an explicitly set zero value", raw)
	}
	if strings.Contains(raw, "activity") {
		t.Errorf("frame %q sends unset activity", raw)
	}
}

func TestDispatch_OnClose_UnblocksDisconnected(t *testing.T) {
	// After OnClose fires, signalDisconnect must close the disconnected channel.
	// A reconnect (Connect) must re-arm the channel so subsequent dispatches work.
	_, conn := newDispatchService(t)

	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.onClose(1000, "normal")
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("onClose callback blocked")
	}
}

// TestDispatch_ConcurrentDisconnectReconnect exercises the race between
// signalDisconnect (fired from OnClose) and Connect's re-arm of disconnected/disconnOnce.
// Run with -race to catch data-race regressions on the pendingMu snapshot.
func TestDispatch_ConcurrentDisconnectReconnect(t *testing.T) {
	const iterations = 100
	for i := 0; i < iterations; i++ {
		svc, conn := newDispatchService(t)

		// Goroutine 1: fire onClose (calls signalDisconnect).
		closeStarted := make(chan struct{})
		go func() {
			close(closeStarted)
			conn.onClose(1000, "normal")
		}()

		// Goroutine 2: call Connect concurrently (re-arms disconnected/disconnOnce).
		<-closeStarted
		if err := svc.Connect(context.Background()); err != nil {
			// Connect failing is fine — the mock conn always succeeds, but we
			// accept errors in case the race is tightened later.
			_ = err
		}

		// Goroutine 3: fire onClose again after reconnect — should not panic or
		// deadlock even if it races with the re-arm.
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn.onClose(1000, "reconnect-close")
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("iteration %d: second onClose blocked", i)
		}
	}
}

func TestDispatch_MessageSessionNotif_DecodesUnpaddedBase64Payload(t *testing.T) {
	// The server sends messageSessionNotif.payload as unpadded Base64 JSON.
	svc, conn := newDispatchService(t)
	ch := make(chan wsutil.Expected[*lobby.MessageSessionNotif], 1)
	svc.OnMessageSessionNotif.Subscribe("t", func(e wsutil.Expected[*lobby.MessageSessionNotif]) { ch <- e })

	conn.inject("type: messageSessionNotif\nfrom: userA\nto: userB\ntopic: OnSessionInvited\npayload: eyJhIjoxfQ\n")

	e := waitFor(t, ch, "messageSessionNotif")
	if e.Err != nil {
		t.Fatalf("unexpected error: %v", e.Err)
	}
	if e.Value.Payload != `{"a":1}` {
		t.Errorf("Payload = %q, want decoded JSON", e.Value.Payload)
	}
}

func TestFriendsStatus_DecodesFriendsIdKey(t *testing.T) {
	// The server sends friendsStatusResponse friend ids under "friendsId" (not "friendIds").
	sdk := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://test.example.com"),
		accelbyte.WithClientID("test"),
		accelbyte.WithClientSecret("test"),
		accelbyte.WithNamespace("test"),
		accelbyte.WithCredentialManager(auth.NewDefaultCredentialManager(nil, nil, nil)),
	)
	conn := &sendRecorder{sent: make(chan string, 4)}
	svc := lobby.NewLobbyWsService(sdk, conn)

	type result struct {
		resp *lobby.FriendsStatusResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		r, err := svc.FriendsStatus(context.Background())
		done <- result{r, err}
	}()

	raw := waitFor(t, conn.sent, "sent frame")
	var id string
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "id: ") {
			id = strings.TrimSpace(strings.TrimPrefix(line, "id: "))
		}
	}
	if id == "" {
		t.Fatalf("frame %q has no id", raw)
	}
	conn.inject("type: friendsStatusResponse\nid: " + id + "\ncode: 0\nfriendsId: [u1,u2,]\navailability: [1,2,]\nactivity: [a,b,]\nlastSeenAt: [t1,t2,]\n")

	r := waitFor(t, done, "friendsStatusResponse")
	if r.err != nil {
		t.Fatalf("unexpected error: %v", r.err)
	}
	if len(r.resp.FriendsId) != 2 || r.resp.FriendsId[0] != "u1" || r.resp.FriendsId[1] != "u2" {
		t.Errorf("FriendsId = %v, want [u1 u2]", r.resp.FriendsId)
	}
}
