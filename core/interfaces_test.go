// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// Compile-time checks: these anonymous structs must satisfy each interface.
// If an interface changes, this file fails to compile — that is intentional.

type stubHttpClient struct{}

func (s *stubHttpClient) Do(_ context.Context, _ *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200}, nil
}

type stubCredentialManager struct{}

func (s *stubCredentialManager) GetToken(_ context.Context) (string, error) { return "tok", nil }
func (s *stubCredentialManager) StoreToken(_ *accelbyte.TokenData) error     { return nil }
func (s *stubCredentialManager) SetRefreshFunc(_ accelbyte.RefreshFunc) {}
func (s *stubCredentialManager) AddTokenListener(_ string, _ func(*accelbyte.TokenData)) {}
func (s *stubCredentialManager) RemoveTokenListener(_ string) {}
func (s *stubCredentialManager) ClearToken() error                            { return nil }

type stubLogger struct{}

func (s *stubLogger) Info(_ string, _ ...accelbyte.LogField)  {}
func (s *stubLogger) Debug(_ string, _ ...accelbyte.LogField) {}
func (s *stubLogger) Warn(_ string, _ ...accelbyte.LogField)  {}
func (s *stubLogger) Error(_ string, _ ...accelbyte.LogField) {}
func (s *stubLogger) Trace(_ string, _ ...accelbyte.LogField) {}

type stubCache struct{}

func (s *stubCache) Get(_ context.Context, _ string, _ any) error                        { return nil }
func (s *stubCache) Set(_ context.Context, _ string, _ any, _ time.Duration) error       { return nil }
func (s *stubCache) Delete(_ context.Context, _ string) error                            { return nil }

type stubSchedulerHandle struct{}

func (s *stubSchedulerHandle) Cancel() {}

type stubScheduler struct{}

func (s *stubScheduler) ScheduleOnce(_ time.Duration, _ func()) accelbyte.SchedulerHandle {
	return &stubSchedulerHandle{}
}
func (s *stubScheduler) Cancel(_ accelbyte.SchedulerHandle) {}

type stubWsConn struct{}

func (s *stubWsConn) Connect(_ context.Context, _ string, _ http.Header) error { return nil }
func (s *stubWsConn) Send(_ context.Context, _ []byte) error                   { return nil }
func (s *stubWsConn) Close(_ context.Context) error                            { return nil }
func (s *stubWsConn) OnMessage(_ func([]byte))                                 {}
func (s *stubWsConn) OnError(_ func(error))                                    {}
func (s *stubWsConn) OnClose(_ func(int, string))                              {}

type stubHttpRetry struct{}

func (s *stubHttpRetry) ShouldRetry(_ int, _ *http.Response, _ error) bool { return false }
func (s *stubHttpRetry) Delay(_ int) time.Duration                         { return 0 }

type stubTokenStorage struct{}

func (s *stubTokenStorage) Save(_ string, _ *accelbyte.TokenData) error { return nil }
func (s *stubTokenStorage) Load(_ string) (*accelbyte.TokenData, error) { return nil, nil }
func (s *stubTokenStorage) Delete(_ string) error                       { return nil }

// Verify interface satisfaction at compile time.
var (
	_ accelbyte.HttpClient           = (*stubHttpClient)(nil)
	_ accelbyte.CredentialManager    = (*stubCredentialManager)(nil)
	_ accelbyte.Logger               = (*stubLogger)(nil)
	_ accelbyte.Cache                = (*stubCache)(nil)
	_ accelbyte.Scheduler            = (*stubScheduler)(nil)
	_ accelbyte.SchedulerHandle      = (*stubSchedulerHandle)(nil)
	_ accelbyte.WebSocketConnection  = (*stubWsConn)(nil)
	_ accelbyte.HttpRetry            = (*stubHttpRetry)(nil)
	_ accelbyte.TokenStorage         = (*stubTokenStorage)(nil)
)

func TestErrorImplementsError(t *testing.T) {
	e := &accelbyte.Error{Message: "test error", Kind: accelbyte.ErrorKindTimeout}
	if e.Error() != "test error" {
		t.Fatalf("expected 'test error', got %q", e.Error())
	}
}

func TestErrorUnwrap(t *testing.T) {
	cause := &accelbyte.Error{Message: "cause"}
	wrapped := &accelbyte.Error{Message: "outer", Cause: cause}
	if wrapped.Unwrap() != cause {
		t.Fatal("Unwrap should return Cause")
	}
}
