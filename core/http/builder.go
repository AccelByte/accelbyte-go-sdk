// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package http

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/internal/logredact"
)

// ClientAccessor is the subset of *accelbyte.Client the builder needs.
// Defined here (not in package accelbyte) to avoid import cycles.
type ClientAccessor interface {
	BaseURL() string
	ClientID() string
	ClientSecret() string
	AppName() string
	HTTPClient() accelbyte.HttpClient
	Credentials() accelbyte.CredentialManager
	Retry() accelbyte.HttpRetry
}

// HttpRequestBuilder is a fluent HTTP request builder for manual flows.
//
// It is NOT the SDK request pipeline: generated services and wrappers call accelbyte.Client.Dispatch,
// which adds hooks, X-AB-LogSquelch, the 401 refresh gate, ExpectedCodes and error-envelope parsing.
// The builder has none of those. Nothing in services/ or wrappers/ imports it; it is kept as public
// API (and is covered by its own tests), so do not route SDK calls through it.
type HttpRequestBuilder struct {
	client             ClientAccessor
	method             string
	path               string
	pathParams         map[string]string
	queryParams        url.Values
	headers            http.Header
	formParams         url.Values
	jsonBody           any
	bearerAuth         bool
	basicAuth          bool
	retry              accelbyte.HttpRetry // override; nil = use client default
	retryNonIdempotent bool                // opt this one request in to retrying a write
}

// NewBuilder is the base constructor. Generated service helpers (Get, Post, …) call this.
func NewBuilder(client ClientAccessor, method, path string) *HttpRequestBuilder {
	return &HttpRequestBuilder{
		client:      client,
		method:      method,
		path:        path,
		pathParams:  make(map[string]string),
		queryParams: make(url.Values),
		headers:     make(http.Header),
		formParams:  make(url.Values),
	}
}

func Get(client ClientAccessor, path string) *HttpRequestBuilder {
	return NewBuilder(client, http.MethodGet, path)
}
func Post(client ClientAccessor, path string) *HttpRequestBuilder {
	return NewBuilder(client, http.MethodPost, path)
}
func Put(client ClientAccessor, path string) *HttpRequestBuilder {
	return NewBuilder(client, http.MethodPut, path)
}
func Patch(client ClientAccessor, path string) *HttpRequestBuilder {
	return NewBuilder(client, http.MethodPatch, path)
}
func Delete(client ClientAccessor, path string) *HttpRequestBuilder {
	return NewBuilder(client, http.MethodDelete, path)
}

func (b *HttpRequestBuilder) WithPathParam(key, val string) *HttpRequestBuilder {
	b.pathParams[key] = val
	return b
}

func (b *HttpRequestBuilder) WithQueryParam(key, val string) *HttpRequestBuilder {
	b.queryParams.Set(key, val)
	return b
}

func (b *HttpRequestBuilder) WithHeader(key, val string) *HttpRequestBuilder {
	b.headers.Set(key, val)
	return b
}

func (b *HttpRequestBuilder) WithJSONBody(v any) *HttpRequestBuilder {
	b.jsonBody = v
	return b
}

func (b *HttpRequestBuilder) WithFormParam(key, val string) *HttpRequestBuilder {
	b.formParams.Set(key, val)
	return b
}

func (b *HttpRequestBuilder) WithBearerToken() *HttpRequestBuilder {
	b.bearerAuth = true
	return b
}

func (b *HttpRequestBuilder) WithBasicAuth() *HttpRequestBuilder {
	b.basicAuth = true
	return b
}

func (b *HttpRequestBuilder) WithRetry(r accelbyte.HttpRetry) *HttpRequestBuilder {
	b.retry = r
	return b
}

// WithRetryNonIdempotent opts this one request in to retrying PUT, DELETE, POST and PATCH. AGS gives no
// idempotency guarantee for writes and has no idempotency key, so use it only when repeating the request
// is safe. The gate holds for every policy, WithRetry included: without this, a write is sent once.
func (b *HttpRequestBuilder) WithRetryNonIdempotent() *HttpRequestBuilder {
	b.retryNonIdempotent = true
	return b
}

