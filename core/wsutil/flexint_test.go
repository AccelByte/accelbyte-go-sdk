// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil_test

import (
	"encoding/json"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/wsutil"
)

type flexHolder struct {
	I64 *wsutil.FlexInt[int64]  `json:"i64"`
	I32 *wsutil.FlexInt[int32]  `json:"i32"`
	U64 *wsutil.FlexInt[uint64] `json:"u64"`
}

func TestFlexInt_Number(t *testing.T) {
	var h flexHolder
	if err := json.Unmarshal([]byte(`{"i64":1792558209,"i32":-5,"u64":18446744073709551615}`), &h); err != nil {
		t.Fatal(err)
	}
	if h.I64.Value != 1792558209 || h.I32.Value != -5 || h.U64.Value != 18446744073709551615 {
		t.Errorf("got %d %d %d", h.I64.Value, h.I32.Value, h.U64.Value)
	}
}

func TestFlexInt_NumericString(t *testing.T) {
	var h flexHolder
	if err := json.Unmarshal([]byte(`{"i64":"1792558209","i32":"-5","u64":"18446744073709551615"}`), &h); err != nil {
		t.Fatal(err)
	}
	if h.I64.Value != 1792558209 || h.I32.Value != -5 || h.U64.Value != 18446744073709551615 {
		t.Errorf("got %d %d %d", h.I64.Value, h.I32.Value, h.U64.Value)
	}
}

func TestFlexInt_Null(t *testing.T) {
	var f wsutil.FlexInt64
	f.Value = 7
	if err := json.Unmarshal([]byte(`null`), &f); err != nil {
		t.Fatal(err)
	}
	if f.Value != 7 {
		t.Errorf("null must leave value untouched, got %d", f.Value)
	}
	var h flexHolder
	if err := json.Unmarshal([]byte(`{"i64":null}`), &h); err != nil {
		t.Fatal(err)
	}
	if h.I64 != nil {
		t.Errorf("null pointer field must stay nil")
	}
}

func TestFlexInt_Errors(t *testing.T) {
	for _, in := range []string{
		`{"i64":""}`, `{"i64":"abc"}`, `{"i64":"12x"}`, `{"i64":"1.5"}`, `{"i64":" 1"}`,
		`{"i64":1.5}`, `{"i64":true}`, `{"i64":{}}`, `{"i32":"99999999999"}`, `{"u64":"-1"}`,
	} {
		var h flexHolder
		if err := json.Unmarshal([]byte(in), &h); err == nil {
			t.Errorf("%s: expected error", in)
		}
	}
}

func TestFlexInt_Marshal(t *testing.T) {
	b, err := json.Marshal(wsutil.FlexInt64{Value: 42})
	if err != nil || string(b) != "42" {
		t.Errorf("got %s %v", b, err)
	}
}
