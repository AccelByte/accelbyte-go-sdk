// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
)

// JSONRPCEnvelope is a parsed JSON-RPC 2.0 message.
// HasID is false for server-pushed events (absent or null id); numeric ids are
// rendered as strings in ID.
type JSONRPCEnvelope struct {
	ID     string
	HasID  bool // the "id" key is present and non-null (ID may still be "")
	Method string
	Params json.RawMessage
	Result json.RawMessage
	Error  json.RawMessage
}

// ParseJSONRPCEnvelope parses one JSON-RPC message. A single message that is
// still wrapped in CaSr/CaEd markers is unwrapped first; messages split over
// several frames must be joined with FragmentAssembler beforehand.
func ParseJSONRPCEnvelope(raw string) (*JSONRPCEnvelope, error) {
	text := strings.TrimSpace(raw)
	if len(text) >= len(JSONRPCFrameStart)+len(JSONRPCFrameEnd) &&
		strings.HasPrefix(text, JSONRPCFrameStart) && strings.HasSuffix(text, JSONRPCFrameEnd) {
		text = strings.TrimSpace(text[len(JSONRPCFrameStart) : len(text)-len(JSONRPCFrameEnd)])
	}
	if text == "" {
		return nil, fmt.Errorf("wsutil: jsonrpc: empty message")
	}
	var w struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &w); err != nil {
		return nil, fmt.Errorf("wsutil: jsonrpc: %w", err)
	}
	env := &JSONRPCEnvelope{
		Method: w.Method,
		Params: nullToNil(w.Params),
		Result: nullToNil(w.Result),
		Error:  nullToNil(w.Error),
	}
	if id := nullToNil(w.ID); id != nil {
		env.HasID = true
		switch id[0] {
		case '"':
			if err := json.Unmarshal(id, &env.ID); err != nil {
				return nil, fmt.Errorf("wsutil: jsonrpc id: %w", err)
			}
		case '{', '[', 't', 'f':
			return nil, fmt.Errorf("wsutil: jsonrpc: unsupported id %s", id)
		default:
			env.ID = string(id)
		}
	}
	return env, nil
}

func nullToNil(m json.RawMessage) json.RawMessage {
	m = bytes.TrimSpace(m)
	if len(m) == 0 || string(m) == "null" {
		return nil
	}
	return m
}

// JSONRPCToFrame converts a server-pushed event into a Frame: Type is the
// method name, Payload is params ({} when absent).
func JSONRPCToFrame(env *JSONRPCEnvelope) (*Frame, error) {
	if env == nil {
		return nil, fmt.Errorf("wsutil: jsonrpc: nil envelope")
	}
	if env.Method == "" {
		return nil, fmt.Errorf("wsutil: jsonrpc: missing method")
	}
	payload := []byte(env.Params)
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	return &Frame{Type: env.Method, Payload: payload}, nil
}

// EncodeJSONRPC builds a plain (unframed, Rule 1) JSON-RPC 2.0 request.
// A nil params is sent as {}.
func EncodeJSONRPC(id, method string, params any) (string, error) {
	p, err := marshalParams(params)
	if err != nil {
		return "", fmt.Errorf("wsutil: jsonrpc encode params: %w", err)
	}
	msg := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      string          `json:"id,omitempty"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}{JSONRPC: "2.0", ID: id, Method: method, Params: p}
	b, err := json.Marshal(msg)
	if err != nil {
		return "", fmt.Errorf("wsutil: jsonrpc encode: %w", err)
	}
	return string(b), nil
}

// marshalParams marshals v, mapping nil and JSON null to {}.
func marshalParams(v any) (json.RawMessage, error) {
	if v == nil {
		return json.RawMessage("{}"), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if string(b) == "null" {
		return json.RawMessage("{}"), nil
	}
	return b, nil
}

var idCounter atomic.Int64

// NewID returns a process-unique string message id for request correlation.
func NewID() string {
	return strconv.FormatInt(idCounter.Add(1), 10)
}

// JSONRPCError is the error object of a JSON-RPC error response. It
// implements error.
type JSONRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *JSONRPCError) Error() string {
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// NewJSONRPCError builds a JSONRPCError from an envelope's Error field. An
// object that does not parse is kept verbatim as the message.
func NewJSONRPCError(raw json.RawMessage) *JSONRPCError {
	var e JSONRPCError
	if err := json.Unmarshal(raw, &e); err != nil {
		return &JSONRPCError{Message: string(raw)}
	}
	return &e
}
