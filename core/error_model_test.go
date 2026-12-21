// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

type nilHttpClient struct{}

func (nilHttpClient) Do(context.Context, *http.Request) (*http.Response, error) { return nil, nil }

func errorModelClient(base string, opts ...accelbyte.Option) *accelbyte.Client {
	opts = append([]accelbyte.Option{
		accelbyte.WithBaseURL(base),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 2, BaseDelay: time.Millisecond}),
	}, opts...)
	return accelbyte.NewClient(opts...)
}

func dispatchErr(t *testing.T, c *accelbyte.Client, ctx context.Context, method string, expected []int) *accelbyte.Error {
	t.Helper()
	_, err := c.Dispatch(ctx, &accelbyte.Request{Method: method, Path: "/x", Auth: accelbyte.AuthNone, ExpectedCodes: expected})
	var ae *accelbyte.Error
	if !errors.As(err, &ae) {
		t.Fatalf("want *accelbyte.Error, got %T %v", err, err)
	}
	return ae
}

func TestErrorModel_Conformance(t *testing.T) {
	statusServer := func(code int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close() // nothing listens any more: connect failure

	type row struct {
		name      string
		method    string
		status    int
		kind      accelbyte.ErrorKind
		retryable bool
	}
	statusRows := []row{
		{"GET 500", "GET", 500, accelbyte.ErrorKindServerError, true},
		{"GET 502", "GET", 502, accelbyte.ErrorKindServerError, true},
		{"GET 503", "GET", 503, accelbyte.ErrorKindServerError, true},
		{"GET 504", "GET", 504, accelbyte.ErrorKindServerError, true},
		{"HEAD 503", "HEAD", 503, accelbyte.ErrorKindServerError, true},
		{"GET 501", "GET", 501, accelbyte.ErrorKindServerError, false},
		{"GET 505", "GET", 505, accelbyte.ErrorKindServerError, false},
		{"POST 503", "POST", 503, accelbyte.ErrorKindServerError, false},
		{"GET 429", "GET", 429, accelbyte.ErrorKindRateLimited, false},
		{"GET 401", "GET", 401, accelbyte.ErrorKindAuthError, false},
		{"GET 403", "GET", 403, accelbyte.ErrorKindAuthError, false},
		{"GET 400", "GET", 400, accelbyte.ErrorKindClientError, false},
		{"GET 404", "GET", 404, accelbyte.ErrorKindClientError, false},
		{"GET 409", "GET", 409, accelbyte.ErrorKindClientError, false},
		{"GET 302 unclassified", "GET", 302, accelbyte.ErrorKindUnknown, false},
	}
	for _, r := range statusRows {
		t.Run(r.name, func(t *testing.T) {
			srv := statusServer(r.status)
			defer srv.Close()
			ae := dispatchErr(t, errorModelClient(srv.URL), context.Background(), r.method, []int{200})
			if ae.Kind != r.kind || ae.IsRetryable() != r.retryable {
				t.Fatalf("got kind=%d retryable=%v, want kind=%d retryable=%v", ae.Kind, ae.IsRetryable(), r.kind, r.retryable)
			}
			if ae.HTTPStatus != r.status || ae.Response == nil || ae.Response.StatusCode != r.status {
				t.Fatalf("HTTPStatus=%d Response=%+v, want %d", ae.HTTPStatus, ae.Response, r.status)
			}
			// A fast local call can measure 0 on coarse clocks (Windows); only negative is wrong.
			if ae.Duration < 0 {
				t.Fatalf("Duration = %v, want >= 0", ae.Duration)
			}
			if ae.Request == nil || ae.Request.Method != r.method {
				t.Fatalf("Request = %+v, want method %s", ae.Request, r.method)
			}
		})
	}

	t.Run("body filled", func(t *testing.T) {
		const body = `{"errorCode":20002,"errorMessage":"bad"}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(body))
		}))
		defer srv.Close()
		ae := dispatchErr(t, errorModelClient(srv.URL), context.Background(), "GET", []int{200})
		if string(ae.Response.Body) != body {
			t.Fatalf("Response.Body = %q", ae.Response.Body)
		}
	})

	for _, m := range []struct {
		method    string
		retryable bool
	}{{"GET", true}, {"POST", false}} {
		t.Run(m.method+" timeout", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			ae := dispatchErr(t, errorModelClient(slow.URL), ctx, m.method, []int{200})
			if ae.Kind != accelbyte.ErrorKindTimeout || ae.IsRetryable() != m.retryable {
				t.Fatalf("got kind=%d retryable=%v", ae.Kind, ae.IsRetryable())
			}
		})
	}

	for _, m := range []string{"GET", "HEAD"} {
		t.Run(m+" connect failure", func(t *testing.T) {
			ae := dispatchErr(t, errorModelClient(deadURL), context.Background(), m, []int{200})
			if ae.Kind != accelbyte.ErrorKindNetworkUnreachable || !ae.IsRetryable() {
				t.Fatalf("got kind=%d retryable=%v", ae.Kind, ae.IsRetryable())
			}
		})
	}

	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(50 * time.Millisecond); cancel() }()
		ae := dispatchErr(t, errorModelClient(slow.URL), ctx, "GET", []int{200})
		if ae.Kind != accelbyte.ErrorKindCancelled || ae.IsRetryable() {
			t.Fatalf("got kind=%d retryable=%v", ae.Kind, ae.IsRetryable())
		}
	})

	t.Run("unparsable body on 200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not json")) }))
		defer srv.Close()
		resp, err := errorModelClient(srv.URL).Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/x", Auth: accelbyte.AuthNone, ExpectedCodes: []int{200}})
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		jerr := json.Unmarshal(resp.Body, &v)
		if jerr == nil {
			t.Fatal("body unexpectedly parsed")
		}
		ae := accelbyte.NewParseError(resp, jerr) // what generated code returns on decode failure
		if ae.Kind != accelbyte.ErrorKindParseError || ae.IsRetryable() || ae.HTTPStatus != 200 || ae.Request == nil {
			t.Fatalf("got %+v", ae)
		}
	})

	for _, base := range []string{"://bad", "http://[::1", "ftp://example.com", ""} {
		t.Run("invalid base URL "+base, func(t *testing.T) {
			ae := dispatchErr(t, errorModelClient(base), context.Background(), "GET", []int{200})
			if ae.Kind != accelbyte.ErrorKindConfigError || ae.IsRetryable() {
				t.Fatalf("got kind=%d retryable=%v msg=%q", ae.Kind, ae.IsRetryable(), ae.Message)
			}
		})
	}

	t.Run("unclassified nil response", func(t *testing.T) {
		c := errorModelClient("http://127.0.0.1:1", accelbyte.WithHttpClient(nilHttpClient{}))
		ae := dispatchErr(t, c, context.Background(), "GET", []int{200})
		if ae.Kind != accelbyte.ErrorKindUnknown || ae.IsRetryable() {
			t.Fatalf("got kind=%d retryable=%v", ae.Kind, ae.IsRetryable())
		}
	})
}

func TestErrorModel_AGSCodeAndMessage(t *testing.T) {
	rows := []struct {
		name, body, code, msg string
	}{
		{"errorCode number", `{"errorCode":20013,"errorMessage":"insufficient permission"}`, "20013", "insufficient permission"},
		{"errorCode string", `{"errorCode":"20013","errorMessage":"m"}`, "20013", "m"},
		{"numericErrorCode fallback", `{"numericErrorCode":30001,"errorMessage":"m"}`, "30001", "m"},
		{"errorCode wins", `{"errorCode":"E1","numericErrorCode":2,"errorMessage":"m"}`, "E1", "m"},
		{"absent code", `{"errorMessage":"only message"}`, "", "only message"},
		{"empty body", ``, "", "HTTP 418"},
		{"non-JSON body", `teapot`, "", "HTTP 418"},
		{"JSON without message", `{"errorCode":1}`, "1", "HTTP 418"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(418)
				_, _ = w.Write([]byte(r.body))
			}))
			defer srv.Close()
			ae := dispatchErr(t, errorModelClient(srv.URL), context.Background(), "GET", []int{200})
			if ae.AGSCode != r.code || ae.Message != r.msg {
				t.Fatalf("AGSCode=%q Message=%q, want %q %q", ae.AGSCode, ae.Message, r.code, r.msg)
			}
		})
	}
}

func TestErrorModel_IsRetryableNoRequest(t *testing.T) {
	if (&accelbyte.Error{Kind: accelbyte.ErrorKindTimeout}).IsRetryable() {
		t.Fatal("error without request must not be retryable")
	}
}
