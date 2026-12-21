// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil_test

import (
	"encoding/json"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
)

func TestParseJSONRPCEnvelope(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantErr    bool
		id, method string
		result     string
		params     string
		errField   string
	}{
		{name: "response string id", raw: `{"jsonrpc":"2.0","id":"7","result":{"ok":true}}`, id: "7", result: `{"ok":true}`},
		{name: "response numeric id", raw: `{"jsonrpc":"2.0","id":7,"result":{}}`, id: "7", result: `{}`},
		{name: "error response", raw: `{"jsonrpc":"2.0","id":"1","error":{"code":-1}}`, id: "1", errField: `{"code":-1}`},
		{name: "event no id", raw: `{"jsonrpc":"2.0","method":"eventNewChat","params":{"a":1}}`, method: "eventNewChat", params: `{"a":1}`},
		{name: "null id is event", raw: `{"jsonrpc":"2.0","id":null,"method":"m"}`, method: "m"},
		{name: "framed single frame", raw: "CaSr{\"jsonrpc\":\"2.0\",\"method\":\"m\",\"params\":{}}CaEd", method: "m", params: `{}`},
		{name: "malformed json", raw: `{"jsonrpc":`, wantErr: true},
		{name: "empty", raw: `  `, wantErr: true},
		{name: "bool id", raw: `{"id":true}`, wantErr: true},
		{name: "not object", raw: `[1]`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, err := wsutil.ParseJSONRPCEnvelope(tc.raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if env.ID != tc.id || env.Method != tc.method || string(env.Result) != tc.result ||
				string(env.Params) != tc.params || string(env.Error) != tc.errField {
				t.Fatalf("got %+v (result=%s params=%s error=%s)", env, env.Result, env.Params, env.Error)
			}
		})
	}
}

func TestJSONRPCToFrame(t *testing.T) {
	f, err := wsutil.JSONRPCToFrame(&wsutil.JSONRPCEnvelope{Method: "eventX", Params: json.RawMessage(`{"a":1}`)})
	if err != nil || f.Type != "eventX" || string(f.Payload) != `{"a":1}` {
		t.Fatalf("got %+v, %v", f, err)
	}
	f, err = wsutil.JSONRPCToFrame(&wsutil.JSONRPCEnvelope{Method: "eventY"})
	if err != nil || string(f.Payload) != `{}` {
		t.Fatalf("absent params: got %+v, %v", f, err)
	}
	if _, err = wsutil.JSONRPCToFrame(&wsutil.JSONRPCEnvelope{}); err == nil {
		t.Fatal("expected error for missing method")
	}
	if _, err = wsutil.JSONRPCToFrame(nil); err == nil {
		t.Fatal("expected error for nil envelope")
	}
}

func TestJSONRPC_ResponseVsEventRouting(t *testing.T) {
	resp, _ := wsutil.ParseJSONRPCEnvelope(`{"jsonrpc":"2.0","id":"3","result":{"x":1}}`)
	if resp.ID == "" {
		t.Fatal("response must carry id")
	}
	ev, _ := wsutil.ParseJSONRPCEnvelope(`{"jsonrpc":"2.0","method":"eventConnected","params":{"sessionId":"s"}}`)
	if ev.ID != "" {
		t.Fatal("event must have empty id")
	}
	f, err := wsutil.JSONRPCToFrame(ev)
	if err != nil || f.Type != "eventConnected" {
		t.Fatalf("got %+v, %v", f, err)
	}
}

func TestParseJSONRPCEnvelope_HasID(t *testing.T) {
	for _, tc := range []struct {
		raw    string
		hasID  bool
		wantID string
	}{
		{`{"id":"","result":{}}`, true, ""},
		{`{"id":"5","result":{}}`, true, "5"},
		{`{"id":0,"result":{}}`, true, "0"},
		{`{"method":"m"}`, false, ""},
		{`{"id":null,"method":"m"}`, false, ""},
	} {
		env, err := wsutil.ParseJSONRPCEnvelope(tc.raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		if env.HasID != tc.hasID || env.ID != tc.wantID {
			t.Fatalf("%s: HasID=%v ID=%q", tc.raw, env.HasID, env.ID)
		}
	}
}

func TestEncodeJSONRPC(t *testing.T) {
	type p struct {
		Topic *string `json:"topic,omitempty"`
		N     int     `json:"n"`
	}
	topic := "t"
	tests := []struct {
		name   string
		id     string
		params any
		want   string
	}{
		{"struct params", "5", &p{Topic: &topic, N: 2}, `{"jsonrpc":"2.0","id":"5","method":"m","params":{"topic":"t","n":2}}`},
		{"omit nil field", "5", &p{}, `{"jsonrpc":"2.0","id":"5","method":"m","params":{"n":0}}`},
		{"nil params", "5", nil, `{"jsonrpc":"2.0","id":"5","method":"m","params":{}}`},
		{"typed nil pointer", "5", (*p)(nil), `{"jsonrpc":"2.0","id":"5","method":"m","params":{}}`},
		{"no id", "", nil, `{"jsonrpc":"2.0","method":"m","params":{}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := wsutil.EncodeJSONRPC(tc.id, "m", tc.params)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	if _, err := wsutil.EncodeJSONRPC("1", "m", make(chan int)); err == nil {
		t.Fatal("expected marshal error")
	}
}

func TestNewID_UniqueAndNonEmpty(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := wsutil.NewID()
		if id == "" || seen[id] {
			t.Fatalf("bad id %q", id)
		}
		seen[id] = true
	}
}

func TestJSONRPCError(t *testing.T) {
	e := wsutil.NewJSONRPCError(json.RawMessage(`{"code":-32601,"message":"Method not found","data":{"x":1}}`))
	if e.Code != -32601 || e.Message != "Method not found" || string(e.Data) != `{"x":1}` {
		t.Fatalf("got %+v", e)
	}
	if got := e.Error(); got != "jsonrpc error -32601: Method not found" {
		t.Fatalf("Error() = %q", got)
	}
	bad := wsutil.NewJSONRPCError(json.RawMessage(`"oops"`))
	if bad.Code != 0 || bad.Message != `"oops"` {
		t.Fatalf("unparsable error object: %+v", bad)
	}
}
