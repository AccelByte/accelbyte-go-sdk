// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// export_test.go exposes internal symbols for behavioral tests only.
// Nothing here is part of the public API.
package accelbyte

import (
	"net/http"
	"time"
)

// NewDefaultExponentialRetry returns the same retry policy NewClient installs
// by default, for comparison against http.NewExponentialRetry in cross-package tests.
func NewDefaultExponentialRetry() HttpRetry {
	return &exponentialRetry{
		maxAttempts: defaultRetryMaxAttempts,
		initial:     defaultRetryInitialDelay,
		maxDelay:    defaultRetryMaxDelay,
		jitter:      defaultRetryJitter,
	}
}

// DefaultRetryMaxAttempts exposes the unexported constant for sync tests.
const DefaultRetryMaxAttempts = defaultRetryMaxAttempts

// DefaultRetryInitialDelay exposes the unexported constant for sync tests.
const DefaultRetryInitialDelay = defaultRetryInitialDelay

// DefaultRetryMaxDelay exposes the unexported constant for sync tests.
const DefaultRetryMaxDelay = defaultRetryMaxDelay

// DefaultRetryJitter exposes the unexported constant for sync tests.
const DefaultRetryJitter = defaultRetryJitter

// RetryableHTTPStatuses exposes the unexported map for sync tests.
// Returns a copy; do not mutate.
func RetryableHTTPStatuses() map[int]bool {
	out := make(map[int]bool, len(retryableHTTPStatuses))
	for k, v := range retryableHTTPStatuses {
		out[k] = v
	}
	return out
}

// RetryableResponse constructs a minimal *http.Response for use in retry tests.
func RetryableResponse(statusCode int) *http.Response {
	return &http.Response{StatusCode: statusCode}
}

// SetClockForTest replaces the clock used for the on-demand backoff gate.
func SetClockForTest(m *DefaultCredentialManager, now func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = now
}

// JoinedForTest reports how many callers joined an in-flight refresh so far.
func JoinedForTest(m *DefaultCredentialManager) int { return int(m.joins.Load()) }

// SetInterfaceMACForTest overrides the MAC lookup and returns a restore func.
func SetInterfaceMACForTest(f func() string) (restore func()) {
	old := interfaceMAC
	interfaceMAC = f
	return func() { interfaceMAC = old }
}

// SetServerClockNowForTest replaces the local clock of a DefaultServerTimeClock.
func SetServerClockNowForTest(c *DefaultServerTimeClock, now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.localNow = now
}

// NewDefaultSchedulerForTest returns the inline scheduler NewClient installs by default.
func NewDefaultSchedulerForTest() Scheduler { return &defaultScheduler{} }

// SetCacheManagerNowForTest replaces the clock of an InMemoryCacheManager.
func SetCacheManagerNowForTest(c *InMemoryCacheManager, now func() time.Time) { c.now = now }

// BackoffDelayWith exposes backoffDelayWith for tests.
func BackoffDelayWith(failures int, base, limit time.Duration) time.Duration {
	return backoffDelayWith(failures, base, limit)
}
