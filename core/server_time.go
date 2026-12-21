// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// ServerTimeClock provides server-corrected UTC time for telemetry timestamps and TOTP
// (Swappable-Interfaces §9, Porting §20). The default fetches AGS time once after a token
// grant, tracks drift locally and re-syncs every hour.
type ServerTimeClock interface {
	// Now never fails: before the first sync it returns the local UTC time (and warns).
	Now() time.Time
	// Sync fetches the server time and records the drift. It returns the error on failure
	// when called directly; automatic syncs ignore it.
	Sync(ctx context.Context) (time.Time, error)
	IsSynced() bool
	// LastSyncedAt reports when the last successful sync happened; ok is false before one.
	LastSyncedAt() (at time.Time, ok bool)
}

const (
	// ServerTimePath is the public, unauthenticated time endpoint.
	ServerTimePath = "/basic/v1/public/misc/time"
	// ServerTimeResyncInterval is how stale a sync may get before Now triggers a re-sync.
	ServerTimeResyncInterval = time.Hour
	// ServerTimeNotSyncedWarning is logged when Now is asked before any sync.
	ServerTimeNotSyncedWarning = "Server time not synced — telemetry timestamps and TOTP will be inaccurate"

	serverTimeSyncTimeout = 10 * time.Second
)

// NoOpServerTimeClock is the explicit opt-out: it always returns local UTC time.
type NoOpServerTimeClock struct{}

func (NoOpServerTimeClock) Now() time.Time { return time.Now().UTC() }
func (NoOpServerTimeClock) Sync(_ context.Context) (time.Time, error) {
	return time.Now().UTC(), nil
}
func (NoOpServerTimeClock) IsSynced() bool                  { return false }
func (NoOpServerTimeClock) LastSyncedAt() (time.Time, bool) { return time.Time{}, false }

// DefaultServerTimeClock tracks the offset between the AGS clock and the local clock.
// The offset is applied to the local monotonic clock, so wall-clock jumps after a sync do
// not move Now. It is safe for concurrent use.
//
// Re-sync happens lazily: a Now call that finds the last sync older than
// ServerTimeResyncInterval starts one background sync (no timer is kept alive).
type DefaultServerTimeClock struct {
	d      Dispatcher
	logger Logger

	mu       sync.Mutex
	offset   time.Duration
	synced   bool
	last     time.Time
	warned   bool
	syncing  bool
	localNow func() time.Time // replaced in tests
}

// NewDefaultServerTimeClock builds the default clock; d fetches ServerTimePath.
// logger may be nil.
func NewDefaultServerTimeClock(d Dispatcher, logger Logger) *DefaultServerTimeClock {
	if logger == nil {
		logger = &noOpLogger{}
	}
	return &DefaultServerTimeClock{d: d, logger: logger, localNow: time.Now}
}

func (c *DefaultServerTimeClock) Now() time.Time {
	c.mu.Lock()
	local := c.localNow()
	synced, offset, last := c.synced, c.offset, c.last
	warn := !synced && !c.warned
	if warn {
		c.warned = true
	}
	stale := synced && local.Sub(last) >= ServerTimeResyncInterval && !c.syncing
	if stale {
		c.syncing = true
	}
	c.mu.Unlock()

	if warn {
		c.logger.Warn(ServerTimeNotSyncedWarning)
	}
	if stale {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), serverTimeSyncTimeout)
			defer cancel()
			_, _ = c.Sync(ctx)
		}()
	}
	if !synced {
		return local.UTC()
	}
	return local.Add(offset).UTC()
}

func (c *DefaultServerTimeClock) Sync(ctx context.Context) (time.Time, error) {
	defer func() {
		c.mu.Lock()
		c.syncing = false
		c.mu.Unlock()
	}()
	before := c.localNow()
	resp, err := c.d.Dispatch(ctx, &Request{
		Method: "GET", Path: ServerTimePath, Auth: AuthNone,
		Headers: map[string]string{"Accept": "application/json"}, ExpectedCodes: []int{200},
	})
	if err != nil {
		c.logger.Warn("server time sync failed", LogField{Key: "error", Value: err.Error()})
		return time.Time{}, err
	}
	after := c.localNow()
	var body struct {
		CurrentTime string `json:"currentTime"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return time.Time{}, &Error{Kind: ErrorKindParseError, Source: ErrorSourceHTTP, Message: "server time: failed to decode response", Cause: err}
	}
	server, err := time.Parse(time.RFC3339Nano, body.CurrentTime)
	if err != nil {
		return time.Time{}, &Error{Kind: ErrorKindParseError, Source: ErrorSourceHTTP, Message: fmt.Sprintf("server time: bad currentTime %q", body.CurrentTime), Cause: err}
	}
	// The server stamped the response somewhere inside the round trip; assume the middle.
	mid := before.Add(after.Sub(before) / 2)
	c.mu.Lock()
	c.offset = server.Sub(mid)
	c.synced, c.last, c.warned = true, after, false
	c.mu.Unlock()
	return server.UTC(), nil
}

func (c *DefaultServerTimeClock) IsSynced() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.synced
}

func (c *DefaultServerTimeClock) LastSyncedAt() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last, c.synced
}

// serverTimeSyncListenerID identifies the token listener NewClient registers.
const serverTimeSyncListenerID = "accelbyte.servertime"

// autoSyncServerTime registers a token listener that starts a fire-and-forget Sync after
// every stored token (login or refresh, i.e. every token grant). Skipped for the no-op
// clock and when no base URL is known.
func autoSyncServerTime(cm CredentialManager, clk ServerTimeClock, base func() string) {
	switch clk.(type) {
	case NoOpServerTimeClock, *NoOpServerTimeClock:
		return
	}
	cm.AddTokenListener(serverTimeSyncListenerID, func(tok *TokenData) {
		if tok == nil || base() == "" {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), serverTimeSyncTimeout)
			defer cancel()
			_, _ = clk.Sync(ctx)
		}()
	})
}
