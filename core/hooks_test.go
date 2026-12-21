// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

type recordingHTTP struct {
	mu   sync.Mutex
	seen []*http.Request
}

func (r *recordingHTTP) Do(_ context.Context, req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.seen = append(r.seen, req)
	r.mu.Unlock()
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
}

type recordingLogger struct {
	accelbyte.Logger
	debugs []string
}

func (l *recordingLogger) Debug(msg string, _ ...accelbyte.LogField) {
	l.debugs = append(l.debugs, msg)
}

func newHookClient(t *testing.T, hc *recordingHTTP, opts ...accelbyte.Option) *accelbyte.Client {
	t.Helper()
	base := []accelbyte.Option{
		accelbyte.WithBaseURL("https://x.io"),
		accelbyte.WithClientID("id"),
		accelbyte.WithClientSecret("secret"),
		accelbyte.WithHttpClient(hc),
	}
	return accelbyte.NewClient(append(base, opts...)...)
}

func TestPreAndPostSendHooksRunOnEveryRequest(t *testing.T) {
	hc := &recordingHTTP{}
	var order []string
	c := newHookClient(t, hc,
		accelbyte.WithPreSendHook(func(req *http.Request) { order = append(order, "pre1"); req.Header.Set("X-Hook", "1") }),
		accelbyte.WithPreSendHook(func(*http.Request) { panic("faulty hook") }),
		accelbyte.WithPreSendHook(func(req *http.Request) { order = append(order, "pre2"); req.Header.Add("X-Hook", "2") }),
		accelbyte.WithPostSendHook(func(req *http.Request, resp *http.Response) {
			order = append(order, "post")
			resp.StatusCode = 201
		}),
	)

	resp, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/a"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 201 {
		t.Errorf("post-send hook must be able to replace the status, got %d", resp.StatusCode)
	}
	if got := hc.seen[0].Header.Values("X-Hook"); len(got) != 2 || got[0] != "1" || got[1] != "2" {
		t.Errorf("X-Hook = %v, want [1 2] (the faulty hook is skipped)", got)
	}
	if strings.Join(order, ",") != "pre1,pre2,post" {
		t.Errorf("hook order = %v", order)
	}
}

func TestLogSquelchSuppressesLoggingAndIsNeverSent(t *testing.T) {
	hc := &recordingHTTP{}
	logger := &recordingLogger{}
	c := newHookClient(t, hc, accelbyte.WithLogger(logger), accelbyte.WithHttpLogging(true))

	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/noisy",
		Headers: map[string]string{accelbyte.LogSquelchHeader: "true"}}); err != nil {
		t.Fatal(err)
	}
	if len(logger.debugs) != 0 {
		t.Errorf("squelched request was logged: %v", logger.debugs)
	}
	if _, ok := hc.seen[0].Header["X-Ab-Logsquelch"]; ok {
		t.Error("the squelch header must never be sent")
	}

	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/normal"}); err != nil {
		t.Fatal(err)
	}
	if len(logger.debugs) != 2 {
		t.Errorf("a normal request logs a request and a response line, got %v", logger.debugs)
	}

	logger.debugs = nil
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/x",
		Headers: map[string]string{accelbyte.LogSquelchHeader: "false"}}); err != nil {
		t.Fatal(err)
	}
	if len(logger.debugs) != 2 {
		t.Errorf("LogSquelch=false keeps logging, got %v", logger.debugs)
	}
	if _, ok := hc.seen[2].Header["X-Ab-Logsquelch"]; ok {
		t.Error("the squelch header must be stripped even when it is false")
	}
}
