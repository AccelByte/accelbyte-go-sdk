// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package ws

// ReadLoopDone returns a channel closed when the current connection's readLoop
// goroutine exits. Returns a nil channel if not connected — callers must capture
// the return value before calling Close(), because Close() nils c.active.
// A nil receive blocks forever; guard with: if done == nil { return }.
// Exported only for tests — not part of the public API.
func ReadLoopDone(c *DefaultWebSocketConnection) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == nil {
		return nil
	}
	return c.active.done
}
