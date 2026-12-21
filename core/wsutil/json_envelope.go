// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil

import (
	"encoding/json"
	"fmt"
	"strings"
)

// JSONEnvelopeToFrame parses a json-envelope message
// {"topic":"...","payload":{...}}. Frame.Type is topic and Payload is the
// unwrapped payload (Rule 4). A string payload holding JSON is decoded; a
// missing payload falls back to the object minus topic/id.
func JSONEnvelopeToFrame(raw string) (*Frame, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, fmt.Errorf("wsutil: json-envelope: empty message")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return nil, fmt.Errorf("wsutil: json-envelope: %w", err)
	}
	var topic string
	if t, ok := m["topic"]; ok {
		if err := json.Unmarshal(t, &topic); err != nil {
			return nil, fmt.Errorf("wsutil: json-envelope topic: %w", err)
		}
	}
	if topic == "" {
		return nil, fmt.Errorf("wsutil: json-envelope: missing topic")
	}
	var payload []byte
	if p, ok := m["payload"]; ok {
		payload = nullToNil(p)
		var s string
		if json.Unmarshal(p, &s) == nil {
			t := strings.TrimSpace(s)
			switch {
			case t == "":
				payload = nil
			case json.Valid([]byte(t)):
				payload = []byte(t)
			}
		}
	} else {
		delete(m, "topic")
		delete(m, "id")
		b, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("wsutil: json-envelope: %w", err)
		}
		payload = b
	}
	if payload == nil {
		payload = []byte("{}")
	}
	return &Frame{Type: topic, Payload: payload}, nil
}
