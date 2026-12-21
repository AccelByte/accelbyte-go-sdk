// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil_test

import (
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
)

func TestKeyedJSONToFrame(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		typ     string
		payload string
		wantErr bool
	}{
		{name: "normal", raw: `{"drain":{"reason":"x"}}`, typ: "drain", payload: `{"reason":"x"}`},
		{name: "empty payload", raw: `{"drain":{}}`, typ: "drain", payload: `{}`},
		{name: "null payload", raw: `{"drain":null}`, typ: "drain", payload: `{}`},
		{name: "whitespace", raw: " {\"drain\": {\"a\": 1}} \n", typ: "drain", payload: `{"a": 1}`},
		{name: "empty object", raw: `{}`, wantErr: true},
		{name: "two keys", raw: `{"a":{},"b":{}}`, wantErr: true},
		{name: "malformed", raw: `{"drain":`, wantErr: true},
		{name: "empty", raw: ``, wantErr: true},
		{name: "array", raw: `[]`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, err := wsutil.KeyedJSONToFrame(tc.raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && (f.Type != tc.typ || string(f.Payload) != tc.payload) {
				t.Fatalf("got %q %s", f.Type, f.Payload)
			}
		})
	}
}

func TestEncodeKeyedJSON(t *testing.T) {
	d := "ds1"
	type req struct {
		Dsid *string `json:"dsid"`
		Opt  *string `json:"opt,omitempty"`
	}
	tests := []struct {
		name   string
		key    string
		params any
		want   string
	}{
		{"struct", "ready", &req{Dsid: &d}, `{"ready":{"dsid":"ds1"}}`},
		{"nil params", "heartbeat", nil, `{"heartbeat":{}}`},
		{"typed nil", "heartbeat", (*req)(nil), `{"heartbeat":{}}`},
		{"key escaped", `a"b`, nil, `{"a\"b":{}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := wsutil.EncodeKeyedJSON(tc.key, tc.params)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	if _, err := wsutil.EncodeKeyedJSON("k", func() {}); err == nil {
		t.Fatal("expected marshal error")
	}
}

func TestKeyedJSON_RoundTrip(t *testing.T) {
	raw, _ := wsutil.EncodeKeyedJSON("drain", map[string]int{"a": 1})
	f, err := wsutil.KeyedJSONToFrame(raw)
	if err != nil || f.Type != "drain" || string(f.Payload) != `{"a":1}` {
		t.Fatalf("got %+v, %v", f, err)
	}
}
