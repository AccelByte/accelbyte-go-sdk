// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// bodyLogCapture is a Logger that is a LevelController and records every call it receives,
// including entries a real logger would filter out: the SDK must not produce body text below
// Trace, so anything recorded is a leak.
type bodyLogCapture struct {
	mu    sync.Mutex
	level accelbyte.LogLevel
	lines []string
}

func newBodyLogCapture() *bodyLogCapture { return &bodyLogCapture{level: accelbyte.LogLevelTrace} }

func (c *bodyLogCapture) record(level, msg string, fields []accelbyte.LogField) {
	var b strings.Builder
	b.WriteString(level + " " + msg)
	for _, f := range fields {
		fmt.Fprintf(&b, " %s=%v", f.Key, f.Value)
	}
	c.mu.Lock()
	c.lines = append(c.lines, b.String())
	c.mu.Unlock()
}

func (c *bodyLogCapture) Info(m string, f ...accelbyte.LogField)  { c.record("INFO", m, f) }
func (c *bodyLogCapture) Debug(m string, f ...accelbyte.LogField) { c.record("DEBUG", m, f) }
func (c *bodyLogCapture) Warn(m string, f ...accelbyte.LogField)  { c.record("WARN", m, f) }
func (c *bodyLogCapture) Error(m string, f ...accelbyte.LogField) { c.record("ERROR", m, f) }
func (c *bodyLogCapture) Trace(m string, f ...accelbyte.LogField) { c.record("TRACE", m, f) }

func (c *bodyLogCapture) SetLevel(l accelbyte.LogLevel) {
	c.mu.Lock()
	c.level = l
	c.mu.Unlock()
}

func (c *bodyLogCapture) Level() accelbyte.LogLevel {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.level
}

// text returns everything recorded, one call per line.
func (c *bodyLogCapture) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, "\n")
}

// bodyLogStub is the transport under the real Dispatch path. It records the request body it was
// given and answers with a fixed response.
type bodyLogStub struct {
	respCT   string
	respBody string
	gotReqs  []string // request bodies in arrival order
}

func (s *bodyLogStub) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	if req.Body != nil && req.Body != http.NoBody {
		b, _ := io.ReadAll(req.Body)
		s.gotReqs = append(s.gotReqs, string(b))
		_ = req.Body.Close()
	}
	h := http.Header{}
	h.Set("Content-Type", s.respCT)
	h.Set("Set-Cookie", "session=MARK_RESP_COOKIE_END")
	return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(s.respBody)), Request: req}, nil
}

func marker(name string) string { return "MARK_" + name + "_END" }

// sensitiveBodyKeys are every built-in masked key (camel and snake variants), each carrying its
// own marker at top level, nested and inside an array. Consumer keys are tested separately.
var sensitiveBodyKeys = []string{
	"password", "newPassword", "clientSecret", "client_secret", "accessToken", "access_token",
	"refreshToken", "idToken", "token", "code", "codeVerifier", "code_verifier", "secret",
	"apiKey", "privateKey", "otp", "mfaCode", "email", "emailAddress", "phoneNumber",
	"dateOfBirth", "birthDate", "address", "userName", "displayName", "uniqueDisplayName",
	"ip", "ipAddress", "deviceId",
	"ticket", "loginQueueTicket", "login_queue_ticket", "linkingToken", "linking_token", "mfaToken", "mfa_token",
}

func sensitiveJSONBody() map[string]any {
	body := map[string]any{"name": "visible"}
	for _, k := range sensitiveBodyKeys {
		body[k] = marker("J_" + k)
	}
	body["nested"] = map[string]any{"password": marker("NESTED_password")}
	body["list"] = []any{map[string]any{"email": marker("ARRAY_email")}, "plain"}
	return body
}

