// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
)

// ── Parse ─────────────────────────────────────────────────────────────────────

func TestParse_RoundTrip(t *testing.T) {
	raw := "type: connectNotif\nid: 42\ncode: 200\nlobbySessionId: abc123\n"
	msg, err := wsutil.Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if msg.Type != "connectNotif" {
		t.Errorf("Type = %q, want connectNotif", msg.Type)
	}
	if msg.ID != 42 {
		t.Errorf("ID = %d, want 42", msg.ID)
	}
	if msg.Code != 200 {
		t.Errorf("Code = %d, want 200", msg.Code)
	}
	if msg.Fields["lobbySessionId"] != "abc123" {
		t.Errorf("lobbySessionId = %q, want abc123", msg.Fields["lobbySessionId"])
	}
}

func TestParse_MissingType(t *testing.T) {
	_, err := wsutil.Parse("id: 1\ncode: 200\n")
	if err == nil {
		t.Fatal("expected error for missing type, got nil")
	}
}

func TestParse_MissingID_DefaultsToNegativeOne(t *testing.T) {
	msg, err := wsutil.Parse("type: ping\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if msg.ID != -1 {
		t.Errorf("ID = %d, want -1 when absent", msg.ID)
	}
}

func TestParse_MissingCode_DefaultsToZero(t *testing.T) {
	msg, err := wsutil.Parse("type: ping\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if msg.Code != 0 {
		t.Errorf("Code = %d, want 0 when absent", msg.Code)
	}
}

func TestParse_MalformedLineIgnored(t *testing.T) {
	raw := "type: foo\nthis-line-has-no-colon-space\nkey: val\n"
	msg, err := wsutil.Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if msg.Fields["key"] != "val" {
		t.Errorf("key = %q, want val", msg.Fields["key"])
	}
}

func TestParse_EmptyInput(t *testing.T) {
	_, err := wsutil.Parse("")
	if err == nil {
		t.Fatal("expected error for empty input, got nil")
	}
}

func TestParse_UnparsableID_DefaultsToNegativeOne(t *testing.T) {
	msg, err := wsutil.Parse("type: foo\nid: notanumber\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if msg.ID != -1 {
		t.Errorf("ID = %d, want -1 for unparseable id", msg.ID)
	}
}

func TestParse_ValueWithColonSpace(t *testing.T) {
	raw := "type: foo\nkey: val: with: colons\n"
	msg, err := wsutil.Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if msg.Fields["key"] != "val: with: colons" {
		t.Errorf("key = %q, want 'val: with: colons'", msg.Fields["key"])
	}
}

// ── Encode ────────────────────────────────────────────────────────────────────

func TestEncode_ContainsTypeAndID(t *testing.T) {
	out := wsutil.Encode("requestFriends", 7, map[string]string{"friendId": "u123"})
	if !strings.Contains(out, "type: requestFriends\n") {
		t.Errorf("missing type line, got:\n%s", out)
	}
	if !strings.Contains(out, "id: 7\n") {
		t.Errorf("missing id line, got:\n%s", out)
	}
	if !strings.Contains(out, "friendId: u123\n") {
		t.Errorf("missing friendId line, got:\n%s", out)
	}
}

func TestEncode_ParseRoundTrip(t *testing.T) {
	encoded := wsutil.Encode("someType", 99, map[string]string{"k": "v"})
	msg, err := wsutil.Parse(encoded)
	if err != nil {
		t.Fatalf("Parse after Encode: %v", err)
	}
	if msg.Type != "someType" || msg.ID != 99 || msg.Fields["k"] != "v" {
		t.Errorf("round-trip mismatch: %+v", msg)
	}
}

// ── ToWSSURL ──────────────────────────────────────────────────────────────────

