// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

type mpPart struct {
	Name, File, CT string
	Data           []byte
}

type mpCapture struct {
	mu     sync.Mutex
	calls  int32
	bodies [][]byte
	cts    []string
	parts  []mpPart
}

func (m *mpCapture) handler(failFirst int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&m.calls, 1)
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.bodies = append(m.bodies, body)
		m.cts = append(m.cts, r.Header.Get("Content-Type"))
		m.mu.Unlock()
		if int(n) <= failFirst {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		m.mu.Lock()
		m.parts = nil
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			d, _ := io.ReadAll(p)
			m.parts = append(m.parts, mpPart{p.FormName(), p.FileName(), p.Header.Get("Content-Type"), d})
		}
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}
}

func mpDispatch(t *testing.T, m *mpCapture, failFirst int, req *accelbyte.Request, opts ...accelbyte.Option) error {
	t.Helper()
	srv := httptest.NewServer(m.handler(failFirst))
	t.Cleanup(srv.Close)
	opts = append([]accelbyte.Option{
		accelbyte.WithBaseURL(srv.URL),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{MaxAttempts: 3, BaseDelay: time.Millisecond}),
	}, opts...)
	c := accelbyte.NewClient(opts...)
	req.Method, req.Path, req.Auth = "POST", "/upload", accelbyte.AuthNone
	_, err := c.Dispatch(context.Background(), req)
	return err
}