// newBodyLogClient builds a client on the stub with body logging as requested.
func newBodyLogClient(t *testing.T, stub *bodyLogStub, lg *bodyLogCapture, bodyOn bool, level accelbyte.LogLevel, extra ...accelbyte.Option) *accelbyte.Client {
	t.Helper()
	opts := []accelbyte.Option{
		accelbyte.WithBaseURL("https://x.example"),
		accelbyte.WithClientID("client-id"),
		accelbyte.WithHttpClient(stub),
		accelbyte.WithLogger(lg),
		accelbyte.WithHttpLogging(true),
		accelbyte.WithHttpBodyLogging(bodyOn),
		accelbyte.WithLogLevel(level),
	}
	return accelbyte.NewClient(append(opts, extra...)...)
}

// TestBodyLogConformanceNoMarkerInLog sends a request and a response that carry every header,
// query parameter and body key of the Settings-Spec with a marker value, with body logging on and
// Trace, and asserts that no marker reaches the Logger.
func TestBodyLogConformanceNoMarkerInLog(t *testing.T) {
	stub := &bodyLogStub{
		respCT:   "application/json",
		respBody: `{"accessToken":"MARK_RESP_ACCESS_END","password":"MARK_RESP_PW_END","name":"visible"}`,
	}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, true, accelbyte.LogLevelTrace)

	// JSON request: headers, query, JSON body with every key.
	query := map[string]string{}
	for _, q := range []string{"access_token", "refresh_token", "id_token", "token", "code", "code_verifier", "client_secret", "password", "api_key", "signature"} {
		query[q] = marker("Q_" + q)
	}
	_, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodPost,
		Path:   "/v1/things/x#MARK_FRAGMENT_END",
		Auth:   accelbyte.AuthNone,
		Headers: map[string]string{
			"Authorization":       "Bearer " + marker("AUTH"),
			"Proxy-Authorization": marker("PROXY_AUTH"),
			"Cookie":              "sid=" + marker("COOKIE"),
			"X-Api-Key":           marker("API_KEY"),
			"X-Auth-Token":        marker("AUTH_TOKEN"),
		},
		QueryParams:   query,
		JSONBody:      sensitiveJSONBody(),
		ExpectedCodes: []int{http.StatusOK},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Form request: every form key carries a marker.
	form := map[string]string{}
	for _, k := range []string{"password", "client_secret", "refresh_token", "code_verifier", "code", "token", "id_token", "access_token", "api_key", "email", "phone_number", "device_id"} {
		form[k] = marker("F_" + k)
	}
	_, err = c.Dispatch(context.Background(), &accelbyte.Request{
		Method:     http.MethodPost,
		Path:       "/v1/forms/y",
		Auth:       accelbyte.AuthNone,
		FormParams: form,
	})
	if err != nil {
		t.Fatal(err)
	}

	// The markers really travelled: a stub that never saw them would make the check vacuous.
	if len(stub.gotReqs) != 2 {
		t.Fatalf("stub saw %d request bodies, want 2", len(stub.gotReqs))
	}
	if !strings.Contains(stub.gotReqs[0], marker("J_password")) || !strings.Contains(stub.gotReqs[1], marker("F_client_secret")) {
		t.Fatalf("stub did not receive the markers; bodies = %q", stub.gotReqs)
	}

	logs := lg.text()
	if !strings.Contains(logs, "HTTP Request body") || !strings.Contains(logs, "HTTP Response body") {
		t.Fatalf("body logging did not run; log:\n%s", logs)
	}
	if strings.Contains(logs, "MARK_") {
		t.Fatalf("a marker reached the logger:\n%s", logs)
	}
	if !strings.Contains(logs, `"password":"***"`) {
		t.Fatalf("masked body value not shown as ***:\n%s", logs)
	}
	if !strings.Contains(logs, "Bearer ***") || !strings.Contains(logs, "access_token=***") {
		t.Fatalf("header or query redaction missing:\n%s", logs)
	}
}

func TestBodyLoggedRedactedWhenOnAndTrace(t *testing.T) {
	stub := &bodyLogStub{respCT: "application/json", respBody: `{}`}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, true, accelbyte.LogLevelTrace)
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodPost, Path: "/v1/things", Auth: accelbyte.AuthNone,
		JSONBody: map[string]any{"name": "visible", "password": "SECRET"},
	}); err != nil {
		t.Fatal(err)
	}
	logs := lg.text()
	if !strings.Contains(logs, `"name":"visible"`) || !strings.Contains(logs, `"password":"***"`) {
		t.Fatalf("expected redacted body in log:\n%s", logs)
	}
	if strings.Contains(logs, "SECRET") {
		t.Fatalf("secret leaked:\n%s", logs)
	}
}