func TestToWSSURL_HttpsConverted(t *testing.T) {
	got := wsutil.ToWSSURL("https://api.example.com", "/lobby/")
	want := "wss://api.example.com/lobby/"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestToWSSURL_NonHttpsUnchanged(t *testing.T) {
	got := wsutil.ToWSSURL("http://localhost:8080", "/lobby/")
	// http:// is not converted — caller or dialer rejects it
	if strings.HasPrefix(got, "wss://") {
		t.Errorf("http:// should not be converted to wss://, got %q", got)
	}
}

func TestToWSSURL_TrailingSlashStripped(t *testing.T) {
	got := wsutil.ToWSSURL("https://api.example.com/", "/lobby/")
	if strings.Contains(got, "//lobby") {
		t.Errorf("double slash in URL: %q", got)
	}
}

// ── IDGen ─────────────────────────────────────────────────────────────────────

func TestIDGen_Monotonic(t *testing.T) {
	var g wsutil.IDGen
	for i := range int64(100) {
		if id := g.Next(); id != i+1 {
			t.Fatalf("Next() = %d, want %d", id, i+1)
		}
	}
}

func TestIDGen_Concurrent(t *testing.T) {
	var g wsutil.IDGen
	const n = 1000
	ids := make(chan int64, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids <- g.Next()
		}()
	}
	wg.Wait()
	close(ids)

	seen := make(map[int64]bool, n)
	for id := range ids {
		if seen[id] {
			t.Errorf("duplicate ID: %d", id)
		}
		seen[id] = true
	}
	if len(seen) != n {
		t.Errorf("got %d unique IDs, want %d", len(seen), n)
	}
}

// ── EventBus ──────────────────────────────────────────────────────────────────

func TestEventBus_SubscribeAndPublish(t *testing.T) {
	var bus wsutil.EventBus[int]
	got := make([]int, 0, 3)
	bus.Subscribe("a", func(v int) { got = append(got, v) })
	bus.Publish(1)
	bus.Publish(2)
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Errorf("got %v, want [1 2]", got)
	}
}

func TestEventBus_ReplaceSubscriber(t *testing.T) {
	var bus wsutil.EventBus[int]
	count := 0
	bus.Subscribe("x", func(_ int) { count++ })
	bus.Subscribe("x", func(_ int) { count += 10 }) // replace
	bus.Publish(0)
	if count != 10 {
		t.Errorf("count = %d, want 10 (replacement should fire, not original)", count)
	}
}

func TestEventBus_Unsubscribe(t *testing.T) {
	var bus wsutil.EventBus[int]
	count := 0
	bus.Subscribe("a", func(_ int) { count++ })
	bus.Unsubscribe("a")
	bus.Publish(0)
	if count != 0 {
		t.Errorf("count = %d after unsubscribe, want 0", count)
	}
}

func TestEventBus_UnsubscribeNoop(t *testing.T) {
	var bus wsutil.EventBus[int]
	bus.Unsubscribe("nonexistent") // must not panic
}

func TestEventBus_MultipleSubscribers(t *testing.T) {
	var bus wsutil.EventBus[string]
	var mu sync.Mutex
	results := map[string]string{}
	bus.Subscribe("a", func(v string) { mu.Lock(); results["a"] = v; mu.Unlock() })
	bus.Subscribe("b", func(v string) { mu.Lock(); results["b"] = v; mu.Unlock() })
	bus.Publish("hello")
	if results["a"] != "hello" || results["b"] != "hello" {
		t.Errorf("results = %v", results)
	}
}

func TestEventBus_ConcurrentPublish(t *testing.T) {
	var bus wsutil.EventBus[int]
	var count int64
	var mu sync.Mutex
	bus.Subscribe("x", func(_ int) { mu.Lock(); count++; mu.Unlock() })

	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() { defer wg.Done(); bus.Publish(0) }()
	}
	wg.Wait()
	if count != 100 {
		t.Errorf("count = %d, want 100", count)
	}
}

func TestDecodeBase64(t *testing.T) {
	cases := map[string]string{
		"eyJhIjoxfQ":   `{"a":1}`, // unpadded
		"eyJhIjoxfQ==": `{"a":1}`, // padded
		"":             "",
		"not base64!!": "not base64!!", // invalid: returned unchanged
	}
	for in, want := range cases {
		if got := wsutil.DecodeBase64(in); got != want {
			t.Errorf("DecodeBase64(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEventBusPanickingHandlerDoesNotStopOthers(t *testing.T) {
	var b wsutil.EventBus[int]
	var panicked string
	b.OnPanic = func(id string, _ any) { panicked = id }
	got := 0
	b.Subscribe("bad", func(int) { panic("boom") })
	b.Subscribe("good", func(v int) { got = v })
	b.Publish(7)
	if got != 7 || panicked != "bad" {
		t.Fatalf("got=%d panicked=%q", got, panicked)
	}
}