func TestMultipart_SingleFileWithText(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 0, &accelbyte.Request{
		FormParams: map[string]string{"b": "two\nlines\r\n", "a": "one"},
		Files:      []accelbyte.FilePart{{FieldName: "file", FileName: "x.bin", ContentType: "image/png", Data: []byte{0, 1, 2, 255}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.cts[0], "multipart/form-data; boundary=") {
		t.Fatalf("content type %q", m.cts[0])
	}
	want := []mpPart{{"a", "", "", []byte("one")}, {"b", "", "", []byte("two\nlines\r\n")}, {"file", "x.bin", "image/png", []byte{0, 1, 2, 255}}}
	if len(m.parts) != 3 {
		t.Fatalf("parts %+v", m.parts)
	}
	for i, w := range want {
		g := m.parts[i]
		if g.Name != w.Name || g.File != w.File || g.CT != w.CT || !bytes.Equal(g.Data, w.Data) {
			t.Errorf("part %d: got %+v want %+v", i, g, w)
		}
	}
}

func TestMultipart_FourFiles(t *testing.T) {
	m := &mpCapture{}
	var files []accelbyte.FilePart
	for _, n := range []string{"f1", "f2", "f3", "f4"} {
		files = append(files, accelbyte.FilePart{FieldName: n, FileName: n + ".dat", ContentType: "application/x-test", Data: []byte(n + "-data")})
	}
	if err := mpDispatch(t, m, 0, &accelbyte.Request{FormParams: map[string]string{"k": "v"}, Files: files}); err != nil {
		t.Fatal(err)
	}
	if len(m.parts) != 5 || m.parts[0].Name != "k" {
		t.Fatalf("parts %+v", m.parts)
	}
	for i, n := range []string{"f1", "f2", "f3", "f4"} {
		p := m.parts[i+1]
		if p.Name != n || p.File != n+".dat" || string(p.Data) != n+"-data" {
			t.Errorf("part %d: %+v", i+1, p)
		}
	}
}

func TestMultipart_DefaultContentTypeAndFileName(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 0, &accelbyte.Request{Files: []accelbyte.FilePart{
		{FieldName: "a", FileName: "pic.png", Data: []byte("1")},
		{FieldName: "b", FileName: "noext", Data: []byte("2")},
		{FieldName: "c", Data: []byte("3")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if m.parts[0].CT != "image/png" {
		t.Errorf("png: %q", m.parts[0].CT)
	}
	if m.parts[1].CT != "application/octet-stream" {
		t.Errorf("fallback: %q", m.parts[1].CT)
	}
	if m.parts[2].File != "c" {
		t.Errorf("default filename: %q", m.parts[2].File)
	}
}

func TestMultipart_CallerContentTypeIgnored(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 0, &accelbyte.Request{
		Headers: map[string]string{"Content-Type": "application/json"},
		Files:   []accelbyte.FilePart{{FieldName: "f", Data: []byte("x")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(m.cts[0], "multipart/form-data; boundary=") || len(m.parts) != 1 {
		t.Fatalf("ct %q parts %+v", m.cts[0], m.parts)
	}
}

func TestMultipart_FileNameSanitized(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 0, &accelbyte.Request{Files: []accelbyte.FilePart{{FieldName: "f\"x", FileName: "a\"b\\c\r\nd.txt", Data: []byte("x")}}})
	if err != nil {
		t.Fatal(err)
	}
	body := string(m.bodies[0])
	if !strings.Contains(body, `name="f\"x"; filename="a\"b\\cd.txt"`) {
		t.Fatalf("header not escaped: %q", body)
	}
	// Part.FileName applies filepath.Base (strips at the backslash on Windows), so the file name is
	// asserted on the raw header above, not on the parsed value.
	if len(m.parts) != 1 || m.parts[0].Name != `f"x` || string(m.parts[0].Data) != "x" {
		t.Fatalf("parts %+v", m.parts)
	}
}

func TestMultipart_ReaderAndDataPrecedence(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 0, &accelbyte.Request{Files: []accelbyte.FilePart{
		{FieldName: "r", Reader: strings.NewReader("from-reader")},
		{FieldName: "d", Data: []byte("from-data"), Reader: strings.NewReader("ignored")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if string(m.parts[0].Data) != "from-reader" || string(m.parts[1].Data) != "from-data" {
		t.Fatalf("parts %+v", m.parts)
	}
}

type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestMultipart_ReaderFailureAndCap(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 0, &accelbyte.Request{Files: []accelbyte.FilePart{{FieldName: "r", Reader: failReader{}}}})
	var ae *accelbyte.Error
	if !errors.As(err, &ae) || ae.Kind != accelbyte.ErrorKindConfigError || ae.Source != accelbyte.ErrorSourceHTTP {
		t.Fatalf("reader failure: %v", err)
	}
	if n := atomic.LoadInt32(&m.calls); n != 0 {
		t.Fatalf("server saw %d requests", n)
	}

	err = mpDispatch(t, m, 0, &accelbyte.Request{Files: []accelbyte.FilePart{
		{FieldName: "a", Data: make([]byte, 6)},
		{FieldName: "b", Reader: bytes.NewReader(make([]byte, 6))},
	}}, accelbyte.WithMaxUploadBytes(10))
	if !errors.As(err, &ae) || ae.Kind != accelbyte.ErrorKindConfigError {
		t.Fatalf("cap: %v", err)
	}
	if n := atomic.LoadInt32(&m.calls); n != 0 {
		t.Fatalf("server saw %d requests", n)
	}
	// exactly at the cap passes
	if err := mpDispatch(t, m, 0, &accelbyte.Request{Files: []accelbyte.FilePart{{FieldName: "a", Data: make([]byte, 10)}}}, accelbyte.WithMaxUploadBytes(10)); err != nil {
		t.Fatalf("at cap: %v", err)
	}
}

func TestMultipart_RetryReplaysIdenticalBody(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 1, &accelbyte.Request{
		RetryNonIdempotent: true,
		FormParams:         map[string]string{"k": "v"},
		Files:              []accelbyte.FilePart{{FieldName: "f", Reader: strings.NewReader("payload"), FileName: "p.txt"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.bodies) != 2 {
		t.Fatalf("attempts: %d", len(m.bodies))
	}
	if !bytes.Equal(m.bodies[0], m.bodies[1]) || m.cts[0] != m.cts[1] {
		t.Fatal("retry body or content type differs")
	}
	if len(m.parts) != 2 || string(m.parts[1].Data) != "payload" {
		t.Fatalf("parts %+v", m.parts)
	}
}

func TestMultipart_BodyLogHasNoFileBytesOrTextValues(t *testing.T) {
	m := &mpCapture{}
	lg := newBodyLogCapture()
	err := mpDispatch(t, m, 0, &accelbyte.Request{
		FormParams: map[string]string{"password": "TEXT_SECRET_VALUE"},
		Files:      []accelbyte.FilePart{{FieldName: "f", FileName: "a.txt", Data: []byte("FILE_SECRET_BYTES")}},
	},
		accelbyte.WithLogger(lg),
		accelbyte.WithHttpLogging(true),
		accelbyte.WithHttpBodyLogging(true),
		accelbyte.WithLogLevel(accelbyte.LogLevelTrace),
	)
	if err != nil {
		t.Fatal(err)
	}
	out := lg.text()
	if strings.Contains(out, "FILE_SECRET_BYTES") || strings.Contains(out, "TEXT_SECRET_VALUE") {
		t.Fatalf("leak in log: %s", out)
	}
	if !strings.Contains(out, "[multipart/form-data: 2 parts, 17 bytes]") {
		t.Fatalf("placeholder missing: %s", out)
	}
}

func TestMultipart_ContentTypeCannotInjectPartHeaders(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 0, &accelbyte.Request{Files: []accelbyte.FilePart{
		{FieldName: "f", ContentType: "text/plain\r\nContent-Disposition: form-data; name=\"role\"", Data: []byte("x")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.parts) != 1 || m.parts[0].Name != "f" {
		t.Fatalf("injected part: %+v", m.parts)
	}
	if strings.ContainsAny(m.parts[0].CT, "\r\n") {
		t.Fatalf("content type kept a line break: %q", m.parts[0].CT)
	}
}

func TestMultipart_NegativeUploadCapUsesDefault(t *testing.T) {
	m := &mpCapture{}
	err := mpDispatch(t, m, 0, &accelbyte.Request{Files: []accelbyte.FilePart{{FieldName: "a", Data: []byte("abc")}}}, accelbyte.WithMaxUploadBytes(-1))
	if err != nil {
		t.Fatalf("negative cap should fall back to the default: %v", err)
	}
}
