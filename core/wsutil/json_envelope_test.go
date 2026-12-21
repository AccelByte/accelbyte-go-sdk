// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil_test

import (
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
)

func TestJSONEnvelopeToFrame(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		typ     string
		payload string
		wantErr bool
	}{
		{name: "payload extraction (rule 4)", raw: `{"MessageID":"","Code":200,"topic":"DSHUB_CONNECTED","payload":{"connectionId":"8be1"}}`, typ: "DSHUB_CONNECTED", payload: `{"connectionId":"8be1"}`},
		{name: "string payload with json", raw: `{"topic":"T","payload":"{\"a\":1}"}`, typ: "T", payload: `{"a":1}`},
		{name: "blank string payload", raw: `{"topic":"T","payload":"  "}`, typ: "T", payload: `{}`},
		{name: "non-json string payload kept", raw: `{"topic":"T","payload":"hello"}`, typ: "T", payload: `"hello"`},
		{name: "null payload", raw: `{"topic":"T","payload":null}`, typ: "T", payload: `{}`},
		{name: "missing payload uses rest", raw: `{"topic":"T","id":"9","a":1}`, typ: "T", payload: `{"a":1}`},
		{name: "missing topic", raw: `{"payload":{}}`, wantErr: true},
		{name: "topic wrong type", raw: `{"topic":3}`, wantErr: true},
		{name: "malformed", raw: `{"topic":`, wantErr: true},
		{name: "empty", raw: ``, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, err := wsutil.JSONEnvelopeToFrame(tc.raw)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err == nil && (f.Type != tc.typ || string(f.Payload) != tc.payload) {
				t.Fatalf("got %q %s", f.Type, f.Payload)
			}
		})
	}
}

func TestParseJSONMapInt(t *testing.T) {
	if m := wsutil.ParseJSONMapInt(`{"udp":7777,"tcp":7778}`); m["udp"] != 7777 || m["tcp"] != 7778 {
		t.Fatalf("got %v", m)
	}
	for _, s := range []string{"", "  ", "{}", "nope"} {
		if m := wsutil.ParseJSONMapInt(s); m != nil {
			t.Fatalf("ParseJSONMapInt(%q) = %v, want nil", s, m)
		}
	}
}
