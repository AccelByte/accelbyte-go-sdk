// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"context"
	"io"
	"net/http"
	"time"
)

// HttpClient is the transport interface. Implement it to use a custom HTTP client,
// add middleware, or inject a test double.
type HttpClient interface {
	Do(ctx context.Context, req *http.Request) (*http.Response, error)
}

// CredentialManager owns the full token lifecycle: storage, refresh, and delivery.
type CredentialManager interface {
	// GetToken returns a valid bearer token, refreshing automatically if needed.
	GetToken(ctx context.Context) (string, error)
	StoreToken(token *TokenData) error
	SetRefreshFunc(fn RefreshFunc)
	ClearToken() error
	// AddTokenListener registers fn under id; fn(nil) means the session was dropped.
	AddTokenListener(id string, fn func(*TokenData))
	RemoveTokenListener(id string)
}

// StoredRefreshTokenLoader is an optional interface a CredentialManager may implement: it reports the
// refresh token its TokenStorage holds (decoded; not expired). The IAM wrapper's
// LoginWithStoredRefreshToken needs it.
type StoredRefreshTokenLoader interface {
	// LoadStoredRefreshToken returns ok=false when nothing usable is stored.
	LoadStoredRefreshToken() (token string, ok bool)
}

// TokenHolder is an optional interface a CredentialManager may implement: HasToken reports
// whether any token is stored, expired or not, without refreshing it or touching storage.
type TokenHolder interface {
	HasToken() bool
}

// TokenRejectionHandler is an optional interface a CredentialManager may implement.
// Dispatch calls it once when a bearer request is answered with 401, then retries once.
type TokenRejectionHandler interface {
	// OnTokenRejected is called when the server answered 401 to `rejected`.
	// It forces a refresh only if the stored access token still equals `rejected`.
	OnTokenRejected(ctx context.Context, rejected string) error
}

// ConfigProvider owns SDK configuration and the active environment slot
// (Swappable-Interfaces §3). Getters are read-only; only the environment can change,
// and only through SetEnvironment. Dispatch and every service read configuration
// through the provider, so an injected provider (WithConfigProvider) is authoritative.
//
// After SetEnvironment the caller must call CredentialManager.ClearToken: tokens from
// the previous environment are not valid in the new one and the SDK does not clear them.
type ConfigProvider interface {
	BaseURL() string
	ClientID() string
	ClientSecret() string
	Namespace() string
	// PublisherNamespace falls back to Namespace when no publisher namespace is configured.
	PublisherNamespace() string
	RedirectURI() string
	// SDKVersion is the SDK version reported in metadata headers (default: Version).
	SDKVersion() string
	GameClientVersion() string
	// SetEnvironment switches the active slot and then notifies every listener.
	SetEnvironment(env Environment)
	GetEnvironment() Environment
	// AddConfigListener registers fn under id (replacing any listener with that id).
	AddConfigListener(id string, fn ConfigListener)
	RemoveConfigListener(id string)
}

// ConfigListener is called after the active environment changed. It runs with no
// provider lock held, so it may read the provider.
type ConfigListener func(p ConfigProvider)

// Logger is the structured logging interface. Implement it to forward to zap, slog, etc.
type Logger interface {
	Info(msg string, fields ...LogField)
	Debug(msg string, fields ...LogField)
	Warn(msg string, fields ...LogField)
	Error(msg string, fields ...LogField)
	Trace(msg string, fields ...LogField)
}

