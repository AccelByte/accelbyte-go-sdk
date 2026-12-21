// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"fmt"
)

type tokenListener struct {
	id string
	fn func(*TokenData)
}

// AddTokenListener registers fn under id, replacing any listener with the same id (which
// keeps its position). Listeners run in registration order with no manager lock held, in the
// order the changes were applied (possibly on the goroutine of a concurrent change); a nil token means the session was dropped.
func (m *DefaultCredentialManager) AddTokenListener(id string, fn func(*TokenData)) {
	if fn == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.listeners {
		if m.listeners[i].id == id {
			m.listeners[i].fn = fn
			return
		}
	}
	m.listeners = append(m.listeners, tokenListener{id: id, fn: fn})
}

// RemoveTokenListener unregisters the listener with the given id, if any.
func (m *DefaultCredentialManager) RemoveTokenListener(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.listeners {
		if m.listeners[i].id == id {
			m.listeners = append(m.listeners[:i:i], m.listeners[i+1:]...)
			return
		}
	}
}

// drain delivers queued notifications in the order the state changes were applied. Exactly
// one goroutine drains at a time; a caller that finds a drain running leaves its event to it
// (so a listener that re-enters the manager never blocks on its own delivery). No lock is
// held while a listener runs. Must NOT be called with m.mu or m.storageMu held.
func (m *DefaultCredentialManager) drain() {
	m.mu.Lock()
	if m.draining {
		m.mu.Unlock()
		return
	}
	m.draining = true
	for len(m.events) > 0 {
		ev := m.events[0]
		m.events[0] = tokenEvent{}
		m.events = m.events[1:]
		snapshot := append([]tokenListener(nil), m.listeners...)
		m.mu.Unlock()

		for _, l := range snapshot {
			var arg *TokenData
			if ev.tok != nil {
				arg = cloneToken(ev.tok)
			}
			m.callListener(l, arg)
		}
		m.mu.Lock()
	}
	m.draining = false
	m.mu.Unlock()
}

func (m *DefaultCredentialManager) callListener(l tokenListener, tok *TokenData) {
	defer func() {
		if r := recover(); r != nil {
			m.safeLog(func() {
				m.logger.Error("token listener panicked",
					LogField{Key: "listener", Value: l.id},
					LogField{Key: "panic", Value: fmt.Sprintf("%v", r)})
			})
		}
	}()
	l.fn(tok)
}