// Execute builds and fires the request, applying the retry policy.
// On any non-2xx terminal response (retries exhausted or non-retryable status),
// it returns a nil *http.Response and a rich *accelbyte.Error — callers never
// need to inspect resp.StatusCode manually.
func (b *HttpRequestBuilder) Execute(ctx context.Context) (*http.Response, error) {
	retry := b.retry
	if retry == nil {
		retry = b.client.Retry()
	}
	// Write gate: no policy, the client's or a WithRetry one, retries PUT/DELETE/POST/PATCH unless this request opted in.
	allowed := b.retryNonIdempotent || b.method == http.MethodGet || b.method == http.MethodHead || b.method == http.MethodOptions
	if g, ok := b.client.(interface {
		RetryAllowed(method string, optIn bool) bool
	}); ok {
		allowed = g.RetryAllowed(b.method, b.retryNonIdempotent)
	}
	if !allowed {
		retry = NewNoRetry()
	}

	traceID := b.newTraceID() // one id per Execute: retries share it
	timeout := b.timeout()
	var resp *http.Response
	var lastErr error
	totalStart := time.Now() // tracks full elapsed time including retries and backoff delays

	for attempt := 1; ; attempt++ { // 1-based: attempt=1 follows the first failure
		// The instance HttpTimeout bounds each attempt (a retry gets the full timeout again); the
		// caller's ctx stays the outer bound. The attempt context is released once its response is
		// drained, or when the caller closes the body of a successful response.
		attemptCtx, cancel := attemptContext(ctx, timeout)
		req, err := b.buildRequest(attemptCtx, traceID)
		if err != nil {
			cancel()
			return nil, &accelbyte.Error{
				Kind:     accelbyte.ErrorKindConfigError,
				Source:   accelbyte.ErrorSourceHTTP,
				Message:  fmt.Sprintf("failed to build request: %v", err),
				Cause:    err,
				Duration: time.Since(totalStart),
			}
		}

		resp, lastErr = b.client.HTTPClient().Do(attemptCtx, req)

		if lastErr == nil {
			if retry.ShouldRetry(attempt, resp, nil) {
				// Retryable status — drain and loop.
				drainAndClose(resp)
				cancel()
			} else if resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				// The caller reads the body after Execute returns: the attempt context lives until Close.
				resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
				return resp, nil
			} else {
				// Non-retryable non-2xx (e.g. 404, exhausted retries on 500).
				// Read a bounded body for the error, then drain and close so the
				// connection returns to the pool.
				body := readBounded(resp)
				drainAndClose(resp)
				cancel()
				return nil, b.wrapError(fmt.Errorf("HTTP %d", resp.StatusCode), time.Since(totalStart), req, resp, body)
			}
		} else {
			// net/http can return (non-nil resp, non-nil err) for redirect errors.
			// Drain and close to return the connection to the pool.
			drainAndClose(resp)
			cancel()
			if !retry.ShouldRetry(attempt, nil, lastErr) {
				return nil, b.wrapError(lastErr, time.Since(totalStart), req, nil, nil)
			}
		}

		delay := retry.Delay(attempt)
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, b.wrapError(ctx.Err(), time.Since(totalStart), req, resp, nil)
		}
	}
}

// timeout returns the instance HttpTimeout when the client exposes it (0 otherwise).
func (b *HttpRequestBuilder) timeout() time.Duration {
	if t, ok := b.client.(interface{ HTTPTimeout() time.Duration }); ok {
		return t.HTTPTimeout()
	}
	return 0
}

// attemptContext returns the context for one attempt: d bounds it (0 = no bound). The parent's
// deadline or cancellation still applies, whichever comes first.
func attemptContext(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, d)
}

// cancelOnClose releases an attempt's context when the caller closes the response body.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// drainAndClose drains up to drainLimit bytes then closes resp.Body so the
// underlying TCP connection can be returned to the pool before a retry.
func drainAndClose(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit))
		resp.Body.Close()
	}
}

func (b *HttpRequestBuilder) buildRequest(ctx context.Context, traceID string) (*http.Request, error) {
	// Substitute path params
	p := b.path
	for k, v := range b.pathParams {
		p = strings.ReplaceAll(p, "{"+k+"}", url.PathEscape(v))
	}

	rawURL := strings.TrimRight(b.client.BaseURL(), "/") + p
	if len(b.queryParams) > 0 {
		rawURL += "?" + b.queryParams.Encode()
	}
	if r, ok := b.client.(interface {
		ResolveServiceURL(rawURL string, websocket bool) string
	}); ok {
		rawURL = r.ResolveServiceURL(rawURL, false) // service_urls override; rebuilt from the base each attempt, never rewritten twice
	}

	var bodyReader io.Reader
	var contentType string

	switch {
	case b.jsonBody != nil:
		data, err := json.Marshal(b.jsonBody)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(data)
		contentType = contentTypeJSON
	case len(b.formParams) > 0:
		bodyReader = strings.NewReader(b.formParams.Encode())
		contentType = contentTypeForm
	}
	defaultJSON := false
	if contentType == "" && (b.method == http.MethodPost || b.method == http.MethodPut || b.method == http.MethodPatch) {
		// Bodiless write: default to JSON (specs consume application/json); caller header wins.
		defaultJSON = true
	}

	req, err := http.NewRequestWithContext(ctx, b.method, rawURL, bodyReader)
	if err != nil {
		return nil, err
	}

	for k, vals := range b.headers {
		for _, v := range vals {
			req.Header.Set(k, v)
		}
	}
	if req.Header.Get(headerUserAgent) == "" {
		req.Header.Set(headerUserAgent, accelbyte.UserAgent())
	}
	b.setMandatoryHeaders(req.Header, traceID)
	if contentType != "" {
		req.Header.Set(headerContentType, contentType)
	} else if defaultJSON && req.Header.Get(headerContentType) == "" {
		req.Header.Set(headerContentType, contentTypeJSON)
	}

	if b.bearerAuth {
		cm := b.client.Credentials()
		if cm == nil {
			return nil, &accelbyte.Error{
				Kind:    accelbyte.ErrorKindConfigError,
				Source:  accelbyte.ErrorSourceHTTP,
				Message: "WithBearerToken requires a CredentialManager; use WithCredentialManager(...)",
			}
		}
		tok, err := cm.GetToken(ctx)
		if err != nil {
			return nil, fmt.Errorf("credential manager: %w", err)
		}
		req.Header.Set(headerAuthorization, authPrefixBearer+tok)
	}

	if b.basicAuth {
		if b.client.ClientID() == "" { // ClientSecret may be empty (public client): sent as "id:"
			return nil, &accelbyte.Error{
				Kind:    accelbyte.ErrorKindConfigError,
				Source:  accelbyte.ErrorSourceHTTP,
				Message: "WithBasicAuth requires ClientID; use WithClientID(...)",
			}
		}
		creds := b.client.ClientID() + ":" + b.client.ClientSecret()
		encoded := base64.StdEncoding.EncodeToString([]byte(creds))
		req.Header.Set(headerAuthorization, authPrefixBasic+encoded)
	}

	return req, nil
}

