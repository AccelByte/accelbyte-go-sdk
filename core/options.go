// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import "time"

// Config holds all SDK configuration including swappable executors.
// All executor fields are optional — NewClient fills in defaults.
type Config struct {
	BaseURL      string
	ClientID     string
	ClientSecret string
	Namespace    string
	AppName      string

	PublisherNamespace string // falls back to Namespace
	RedirectURI        string
	SDKVersion         string // default: Version
	GameClientVersion  string
	// Environment is the active slot of the default config view (default: EnvironmentDefault).
	// Environments holds per-slot overrides merged onto the field values above.
	Environment  Environment
	Environments map[Environment]EnvironmentSettings
	// ServiceURLs are the per-service URL overrides (Settings-Spec "service_urls"): a service key
	// such as "iam" maps to the URL that replaces <BaseURL>/<service>. See ResolveServiceURL.
	ServiceURLs map[string]string

	HttpClient       HttpClient
	CredentialManager CredentialManager
	Logger            Logger
	Cache             Cache
	Scheduler         Scheduler
	HttpRetry         HttpRetry
	ConfigProvider    ConfigProvider
	// TokenStorage backs the default CredentialManager (restored on start, saved on every
	// token change). Ignored when CredentialManager is injected. Default: in-memory storage
	// (process-local, nothing written to disk).
	TokenStorage TokenStorage

	// DeviceID supplies the device-bound cipher key id (default: DefaultDeviceIdProvider, keyed
	// by the publisher namespace).
	DeviceID DeviceIdProvider
	// ServerTime is the server-corrected clock (default: DefaultServerTimeClock, which
	// syncs after every token grant). Use NoOpServerTimeClock to opt out.
	ServerTime ServerTimeClock
	// CacheManager is the spec byte cache (default: NoOpCacheManager). Cache is the typed cache.
	CacheManager CacheManager

	// PreSendHooks and PostSendHooks run on every HTTP attempt (see PreSendHook, PostSendHook).
	PreSendHooks  []PreSendHook
	PostSendHooks []PostSendHook
	// LogHTTP turns on request/response logging through Logger (default: off). A request with the
	// LogSquelchHeader is never logged.
	LogHTTP bool
	// HttpBodyLogging (http_enable_body_logging / log_http_body) adds redacted request and response
	// bodies at Trace, and only when the Logger is a LevelController whose level is Trace.
	HttpBodyLogging bool
	// LogRedactKeys are extra body keys masked in logged bodies, added to the built-in list
	// (log_redact_keys). The built-in list cannot be removed.
	LogRedactKeys []string

	// RetrySettings overrides the default retry policy's knobs (ignored when HttpRetry is
	// injected). nil = the spec defaults: 3 retries, 1s base, 30s cap, +/-25% jitter.
	RetrySettings *RetrySettings
	// TokenRefresh tunes the default CredentialManager's refresh (ignored when one is injected).
	// nil = the spec defaults.
	TokenRefresh *TokenRefreshSettings
	// WebSocket holds the connection tuning read by the managed WebSocket wrappers through
	// Client.WebSocketSettings. nil = each wrapper's own defaults.
	WebSocket *WebSocketSettings
	// HttpTimeout bounds one Dispatch call including its retries (0 = no bound beyond the
	// caller's context). HttpConnectTimeout bounds the TCP connect of the default HttpClient
	// (0 = the net/http default). Neither applies to an injected HttpClient's own transport.
	HttpTimeout        time.Duration
	HttpConnectTimeout time.Duration
	// LogLevel, when set, is applied to the Logger if it implements LevelController.
	LogLevel *LogLevel
	// EnableCache installs an InMemoryCacheManager when no CacheManager is injected.
	EnableCache bool

	// MaxResponseBodyBytes caps the response body Dispatch reads into memory.
	// Responses exceeding the cap return ErrorKindServerError.
	// Default: defaultMaxResponseBodyBytes (64 MiB). Zero or a negative value means use the default.
	MaxResponseBodyBytes int64

	// MaxUploadBytes caps the sum of all file part bytes of one multipart Dispatch request
	// (Request.Files). Larger uploads fail with ErrorKindConfigError before any network call.
	// Default: defaultMaxUploadBytes (64 MiB). Zero or a negative value means use the default.
	MaxUploadBytes int64

	// FlightID is the initial x-flight-id value; NewClient generates a UUID v4 when empty.
	FlightID string
	// TraceIDEnabled switches the X-Amzn-Trace-Id header; nil = enabled (default).
	TraceIDEnabled *bool
	// TraceIDVersion is the version in "Root=<version>-..." (default "1").
	TraceIDVersion string
}

// Option is a functional option applied to Config in NewClient.
type Option func(*Config)

func WithBaseURL(url string) Option    { return func(c *Config) { c.BaseURL = url } }
func WithClientID(id string) Option    { return func(c *Config) { c.ClientID = id } }
func WithClientSecret(s string) Option { return func(c *Config) { c.ClientSecret = s } }
func WithNamespace(ns string) Option   { return func(c *Config) { c.Namespace = ns } }
func WithHttpClient(hc HttpClient) Option {
	return func(c *Config) { c.HttpClient = hc }
}
func WithCredentialManager(cm CredentialManager) Option {
	return func(c *Config) { c.CredentialManager = cm }
}
func WithLogger(l Logger) Option       { return func(c *Config) { c.Logger = l } }