// Cache is a generic TTL key-value store. Get must unmarshal into dst (pointer).
type Cache interface {
	Get(ctx context.Context, key string, dst any) error
	Set(ctx context.Context, key string, val any, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

// SchedulerHandle is returned by Scheduler.ScheduleOnce and can cancel the pending call.
type SchedulerHandle interface {
	Cancel()
}

// Scheduler runs functions after a delay. Implement it to use a game engine timer.
type Scheduler interface {
	ScheduleOnce(delay time.Duration, fn func()) SchedulerHandle
	Cancel(handle SchedulerHandle)
}

// WebSocketConnection is a single long-lived WS connection.
// Reconnect logic and heartbeats are wrapper-layer concerns, not core.
//
// Contract for implementations:
//   - Connect's ctx governs the full connection lifetime; cancelling it closes
//     the connection. Call Close for a clean shutdown with a normal-closure frame.
//   - OnMessage, OnError, and OnClose should be registered before Connect.
//     Events delivered before a handler is registered may be silently discarded.
type WebSocketConnection interface {
	Connect(ctx context.Context, url string, headers http.Header) error
	Send(ctx context.Context, msg []byte) error
	Close(ctx context.Context) error
	OnMessage(fn func(msg []byte))
	OnError(fn func(err error))
	OnClose(fn func(code int, reason string))
}

// HttpRetry controls whether and when a failed HTTP request is retried.
type HttpRetry interface {
	ShouldRetry(attempt int, resp *http.Response, err error) bool
	Delay(attempt int) time.Duration
}

// AuthType controls how a Request authenticates itself.
type AuthType int

const (
	AuthNone   AuthType = iota // no Authorization header
	AuthBearer                 // Bearer token from CredentialManager.GetToken
	AuthBasic                  // Basic base64(ClientID:ClientSecret)
)

// Request is the input to Client.Dispatch. Generated service code constructs one
// per operation and passes it to the SDK — no http/ sub-package import needed.
type Request struct {
	Method           string
	Path             string            // path only, no host — Dispatch prepends BaseURL
	PathParams       map[string]string // {key} → value substitution in Path
	QueryParams      map[string]string
	QuerySliceParams map[string][]string
	Headers          map[string]string
	FormParams       map[string]string
	// JSONBody is sent as application/json. Ignored when Files is non-empty.
	JSONBody any
	// Files, when non-empty, makes Dispatch send multipart/form-data: FormParams entries become
	// text parts (sorted by key), followed by one file part per entry in slice order. Files wins
	// over JSONBody. The body is built once and replayed byte-identically on retries; a caller
	// Content-Type header is overridden so the boundary matches the body. The sum of all file
	// bytes is capped by Config.MaxUploadBytes.
	Files []FilePart
	Auth  AuthType
	// ExpectedCodes lists every HTTP status code this operation treats as success.
	// Dispatch returns an error for any code not in this list.
	// Nil or empty disables enforcement (manual / legacy callers).
	ExpectedCodes []int
	// RetryNonIdempotent opts this one request in to retrying PUT, DELETE, POST and PATCH. AGS gives no
	// idempotency guarantee for writes and has no idempotency key, so set it only when repeating the request
	// is safe. Dispatch enforces the gate for every retry policy: none retries a write without it.
	RetryNonIdempotent bool
}

// FilePart is one file in a multipart/form-data request. Data and Reader: exactly one is used;
// Data wins if both are set. A Reader is read fully once, before any attempt is sent.
type FilePart struct {
	FieldName   string
	FileName    string // empty defaults to FieldName
	ContentType string // empty: derived from the FileName extension, else application/octet-stream
	Data        []byte
	Reader      io.Reader
}

// Response is the result of Client.Dispatch.
type Response struct {
	StatusCode int
	Headers    http.Header
	Body       []byte // fully read and closed by Dispatch
	// Request and Duration describe the call that produced this response; Dispatch sets them
	// so NewHTTPError / NewParseError can fill the Error. Duration spans all attempts.
	Request  *RequestInfo
	Duration time.Duration
}

// Dispatcher executes an SDK Request and returns a Response.
// *Client implements this interface.
type Dispatcher interface {
	Dispatch(ctx context.Context, req *Request) (*Response, error)
}

// TokenStorage persists tokens. The default is the process-local in-memory store (nothing on disk).
type TokenStorage interface {
	Save(key string, token *TokenData) error
	Load(key string) (*TokenData, error)
	Delete(key string) error
}
