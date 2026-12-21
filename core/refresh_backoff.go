// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import "time"

const (
	backoffBase = 30 * time.Second
	backoffCap  = time.Hour
)

// backoffDelay returns the proactive-refresh delay after the given number of consecutive
// failures: 0 for none, then 30s, 60s, 120s, ... capped at 1h.
func backoffDelay(failures int) time.Duration { return backoffDelayWith(failures, 0, 0) }

// backoffDelayWith is backoffDelay with a custom base and cap; a value <= 0 keeps the default.
func backoffDelayWith(failures int, base, limit time.Duration) time.Duration {
	if failures <= 0 {
		return 0
	}
	if base <= 0 {
		base = backoffBase
	}
	if limit <= 0 {
		limit = backoffCap
	}
	d := base
	for i := 1; i < failures; i++ {
		d *= 2
		if d >= limit {
			return limit
		}
	}
	if d > limit {
		return limit
	}
	return d
}
