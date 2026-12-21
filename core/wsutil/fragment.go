// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsutil

import (
	"errors"
	"sync"
)

const (
	// JSONRPCFrameStart is the default start marker the server wraps around a
	// JSON-RPC message when X-Ab-RpcEnvelopeStart is negotiated.
	JSONRPCFrameStart = "CaSr"
	// JSONRPCFrameEnd is the default end marker (X-Ab-RpcEnvelopeEnd).
	JSONRPCFrameEnd = "CaEd"
)

// MaxAssembledMessageBytes caps the size of one reassembled message.
const MaxAssembledMessageBytes = 16 << 20

// ErrMessageTooLarge is returned by Feed when a message exceeds
// MaxAssembledMessageBytes.
var ErrMessageTooLarge = errors.New("wsutil: assembled message exceeds MaxAssembledMessageBytes")

// FragmentAssembler reassembles server messages that are wrapped in start/end
// markers and may span several WebSocket text frames. The zero value is ready
// to use with the default CaSr/CaEd markers. It is safe for concurrent use and
// must not be copied after first use.
type FragmentAssembler struct {
	// Start and End override the default markers when both are non-empty.
	// Set them before the first Feed.
	Start, End string

	mu    sync.Mutex
	cache []byte
	open  bool
}

func (a *FragmentAssembler) markers() (string, string) {
	if a.Start != "" && a.End != "" {
		return a.Start, a.End
	}
	return JSONRPCFrameStart, JSONRPCFrameEnd
}

// Feed consumes one WebSocket text frame. It returns the complete message
// (markers stripped) and true when one is ready, or "" and false while more
// fragments are needed. A frame with neither marker and no assembly in
// progress is a complete unframed message and is returned as is (Rule 3). A
// frame carrying only an end marker with no assembly in progress is stray and
// is dropped. When the partial assembly would exceed MaxAssembledMessageBytes
// it is dropped and ErrMessageTooLarge is returned.
func (a *FragmentAssembler) Feed(frame string) (string, bool, error) {
	start, end := a.markers()
	a.mu.Lock()
	defer a.mu.Unlock()

	hasStart := len(frame) >= len(start) && frame[:len(start)] == start
	minLen := len(end)
	if hasStart {
		minLen += len(start)
	}
	hasEnd := len(frame) >= minLen && frame[len(frame)-len(end):] == end

	switch {
	case hasStart && hasEnd:
		a.reset()
		return frame[len(start) : len(frame)-len(end)], true, nil
	case !hasStart && !hasEnd && !a.open:
		return frame, true, nil
	case !hasStart && hasEnd && !a.open:
		return "", false, nil // stray end marker
	case !hasEnd:
		if hasStart {
			a.cache = a.cache[:0]
			a.open = true
			frame = frame[len(start):]
		}
		if len(a.cache)+len(frame) > MaxAssembledMessageBytes {
			a.reset()
			return "", false, ErrMessageTooLarge
		}
		a.cache = append(a.cache, frame...)
		return "", false, nil
	default: // end marker only, assembly in progress
		body := frame[:len(frame)-len(end)]
		if len(a.cache)+len(body) > MaxAssembledMessageBytes {
			a.reset()
			return "", false, ErrMessageTooLarge
		}
		complete := string(a.cache) + body
		a.reset()
		return complete, true, nil
	}
}

// Reset drops any partial assembly (call on every connect).
func (a *FragmentAssembler) Reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reset()
}

func (a *FragmentAssembler) reset() {
	a.cache = nil
	a.open = false
}