// redactHeaders returns a clone of h with sensitive header values replaced (the shared rules of
// logredact: Authorization keeps its scheme, Cookie, Set-Cookie and the other credential headers
// become "***"). Error headers never carry a credential in plaintext.
func redactHeaders(h http.Header) http.Header {
	return logredact.HeaderSet(h)
}

func (b *HttpRequestBuilder) wrapError(cause error, elapsed time.Duration, req *http.Request, resp *http.Response, body []byte) *accelbyte.Error {
	e := &accelbyte.Error{
		Source:   accelbyte.ErrorSourceHTTP,
		Message:  cause.Error(),
		Cause:    cause,
		Duration: elapsed,
	}
	if req != nil {
		// net/http errors embed the request URL: the message must carry the redacted one too.
		e.Message = logredact.ErrorText(e.Message, req.URL.String())
		e.Request = &accelbyte.RequestInfo{
			Method:    req.Method,
			URL:       logredact.URL(req.URL.String()),
			Headers:   redactHeaders(req.Header),
			Timestamp: time.Now(),
		}
	}
	switch {
	case errors.Is(cause, context.Canceled), errors.Is(cause, context.DeadlineExceeded):
		e.Kind = accelbyte.ErrorKindFromTransportError(cause)
	case resp != nil:
		e.HTTPStatus = resp.StatusCode
		e.Response = &accelbyte.ResponseInfo{
			StatusCode: resp.StatusCode,
			Headers:    redactHeaders(resp.Header),
			Body:       body,
			Timestamp:  time.Now(),
		}
		e.Kind = accelbyte.ErrorKindFromStatus(resp.StatusCode)
		e.AGSCode, e.Message = accelbyte.ParseAGSError(resp.StatusCode, body)
	default:
		e.Kind = accelbyte.ErrorKindFromTransportError(cause)
	}
	return e
}

// readBounded reads up to drainLimit bytes of resp.Body (nil when there is none).
func readBounded(resp *http.Response) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, drainLimit))
	return b
}

// mandatoryHeaderSource is implemented by *accelbyte.Client; a ClientAccessor without it sends
// neither X-Amzn-Trace-Id nor x-flight-id.
type mandatoryHeaderSource interface {
	TraceIDConfig() (enabled bool, version string)
	FlightID() string
}

// namespaceHeaderSource is implemented by *accelbyte.Client; a ClientAccessor without it sends no Namespace header.
type namespaceHeaderSource interface {
	NamespaceHeader() string
}

func (b *HttpRequestBuilder) newTraceID() string {
	src, ok := b.client.(mandatoryHeaderSource)
	if !ok {
		return ""
	}
	enabled, version := src.TraceIDConfig()
	if !enabled {
		return ""
	}
	return accelbyte.NewTraceID(version)
}

func (b *HttpRequestBuilder) setMandatoryHeaders(h http.Header, traceID string) {
	if traceID != "" && h.Get(accelbyte.HeaderTraceID) == "" {
		h.Set(accelbyte.HeaderTraceID, traceID)
	}
	if src, ok := b.client.(mandatoryHeaderSource); ok {
		if fid := src.FlightID(); fid != "" && h.Get(accelbyte.HeaderFlightID) == "" {
			h.Set(accelbyte.HeaderFlightID, fid)
		}
	}
	if src, ok := b.client.(namespaceHeaderSource); ok {
		if ns := src.NamespaceHeader(); ns != "" && h.Get(accelbyte.HeaderNamespace) == "" {
			h.Set(accelbyte.HeaderNamespace, ns)
		}
	}
}
