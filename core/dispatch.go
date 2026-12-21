// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path/filepath"
	"sort"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/internal/logredact"
)

// defaultMaxResponseBodyBytes is the cap on response bodies read by Dispatch. Bodies are buffered
// in memory, so the cap bounds memory per call; callers needing larger bodies (bulk exports) should
// stream outside Dispatch. Override via WithMaxResponseBodyBytes.
const defaultMaxResponseBodyBytes int64 = 64 << 20 // 64 MiB

// defaultMaxUploadBytes is the cap on the sum of file part bytes of one multipart request.
// Override via WithMaxUploadBytes.
const defaultMaxUploadBytes int64 = 64 << 20 // 64 MiB

// quoteFieldValue escapes a multipart header parameter: CR and LF removed, backslash and quote escaped.
// quoteHeaderValue drops CR, LF and NUL so a value cannot end its part header line or add headers.
func quoteHeaderValue(s string) string {
	return strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(s)
}

func quoteFieldValue(s string) string {
	s = strings.NewReplacer("\r", "", "\n", "").Replace(s)
	return strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(s)
}

// buildMultipart renders text parts (sorted by key) then file parts into one body.
// It returns the body, its Content-Type, the part count and the total file bytes.
func buildMultipart(form map[string]string, files []FilePart, maxUpload int64) ([]byte, string, int, int64, error) {
	// Resolve file data first so the cap is checked before anything is rendered.
	datas := make([][]byte, len(files))
	var total int64
	for i, f := range files {
		switch {
		case f.Data != nil:
			datas[i] = f.Data
		case f.Reader != nil:
			// Read at most the remaining budget plus one byte, so an oversized stream stops early.
			d, err := io.ReadAll(io.LimitReader(f.Reader, maxUpload-total+1))
			if err != nil {
				return nil, "", 0, 0, fmt.Errorf("read file part %q: %w", f.FieldName, err)
			}
			datas[i] = d
		}
		total += int64(len(datas[i]))
		if total > maxUpload {
			return nil, "", 0, 0, fmt.Errorf("multipart upload exceeds %d byte limit", maxUpload)
		}
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := 0
	for _, k := range keys {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"`, quoteFieldValue(k)))
		pw, err := w.CreatePart(h)
		if err != nil {
			return nil, "", 0, 0, err
		}
		if _, err := pw.Write([]byte(form[k])); err != nil {
			return nil, "", 0, 0, err
		}
		parts++
	}
	for i, f := range files {
		name := f.FileName
		if name == "" {
			name = f.FieldName
		}
		ct := f.ContentType
		if ct == "" {
			ct = mime.TypeByExtension(filepath.Ext(name))
		}
		if ct == "" {
			ct = "application/octet-stream"
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, quoteFieldValue(f.FieldName), quoteFieldValue(name)))
		h.Set("Content-Type", quoteHeaderValue(ct))
		pw, err := w.CreatePart(h)
		if err != nil {
			return nil, "", 0, 0, err
		}
		if _, err := pw.Write(datas[i]); err != nil {
			return nil, "", 0, 0, err
		}
		parts++
	}
	if err := w.Close(); err != nil {
		return nil, "", 0, 0, err
	}
	return buf.Bytes(), w.FormDataContentType(), parts, total, nil
}