// WithPreSendHook adds a hook that runs just before every HTTP attempt.
func WithPreSendHook(h PreSendHook) Option {
	return func(c *Config) { c.PreSendHooks = append(c.PreSendHooks, h) }
}

// WithPostSendHook adds a hook that runs right after every HTTP response.
func WithPostSendHook(h PostSendHook) Option {
	return func(c *Config) { c.PostSendHooks = append(c.PostSendHooks, h) }
}

// WithHttpLogging turns request/response logging through the Logger on or off (default: off).
func WithHttpLogging(enabled bool) Option { return func(c *Config) { c.LogHTTP = enabled } }

// WithHttpBodyLogging turns redacted body logging on or off (default: off). Bodies are logged only
// at Trace, through a Logger that is a LevelController set to Trace; see Config.HttpBodyLogging.
func WithHttpBodyLogging(enabled bool) Option {
	return func(c *Config) { c.HttpBodyLogging = enabled }
}

// WithLogRedactKeys adds body keys to mask in logged bodies, on top of the built-in list.
func WithLogRedactKeys(keys ...string) Option {
	return func(c *Config) { c.LogRedactKeys = append([]string(nil), keys...) }
}
func WithCache(ca Cache) Option        { return func(c *Config) { c.Cache = ca } }
func WithScheduler(s Scheduler) Option { return func(c *Config) { c.Scheduler = s } }
func WithHttpRetry(r HttpRetry) Option { return func(c *Config) { c.HttpRetry = r } }

func WithConfigProvider(p ConfigProvider) Option {
	return func(c *Config) { c.ConfigProvider = p }
}
func WithTokenStorage(s TokenStorage) Option { return func(c *Config) { c.TokenStorage = s } }
func WithAppName(name string) Option         { return func(c *Config) { c.AppName = name } }
func WithMaxResponseBodyBytes(n int64) Option {
	return func(c *Config) { c.MaxResponseBodyBytes = n }
}

// WithMaxUploadBytes caps the sum of file part bytes of a multipart request (default 64 MiB).
func WithMaxUploadBytes(n int64) Option {
	return func(c *Config) { c.MaxUploadBytes = n }
}

func WithPublisherNamespace(ns string) Option { return func(c *Config) { c.PublisherNamespace = ns } }
func WithRedirectURI(uri string) Option       { return func(c *Config) { c.RedirectURI = uri } }
func WithSDKVersion(v string) Option          { return func(c *Config) { c.SDKVersion = v } }
func WithGameClientVersion(v string) Option   { return func(c *Config) { c.GameClientVersion = v } }

// WithEnvironment selects the active slot of the default config view.
func WithEnvironment(env Environment) Option { return func(c *Config) { c.Environment = env } }

// WithServiceURLs sets the per-service URL overrides (service_urls). Ignored when an injected
// ConfigProvider does not implement ServiceURLProvider.
func WithServiceURLs(m map[string]string) Option { return func(c *Config) { c.ServiceURLs = m } }

// WithEnvironments sets per-slot overrides for the default config view; the Config field
// values are the default slot they merge onto. Ignored when a ConfigProvider is injected.
func WithEnvironments(slots map[Environment]EnvironmentSettings) Option {
	return func(c *Config) { c.Environments = slots }
}

func WithDeviceIdProvider(p DeviceIdProvider) Option { return func(c *Config) { c.DeviceID = p } }
func WithServerTimeClock(t ServerTimeClock) Option   { return func(c *Config) { c.ServerTime = t } }
func WithCacheManager(m CacheManager) Option         { return func(c *Config) { c.CacheManager = m } }

// WithRetrySettings overrides the default retry policy's knobs; ignored when WithHttpRetry is used.
func WithRetrySettings(r RetrySettings) Option { return func(c *Config) { c.RetrySettings = &r } }

// WithTokenRefreshSettings tunes the default CredentialManager's refresh.
func WithTokenRefreshSettings(t TokenRefreshSettings) Option {
	return func(c *Config) { c.TokenRefresh = &t }
}

// WithWebSocketSettings sets the tuning the managed WebSocket wrappers read.
func WithWebSocketSettings(w WebSocketSettings) Option { return func(c *Config) { c.WebSocket = &w } }

// WithHttpTimeout bounds one Dispatch call including retries; 0 disables the bound.
func WithHttpTimeout(d time.Duration) Option { return func(c *Config) { c.HttpTimeout = d } }

// WithHttpConnectTimeout bounds the TCP connect of the default HttpClient; 0 = net/http default.
func WithHttpConnectTimeout(d time.Duration) Option {
	return func(c *Config) { c.HttpConnectTimeout = d }
}

// WithLogLevel sets the severity threshold of the Logger when it implements LevelController.
func WithLogLevel(l LogLevel) Option { return func(c *Config) { c.LogLevel = &l } }

// WithFlightID sets the initial x-flight-id value (default: a UUID v4 generated by NewClient).
func WithFlightID(id string) Option { return func(c *Config) { c.FlightID = id } }

// WithTraceIDEnabled turns the X-Amzn-Trace-Id header on or off (default: on).
func WithTraceIDEnabled(enabled bool) Option { return func(c *Config) { c.TraceIDEnabled = &enabled } }

// WithTraceIDVersion sets the version in the trace id "Root=<version>-..." (default "1").
func WithTraceIDVersion(v string) Option { return func(c *Config) { c.TraceIDVersion = v } }

// WithCacheEnabled installs an in-memory CacheManager when none is injected.
func WithCacheEnabled(enabled bool) Option { return func(c *Config) { c.EnableCache = enabled } }
