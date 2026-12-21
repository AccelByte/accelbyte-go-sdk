// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http

import "time"

// Content-Type and Authorization header constants used in buildRequest.
const (
	contentTypeJSON     = "application/json"
	contentTypeForm     = "application/x-www-form-urlencoded"
	headerContentType   = "Content-Type"
	headerAuthorization = "Authorization"
	headerUserAgent     = "User-Agent"
	authPrefixBearer    = "Bearer "
	authPrefixBasic     = "Basic "
)

// Retry defaults shared by NewExponentialRetry / NewLinearRetry and the inline default in
// accelbyte.NewClient. DefaultMaxAttempts counts retries after the first try.
// Keep in sync with accelbyte.defaultRetry*.
// (Import cycles prevent a single source; these two const groups must match.)
const (
	DefaultMaxAttempts  = 3
	DefaultInitialDelay = 1000 * time.Millisecond
	DefaultMaxDelay     = 30 * time.Second
	DefaultJitter       = 0.25
)

// maxBackoffShift caps the bit-shift in ExponentialRetry.Delay to prevent
// int64 overflow. 2^30 * 1s is far beyond any useful retry window.
const maxBackoffShift = 30

// drainLimit caps bytes drained from a response body before a retry,
// preventing a large or infinite body from blocking indefinitely.
const drainLimit = 1 << 20 // 1 MiB

// retryableStatusCodes is the set of HTTP status codes that warrant an
// automatic retry: 5xx only, 4xx is a caller error. Must stay in sync with
// accelbyte.retryableHTTPStatuses.
// (Import cycles prevent a single authoritative map; update both together.)
var retryableStatusCodes = map[int]bool{
	500: true, // Internal Server Error
	502: true, // Bad Gateway
	503: true, // Service Unavailable
	504: true, // Gateway Timeout
}
