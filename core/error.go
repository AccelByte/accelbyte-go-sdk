// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// ErrorKind categorises the failure reason.
type ErrorKind int

const (
	ErrorKindUnknown            ErrorKind = iota
	ErrorKindCancelled                    // context cancelled
	ErrorKindTimeout                      // request timeout (context deadline, net timeout)
	ErrorKindNetworkUnreachable           // transport-level failure (connect, DNS, reset)
	ErrorKindAuthError                    // 401 / 403 / token problems
	ErrorKindRateLimited                  // 429
	ErrorKindClientError                  // 4xx (not 401/403/429)
	ErrorKindServerError                  // 5xx
	ErrorKindParseError                   // response decode failure
	ErrorKindConfigError                  // bad SDK configuration (settings, base URL)
)

// ErrorSource identifies which layer produced the error.
type ErrorSource int

const (
	ErrorSourceHTTP      ErrorSource = iota
	ErrorSourceWebSocket             // WS connection or message error
	ErrorSourceAuth                  // credential manager / JWT
	ErrorSourceScheduler             // scheduler failure
)

// RequestInfo captures the outgoing request details for debugging.
type RequestInfo struct {
	Method  string
	URL     string
	Headers http.Header
	// Body is deliberately never populated: request bodies carry credentials (passwords,
	// client secrets, refresh tokens) that must not end up in error values or logs.
	Body      []byte
	Timestamp time.Time
}

// ResponseInfo captures the raw response for debugging.
type ResponseInfo struct {
	StatusCode int
	Headers    http.Header
	Body       []byte // raw response body, bounded by the response body cap (Dispatch: MaxResponseBodyBytes, builder: 1 MiB)
	Timestamp  time.Time
}

// Error is the SDK's rich error type. Use errors.As to unwrap it.
//
//	var sdkErr *accelbyte.Error
//	if errors.As(err, &sdkErr) { ... }
type Error struct {
	Kind    ErrorKind
	Source  ErrorSource
	Message string
	// AGSCode is the backend error code from the JSON body field "errorCode" (falling back to
	// "numericErrorCode"), as a string; "" when absent.
	AGSCode string
	// HTTPStatus is the HTTP status code of the response; 0 when no response was received.
	HTTPStatus int
	Request    *RequestInfo  // nil if request was never sent
	Response   *ResponseInfo // nil if no response was received
	Duration   time.Duration // time from the start of the call (all attempts) to the failure
	Cause      error         // underlying transport error; nil for HTTP status failures
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.Cause }

// IsRetryable is a hint mirroring the default retry policy: it reports true only when the
// request method is GET, HEAD or OPTIONS and either Kind is Timeout or NetworkUnreachable
// or the HTTP status is 500, 502, 503 or 504. Writes, 429, 501, 505+, other 4xx, Cancelled,
// ParseError, ConfigError and Unknown are never retryable. It ignores the
// per-request RetryNonIdempotent opt-in and does not consult the configured retry policy.
func (e *Error) IsRetryable() bool {
	if e == nil || e.Request == nil {
		return false
	}
	switch strings.ToUpper(e.Request.Method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		return false
	}
	if e.Kind == ErrorKindTimeout || e.Kind == ErrorKindNetworkUnreachable {
		return true
	}
	status := e.HTTPStatus
	if status == 0 && e.Response != nil {
		status = e.Response.StatusCode
	}
	switch status {
	case 500, 502, 503, 504:
		return true
	}
	return false
}

// ErrorKindFromStatus maps an HTTP status code to an ErrorKind.
// Used by generated service code to classify HTTP error responses.
func ErrorKindFromStatus(statusCode int) ErrorKind {
	switch {
	case statusCode == 401 || statusCode == 403:
		return ErrorKindAuthError
	case statusCode == 429:
		return ErrorKindRateLimited
	case statusCode >= 500:
		return ErrorKindServerError
	case statusCode >= 400:
		return ErrorKindClientError
	default:
		return ErrorKindUnknown
	}
}

// ErrorKindFromTransportError classifies a failure that produced no HTTP response:
// deadline or net timeout -> Timeout, caller cancellation -> Cancelled, anything else
// (connect failure, DNS, reset) -> NetworkUnreachable.
func ErrorKindFromTransportError(err error) ErrorKind {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return ErrorKindTimeout
	case errors.Is(err, context.Canceled):
		return ErrorKindCancelled
	case errors.As(err, &ne) && ne.Timeout():
		return ErrorKindTimeout
	}
	return ErrorKindNetworkUnreachable
}

// ParseAGSError extracts the backend error code and message from a JSON error body.
// code comes from "errorCode", falling back to "numericErrorCode" (string or number; ""
// when absent). message comes from "errorMessage" and falls back to "HTTP <status>".
func ParseAGSError(status int, body []byte) (code, message string) {
	var m map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(body), &m) == nil {
		code = rawToString(m["errorCode"])
		if code == "" {
			code = rawToString(m["numericErrorCode"])
		}
		message = rawToString(m["errorMessage"])
	}
	if message == "" {
		message = fmt.Sprintf("HTTP %d", status)
	}
	return code, message
}

func rawToString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	switch raw[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	case '{', '[':
		return ""
	}
	return string(raw)
}

// NewHTTPError builds the Error for a response whose status the operation does not treat as
// success. Generated service code calls it so every service classifies errors identically.
func NewHTTPError(resp *Response) *Error {
	code, msg := ParseAGSError(resp.StatusCode, resp.Body)
	return &Error{
		Kind:       ErrorKindFromStatus(resp.StatusCode),
		Source:     ErrorSourceHTTP,
		Message:    msg,
		AGSCode:    code,
		HTTPStatus: resp.StatusCode,
		Request:    resp.Request,
		Response:   &ResponseInfo{StatusCode: resp.StatusCode, Headers: resp.Headers, Body: resp.Body, Timestamp: time.Now()},
		Duration:   resp.Duration,
	}
}

// NewParseError builds the Error for a response body that could not be decoded.
func NewParseError(resp *Response, cause error) *Error {
	e := &Error{Kind: ErrorKindParseError, Source: ErrorSourceHTTP, Message: "failed to decode response", Cause: cause}
	if resp != nil {
		e.HTTPStatus = resp.StatusCode
		e.Request = resp.Request
		e.Response = &ResponseInfo{StatusCode: resp.StatusCode, Headers: resp.Headers, Body: resp.Body, Timestamp: time.Now()}
		e.Duration = resp.Duration
	}
	return e
}

// ErrCacheMiss is returned by Cache.Get when the key is absent or expired.
// Use errors.Is to check for it:
//
//	if errors.Is(err, accelbyte.ErrCacheMiss) { ... }
var ErrCacheMiss = &Error{Kind: ErrorKindClientError, Message: "cache miss"}
