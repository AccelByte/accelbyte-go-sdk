// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil

import (
	"encoding/json"
	"fmt"
	"strings"
)

// KeyedJSONToFrame parses a keyed-json message {"msgType":{...}}. Frame.Type is
// the single top-level key and Payload its value; zero or several keys are
// an error.
func KeyedJSONToFrame(raw string) (*Frame, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, fmt.Errorf("wsutil: keyed-json: empty message")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return nil, fmt.Errorf("wsutil: keyed-json: %w", err)
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("wsutil: keyed-json: no message key")
	}
	if len(m) != 1 {
		return nil, fmt.Errorf("wsutil: keyed-json: want exactly one top-level key, got %d", len(m))
	}
	var key string
	for k := range m {
		key = k
	}
	payload := nullToNil(m[key])
	if payload == nil {
		payload = []byte("{}")
	}
	return &Frame{Type: key, Payload: payload}, nil
}

// EncodeKeyedJSON builds {"<wireKey>":<params>}. A nil params is sent as {}.
func EncodeKeyedJSON(wireKey string, params any) (string, error) {
	p, err := marshalParams(params)
	if err != nil {
		return "", fmt.Errorf("wsutil: keyed-json encode params: %w", err)
	}
	k, err := json.Marshal(wireKey)
	if err != nil {
		return "", fmt.Errorf("wsutil: keyed-json encode: %w", err)
	}
	return "{" + string(k) + ":" + string(p) + "}", nil
}