// isNilValue detects a typed nil inside an interface — e.g. (*T)(nil) stored as any.
// The plain `v != nil` check on an interface is true when the type is set but the pointer is nil.
func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Ptr, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// Dispatch implements Dispatcher. It translates an SDK Request into a net/http
// request, fires it through the configured HttpClient (with retry), and returns
// the response body as a fully-read []byte.
// Implemented inline to avoid an import cycle with the http/ sub-package.
// Note: Dispatch never follows HTTP redirects. All 3xx responses are returned
// as-is so callers can inspect the Location header (OAuth, SSO flows).
// If an AGS endpoint requires redirect following, stream it outside Dispatch.
func (c *Client) Dispatch(ctx context.Context, req *Request) (*Response, error) {
	p := req.Path
	if p != "" && !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	for k, v := range req.PathParams {
		p = strings.ReplaceAll(p, "{"+k+"}", url.PathEscape(v))
	}
	rawURL := strings.TrimRight(c.cp.BaseURL(), "/") + p
	q := url.Values{}
	for k, v := range req.QueryParams {
		q.Set(k, v)
	}
	for k, vals := range req.QuerySliceParams {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	if len(q) > 0 {
		rawURL += "?" + q.Encode()
	}
	rawURL = c.ResolveServiceURL(rawURL, false) // service_urls override; once per call, so retries re-send the rewritten URL

	start := time.Now()
	reqInfo := &RequestInfo{Method: req.Method, URL: logredact.URL(rawURL), Timestamp: start}

	var bodyBytes []byte
	var contentType string
	var multipartLog string // non-empty: body is multipart, log this instead of the bytes
	switch {
	case len(req.Files) > 0:
		body, ct, parts, fileBytes, err := buildMultipart(req.FormParams, req.Files, c.cfg.MaxUploadBytes)
		if err != nil {
			return nil, &Error{Kind: ErrorKindConfigError, Source: ErrorSourceHTTP, Message: fmt.Sprintf("multipart body: %v", err), Cause: err, Request: reqInfo}
		}
		bodyBytes = body
		contentType = ct
		multipartLog = fmt.Sprintf("[multipart/form-data: %d parts, %d bytes]", parts, fileBytes)
	case req.JSONBody != nil && !isNilValue(req.JSONBody):
		data, err := json.Marshal(req.JSONBody)
		if err != nil {
			return nil, &Error{Kind: ErrorKindParseError, Source: ErrorSourceHTTP, Message: fmt.Sprintf("json marshal: %v", err), Cause: err, Request: reqInfo}
		}
		bodyBytes = data
		contentType = "application/json"
	case len(req.FormParams) > 0:
		fv := url.Values{}
		for k, v := range req.FormParams {
			fv.Set(k, v)
		}
		bodyBytes = []byte(fv.Encode())
		contentType = "application/x-www-form-urlencoded"
	}
	if contentType == "" && (req.Method == http.MethodPost || req.Method == http.MethodPut || req.Method == http.MethodPatch) {
		// Bodiless write: the specs consume application/json and some gateways answer 406 without it.
		// Only a default; a caller header or PreSendHook still wins.
		contentType = "application/json"
	}

	var authHeader string
	switch req.Auth {
	case AuthBearer:
		tok, err := c.cfg.CredentialManager.GetToken(ctx)
		if err != nil {
			if ae, ok := err.(*Error); ok {
				if ae.Request != nil {
					return nil, ae
				}
				// The manager may hand out shared sentinel errors: decorate a copy that
				// wraps the original so errors.Is/As still match it.
				cp := *ae
				cp.Cause = ae
				cp.Request = reqInfo
				return nil, &cp
			}
			return nil, &Error{Kind: ErrorKindAuthError, Source: ErrorSourceAuth, Message: fmt.Sprintf("credential manager: %v", err), Cause: err, Request: reqInfo}
		}
		authHeader = "Bearer " + tok
	case AuthBasic:
		if c.cp.ClientID() == "" {
			return nil, &Error{Kind: ErrorKindConfigError, Source: ErrorSourceAuth, Message: "AuthBasic requested but ClientID not configured; use WithClientID (an empty ClientSecret is sent as a public client)", Request: reqInfo}
		}
		creds := c.cp.ClientID() + ":" + c.cp.ClientSecret()
		authHeader = "Basic " + base64.StdEncoding.EncodeToString([]byte(creds))
	}

	// HttpTimeout bounds each attempt, not the whole call: a retried request gets the full timeout
	// again. The caller's ctx stays the outer bound (the earlier deadline wins). The last attempt's
	// context must outlive the response body read, so it is released on return.
	var cancelAttempt context.CancelFunc = func() {}
	defer func() { cancelAttempt() }()
	retry := c.cfg.HttpRetry
	if !c.RetryAllowed(req.Method, req.RetryNonIdempotent) {
		retry = noRetry{}
	}
	traceID := c.newTraceIDForRequest() // one id per Dispatch: retries share it
	var httpResp *http.Response
	var lastErr error
	tokenUsed := strings.TrimPrefix(authHeader, "Bearer ")
	// logHTTP, lastURL and lastPath describe the most recent attempt; the response body is
	// logged once, for the final response, under that attempt's squelch decision.
	var logHTTP bool
	var lastURL, lastPath string
	for authRetried := false; ; authRetried = true {
		for attempt := 1; ; attempt++ { // 1-based: attempt=1 follows the first failure
			cancelAttempt() // the previous attempt's response is already drained and closed
			attemptCtx, cancel := attemptContext(ctx, c.cfg.HttpTimeout)
			cancelAttempt = cancel
			var bodyReader io.Reader
			if len(bodyBytes) > 0 {
				bodyReader = bytes.NewReader(bodyBytes)
			}
			httpReq, err := http.NewRequestWithContext(attemptCtx, req.Method, rawURL, bodyReader)
			if err != nil {
				return nil, &Error{Kind: ErrorKindConfigError, Source: ErrorSourceHTTP, Message: logredact.ErrorText(fmt.Sprintf("build request: %v", err), rawURL), Cause: err, Request: reqInfo, Duration: time.Since(start)}
			}
			if httpReq.URL.Host == "" || (httpReq.URL.Scheme != "http" && httpReq.URL.Scheme != "https") {
				return nil, &Error{Kind: ErrorKindConfigError, Source: ErrorSourceHTTP, Message: fmt.Sprintf("invalid base URL %q: need http(s) scheme and host", c.cp.BaseURL()), Request: reqInfo, Duration: time.Since(start)}
			}
			for k, v := range req.Headers {
				httpReq.Header.Set(k, v)
			}
			if contentType != "" && httpReq.Header.Get("Content-Type") == "" {
				httpReq.Header.Set("Content-Type", contentType)
			}
			if multipartLog != "" {
				httpReq.Header.Set("Content-Type", contentType) // the boundary must match the body
			}
			if httpReq.Header.Get("User-Agent") == "" {
				httpReq.Header.Set("User-Agent", UserAgent())
			}
			c.setMandatoryHeaders(httpReq.Header, traceID)
			if authHeader != "" {
				httpReq.Header.Set("Authorization", authHeader)
			}
			squelched := takeLogSquelch(httpReq.Header)
			logHTTP = c.cfg.LogHTTP && !squelched && c.cfg.Logger != nil
			lastURL, lastPath = httpReq.URL.String(), httpReq.URL.Path
			runPreSend(c.cfg.PreSendHooks, httpReq)
			if logHTTP {
				c.cfg.Logger.Debug("HTTP Request",
					LogField{Key: "method", Value: httpReq.Method},
					LogField{Key: "url", Value: logredact.URL(lastURL)},
					LogField{Key: "headers", Value: redactedHeaders(httpReq.Header)})
				if c.bodyLoggingEnabled() {
					text := multipartLog
					if text == "" {
						text = c.redactor.Body(httpReq.Header.Get("Content-Type"), httpReq.URL.Path, bodyBytes)
					}
					if text != "" {
						c.cfg.Logger.Trace("HTTP Request body", LogField{Key: "body", Value: text})
					}
				}
			}
			httpResp, lastErr = c.cfg.HttpClient.Do(attemptCtx, httpReq)
			if lastErr == nil && httpResp != nil {
				runPostSend(c.cfg.PostSendHooks, httpReq, httpResp)
				if logHTTP {
					c.cfg.Logger.Debug("HTTP Response", LogField{Key: "status", Value: httpResp.StatusCode})
				}
			}
			if lastErr == nil && !retry.ShouldRetry(attempt, httpResp, nil) {
				break
			}
			if lastErr != nil && !retry.ShouldRetry(attempt, nil, lastErr) {
				break
			}
			if httpResp != nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(httpResp.Body, 1<<20))
				httpResp.Body.Close()
			}
			select {
			case <-time.After(retry.Delay(attempt)):
			case <-ctx.Done():
				return nil, &Error{Kind: ErrorKindFromTransportError(ctx.Err()), Source: ErrorSourceHTTP, Message: ctx.Err().Error(), Cause: ctx.Err(), Request: reqInfo, Duration: time.Since(start)}
			}
		}
		if lastErr == nil && httpResp != nil && httpResp.StatusCode == http.StatusUnauthorized &&
			req.Auth == AuthBearer && !authRetried {
			if h, ok := c.cfg.CredentialManager.(TokenRejectionHandler); ok && h.OnTokenRejected(ctx, tokenUsed) == nil {
				// Retry only with a genuinely new token; the same one would just 401 again.
				if tok, err := c.cfg.CredentialManager.GetToken(ctx); err == nil && tok != tokenUsed {
					_, _ = io.Copy(io.Discard, io.LimitReader(httpResp.Body, 1<<20))
					httpResp.Body.Close()
					authHeader = "Bearer " + tok
					continue
				}
			}
		}
		break
	}
	if lastErr == nil && httpResp == nil {
		return nil, &Error{Kind: ErrorKindUnknown, Source: ErrorSourceHTTP, Message: "HttpClient.Do returned nil response and nil error", Request: reqInfo, Duration: time.Since(start)}
	}
	if lastErr != nil {
		return nil, &Error{Kind: ErrorKindFromTransportError(lastErr), Source: ErrorSourceHTTP, Message: logredact.ErrorText(lastErr.Error(), lastURL), Cause: lastErr, Request: reqInfo, Duration: time.Since(start)}
	}

	defer httpResp.Body.Close()
	maxBody := c.cfg.MaxResponseBodyBytes
	body, err := io.ReadAll(io.LimitReader(httpResp.Body, maxBody+1))
	if err != nil {
		return nil, &Error{Kind: ErrorKindFromTransportError(err), Source: ErrorSourceHTTP, Message: logredact.ErrorText(fmt.Sprintf("read body: %v", err), lastURL), Cause: err, HTTPStatus: httpResp.StatusCode, Request: reqInfo, Duration: time.Since(start)}
	}
	if int64(len(body)) > maxBody {
		return nil, &Error{Kind: ErrorKindServerError, Source: ErrorSourceHTTP, Message: fmt.Sprintf("response body exceeds %d byte limit", maxBody), HTTPStatus: httpResp.StatusCode, Request: reqInfo, Duration: time.Since(start)}
	}
	if logHTTP && c.bodyLoggingEnabled() {
		if text := c.redactor.Body(httpResp.Header.Get("Content-Type"), lastPath, body); text != "" {
			c.cfg.Logger.Trace("HTTP Response body",
				LogField{Key: "status", Value: httpResp.StatusCode},
				LogField{Key: "body", Value: text})
		}
	}
	resp := &Response{StatusCode: httpResp.StatusCode, Headers: httpResp.Header, Body: body, Request: reqInfo, Duration: time.Since(start)}

	if len(req.ExpectedCodes) > 0 {
		found := false
		for _, c := range req.ExpectedCodes {
			if httpResp.StatusCode == c {
				found = true
				break
			}
		}
		if !found {
			return nil, NewHTTPError(resp)
		}
	}

	return resp, nil
}

// attemptContext returns the context for one attempt: d bounds it (0 = no bound). The parent's
// deadline or cancellation still applies, whichever comes first.
func attemptContext(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, d)
}

// redactedHeaders returns the log text of h: sensitive values masked (see logredact.HeaderValue).
func redactedHeaders(h http.Header) map[string]string {
	return logredact.Headers(h)
}

// bodyLoggingEnabled reports whether request and response bodies may become log text: the
// http_enable_body_logging switch is on AND the Logger is a LevelController at Trace. Any other
// logger, or any other level, never gets a body string.
func (c *Client) bodyLoggingEnabled() bool {
	if !c.cfg.HttpBodyLogging || c.cfg.Logger == nil {
		return false
	}
	lc, ok := c.cfg.Logger.(LevelController)
	return ok && lc.Level() == LogLevelTrace
}
