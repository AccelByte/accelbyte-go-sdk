// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"net/http"
	"strings"
)

// LogSquelchHeader is the request header that suppresses the SDK's request/response logging for that
// request (Core Requirements: log squelch). Set it on Request.Headers; Dispatch strips it and never sends
// it. A value of "false" or "0" keeps logging on.
const LogSquelchHeader = "X-AB-LogSquelch"

// PreSendHook runs on every attempt just before the request is sent, after the mandatory headers and the
// authorization header are applied. It may change any part of the request (Core Requirements: pre-send
// hooks). A hook that panics is skipped.
type PreSendHook func(req *http.Request)

// PostSendHook runs on every attempt right after a response arrives, before retry and status handling. It
// may change the response status, headers and body. A hook that panics is skipped.
type PostSendHook func(req *http.Request, resp *http.Response)

func runPreSend(hooks []PreSendHook, req *http.Request) {
	for _, h := range hooks {
		func() {
			defer func() { _ = recover() }()
			h(req)
		}()
	}
}

func runPostSend(hooks []PostSendHook, req *http.Request, resp *http.Response) {
	for _, h := range hooks {
		func() {
			defer func() { _ = recover() }()
			h(req, resp)
		}()
	}
}

// takeLogSquelch removes the squelch header from h and reports whether logging is suppressed.
func takeLogSquelch(h http.Header) bool {
	key := http.CanonicalHeaderKey(LogSquelchHeader)
	vals, ok := h[key]
	if !ok {
		return false
	}
	delete(h, key)
	if len(vals) > 0 {
		v := strings.TrimSpace(strings.ToLower(vals[0]))
		return v != "false" && v != "0"
	}
	return true
}