func TestBodyNotLoggedWhenBodyLoggingOff(t *testing.T) {
	stub := &bodyLogStub{respCT: "application/json", respBody: `{"name":"visible"}`}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, false, accelbyte.LogLevelTrace)
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodPost, Path: "/v1/things", Auth: accelbyte.AuthNone,
		JSONBody: map[string]any{"name": "visible"},
	}); err != nil {
		t.Fatal(err)
	}
	logs := lg.text()
	if strings.Contains(logs, "body") || strings.Contains(logs, "visible") {
		t.Fatalf("body text logged with body logging off:\n%s", logs)
	}
	if !strings.Contains(logs, "HTTP Request") {
		t.Fatal("request line missing: header/URL logging should still run")
	}
}

func TestNoBodyTextAboveTrace(t *testing.T) {
	stub := &bodyLogStub{respCT: "application/json", respBody: `{"name":"visible"}`}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, true, accelbyte.LogLevelDebug)
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodPost, Path: "/v1/things", Auth: accelbyte.AuthNone,
		JSONBody: map[string]any{"name": "visible"},
	}); err != nil {
		t.Fatal(err)
	}
	logs := lg.text()
	if strings.Contains(logs, "body") || strings.Contains(logs, "visible") {
		t.Fatalf("body text logged above Trace:\n%s", logs)
	}
}

func TestNoBodyTextWhenLoggerIsNotALevelController(t *testing.T) {
	stub := &bodyLogStub{respCT: "application/json", respBody: `{"name":"visible"}`}
	lg := &plainCapture{}
	c := accelbyte.NewClient(
		accelbyte.WithBaseURL("https://x.example"),
		accelbyte.WithClientID("client-id"),
		accelbyte.WithHttpClient(stub),
		accelbyte.WithLogger(lg),
		accelbyte.WithHttpLogging(true),
		accelbyte.WithHttpBodyLogging(true),
	)
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodPost, Path: "/v1/things", Auth: accelbyte.AuthNone,
		JSONBody: map[string]any{"name": "visible"},
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lg.text(), "visible") {
		t.Fatalf("body text logged by a logger without a level: %s", lg.text())
	}
}

// plainCapture is a Logger without LevelController: body logging must stay off for it, because
// the SDK cannot tell which level it is at.
type plainCapture struct {
	mu    sync.Mutex
	lines []string
}

func (p *plainCapture) rec(s string) {
	p.mu.Lock()
	p.lines = append(p.lines, s)
	p.mu.Unlock()
}

func (p *plainCapture) Info(m string, f ...accelbyte.LogField)  { p.rec(fmt.Sprint(m, f)) }
func (p *plainCapture) Debug(m string, f ...accelbyte.LogField) { p.rec(fmt.Sprint(m, f)) }
func (p *plainCapture) Warn(m string, f ...accelbyte.LogField)  { p.rec(fmt.Sprint(m, f)) }
func (p *plainCapture) Error(m string, f ...accelbyte.LogField) { p.rec(fmt.Sprint(m, f)) }
func (p *plainCapture) Trace(m string, f ...accelbyte.LogField) { p.rec(fmt.Sprint(m, f)) }

func (p *plainCapture) text() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.lines, "\n")
}

func TestNonJSONContentTypeLoggedAsByteCount(t *testing.T) {
	stub := &bodyLogStub{respCT: "application/json", respBody: `{}`}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, true, accelbyte.LogLevelTrace)
	payload := map[string]any{"name": "visible"}
	data, _ := json.Marshal(payload)
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodPut, Path: "/v1/blob", Auth: accelbyte.AuthNone,
		Headers:  map[string]string{"Content-Type": "image/png"},
		JSONBody: payload,
	}); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("<%d bytes, image/png>", len(data))
	logs := lg.text()
	if !strings.Contains(logs, want) || strings.Contains(logs, "visible") {
		t.Fatalf("want %q and no body text:\n%s", want, logs)
	}
}

