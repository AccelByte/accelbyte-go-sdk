// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package chat

import (
	"encoding/json"
	"testing"
)

// The live Chat backend sends "processed" as a JSON string although the spec says int64.
func TestGetUserConfigResponse_ProcessedAsString(t *testing.T) {
	for _, in := range []string{`{"processed":"1792558209","config":{}}`, `{"processed":1792558209,"config":{}}`} {
		var r GetUserConfigResponse
		if err := json.Unmarshal([]byte(in), &r); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if r.Processed != 1792558209 || r.Config == nil {
			t.Errorf("%s: got %+v", in, r)
		}
	}
	var r GetUserConfigResponse
	if err := json.Unmarshal([]byte(`{"processed":""}`), &r); err == nil {
		t.Error("empty string must fail")
	}
}

// The live backend returns actionQueryTopicById "data" as one topic object, not an array.
func TestQueryTopicByIdResponse_DataIsObject(t *testing.T) {
	var r QueryTopicByIdResponse
	in := `{"processed":1,"data":{"topicId":"t1","name":"n","type":"GROUP","members":["u1"]}}`
	if err := json.Unmarshal([]byte(in), &r); err != nil {
		t.Fatal(err)
	}
	if r.Data["topicId"] != "t1" || r.Processed != 1 {
		t.Errorf("got %+v", r)
	}
}
