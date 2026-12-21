// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http

import (
	"crypto/rand"
	"math/big"
	"net/http"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// shouldRetry is the shared retry-eligibility check used by all built-in policies.
// attempt is 1-based (1 = after the first failure); maxAttempts counts retries after the
// first try. It retries on any network-level error, and on retryable HTTP status codes.
func shouldRetry(attempt, maxAttempts int, resp *http.Response, err error) bool {
	if attempt > maxAttempts {
		return false
	}
	if err != nil {
		return true // network-level failure
	}
	return resp != nil && retryableStatusCodes[resp.StatusCode]
}

// jittered returns d varied by a random factor in [-frac, +frac). On crypto/rand failure
// it returns d unchanged.
func jittered(d time.Duration, frac float64) time.Duration {
	if d <= 0 || frac <= 0 {
		return d
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1<<20))
	if err != nil {
		return d
	}
	f := float64(n.Int64())/float64(1<<20)*2 - 1 // [-1, 1)
	return d + time.Duration(float64(d)*frac*f)
}

// maxBackoffBase mirrors the root package: a quarter of the int64 range so jitter cannot overflow.
const maxBackoffBase = time.Duration(1<<63-1) / 4

// saturatingBackoff returns initial * 2^shift, saturating instead of overflowing to a negative duration.
func saturatingBackoff(initial time.Duration, shift int) time.Duration {
	if initial <= 0 {
		return initial
	}
	if initial > maxBackoffBase>>uint(shift) {
		return maxBackoffBase
	}
	return initial << uint(shift)
}

// NoRetry never retries. Use for one-shot operations or tests.
type NoRetry struct{}

func NewNoRetry() accelbyte.HttpRetry { return &NoRetry{} }

func (n *NoRetry) ShouldRetry(_ int, _ *http.Response, _ error) bool { return false }
func (n *NoRetry) Delay(_ int) time.Duration                         { return 0 }

// LinearRetry retries up to maxAttempts times with a linear delay: initial * attempt
// (attempt is 1-based, so the first retry waits one initial interval).
type LinearRetry struct {
	maxAttempts int
	initial     time.Duration
}

func NewLinearRetry(maxAttempts int, initial time.Duration) accelbyte.HttpRetry {
	return &LinearRetry{maxAttempts: maxAttempts, initial: initial}
}

func (r *LinearRetry) ShouldRetry(attempt int, resp *http.Response, err error) bool {
	return shouldRetry(attempt, r.maxAttempts, resp, err)
}

func (r *LinearRetry) Delay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	return r.initial * time.Duration(attempt)
}

// ExponentialRetry retries up to maxAttempts times with exponential backoff plus jitter.
// Delay = min(initial * 2^(attempt-1) * (1 +/- jitter), maxDelay); attempt is 1-based.
// Jitter prevents thundering-herd when many clients retry simultaneously.
type ExponentialRetry struct {
	maxAttempts int
	initial     time.Duration
	maxDelay    time.Duration
	jitter      float64
}

// NewExponentialRetry uses the spec defaults for the cap (30s) and jitter (+/-25%).
func NewExponentialRetry(maxAttempts int, initial time.Duration) accelbyte.HttpRetry {
	return NewExponentialRetryWith(maxAttempts, initial, DefaultMaxDelay, DefaultJitter)
}

// NewExponentialRetryWith sets every knob; maxDelay 0 means no cap, jitter 0 means none.
func NewExponentialRetryWith(maxAttempts int, initial, maxDelay time.Duration, jitter float64) accelbyte.HttpRetry {
	return &ExponentialRetry{maxAttempts: maxAttempts, initial: initial, maxDelay: maxDelay, jitter: jitter}
}

func (r *ExponentialRetry) ShouldRetry(attempt int, resp *http.Response, err error) bool {
	return shouldRetry(attempt, r.maxAttempts, resp, err)
}

func (r *ExponentialRetry) Delay(attempt int) time.Duration {
	shift := attempt - 1
	if shift < 0 {
		shift = 0
	}
	if shift > maxBackoffShift {
		shift = maxBackoffShift
	}
	d := jittered(saturatingBackoff(r.initial, shift), r.jitter)
	if r.maxDelay > 0 && d > r.maxDelay {
		d = r.maxDelay
	}
	return d
}