func TestOAuthPathLogsByteCountOnly(t *testing.T) {
	stub := &bodyLogStub{respCT: "application/json", respBody: `{"access_token":"visible"}`}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, true, accelbyte.LogLevelTrace)
	payload := map[string]any{"name": "visible"}
	data, _ := json.Marshal(payload)
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodPost, Path: "/iam/v3/oauth/token", Auth: accelbyte.AuthNone,
		JSONBody: payload,
	}); err != nil {
		t.Fatal(err)
	}
	logs := lg.text()
	if !strings.Contains(logs, fmt.Sprintf("<%d bytes>", len(data))) {
		t.Fatalf("oauth request should log byte count only:\n%s", logs)
	}
	if strings.Contains(logs, "visible") {
		t.Fatalf("oauth body content logged:\n%s", logs)
	}
}

func TestBodyLogCappedAt4096(t *testing.T) {
	long := strings.Repeat("x", 10000)
	stub := &bodyLogStub{respCT: "application/json", respBody: `{"blob":"` + long + `"}`}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, true, accelbyte.LogLevelTrace)
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodGet, Path: "/v1/blob", Auth: accelbyte.AuthNone,
	}); err != nil {
		t.Fatal(err)
	}
	logs := lg.text()
	if !strings.Contains(logs, "...(truncated, ") {
		t.Fatalf("expected truncation marker:\n%.300s", logs)
	}
	if strings.Contains(logs, strings.Repeat("x", 4097)) {
		t.Fatal("more than 4096 body bytes logged")
	}
}

func TestUnparsableJSONResponseLogsByteCountOnly(t *testing.T) {
	bad := `{"password":"MARK_BAD_END",`
	stub := &bodyLogStub{respCT: "application/json", respBody: bad}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, true, accelbyte.LogLevelTrace)
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodGet, Path: "/v1/bad", Auth: accelbyte.AuthNone,
	}); err != nil {
		t.Fatal(err)
	}
	logs := lg.text()
	if !strings.Contains(logs, fmt.Sprintf("<%d bytes, unparsed>", len(bad))) {
		t.Fatalf("want unparsed byte count:\n%s", logs)
	}
	if strings.Contains(logs, "MARK_") {
		t.Fatalf("unparsable body leaked raw:\n%s", logs)
	}
}

func TestLogRedactKeysMaskedInBody(t *testing.T) {
	stub := &bodyLogStub{respCT: "application/json", respBody: `{}`}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, true, accelbyte.LogLevelTrace, accelbyte.WithLogRedactKeys("favouriteColour"))
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodPost, Path: "/v1/things", Auth: accelbyte.AuthNone,
		JSONBody: map[string]any{"favourite_colour": "MARK_COLOUR_END", "name": "visible"},
	}); err != nil {
		t.Fatal(err)
	}
	logs := lg.text()
	if strings.Contains(logs, "MARK_COLOUR") {
		t.Fatalf("log_redact_keys value leaked:\n%s", logs)
	}
	if !strings.Contains(logs, `"name":"visible"`) {
		t.Fatalf("non-sensitive key lost:\n%s", logs)
	}
}

func TestBodyLogRedactsErrorURL(t *testing.T) {
	stub := &bodyLogStub{respCT: "application/json", respBody: `{}`}
	lg := newBodyLogCapture()
	c := newBodyLogClient(t, stub, lg, false, accelbyte.LogLevelDebug)
	// The request URL line (Debug) must carry the redacted query, never the token.
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{
		Method: http.MethodGet, Path: "/v1/q", Auth: accelbyte.AuthNone,
		QueryParams: map[string]string{"access_token": "MARK_URL_TOKEN_END"},
	}); err != nil {
		t.Fatal(err)
	}
	logs := lg.text()
	if strings.Contains(logs, "MARK_URL_TOKEN") || !strings.Contains(logs, "access_token=***") {
		t.Fatalf("URL query secret logged:\n%s", logs)
	}
}
