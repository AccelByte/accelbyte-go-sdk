// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"net/http"
	"sync"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2/internal/logredact"
)

// Client represents one user session. It is not a singleton.
// All service clients constructed from the same *Client share auth state.
type Client struct {
	cfg      Config
	cp       ConfigProvider     // injected provider, or the default view over cfg; Dispatch reads through it
	redactor *logredact.Redactor // body-log redaction: built-in keys plus Config.LogRedactKeys

	mu       sync.RWMutex // guards flightID and nsHeader
	flightID string
	nsHeader string // runtime Namespace header override; empty = the configured namespace
}

// NewClient creates a Client and fills in default executors for any unset fields.
// Callers may override any executor with the corresponding With* option.
// The richer implementations in the sub-packages (log, cache, scheduler, http, auth)
// are not imported here to avoid import cycles — pass them via options.
func NewClient(opts ...Option) *Client {
	cfg := Config{}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.HttpClient == nil {
		cfg.HttpClient = &defaultHttpClient{inner: &http.Client{
			Transport: connectTimeoutTransport(cfg.HttpConnectTimeout),
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}}
	}
	if cfg.Logger == nil {
		cfg.Logger = &noOpLogger{}
	}
	if lc, ok := cfg.Logger.(LevelController); ok && cfg.LogLevel != nil {
		lc.SetLevel(*cfg.LogLevel)
	}
	if cfg.Cache == nil {
		cfg.Cache = &noOpCache{}
	}
	if cfg.Scheduler == nil {
		cfg.Scheduler = &defaultScheduler{}
	}
	if cfg.HttpRetry == nil {
		r := &exponentialRetry{
			maxAttempts: defaultRetryMaxAttempts, initial: defaultRetryInitialDelay,
			maxDelay: defaultRetryMaxDelay, jitter: defaultRetryJitter,
		}
		if rs := cfg.RetrySettings; rs != nil {
			r = &exponentialRetry{maxAttempts: rs.MaxAttempts, initial: rs.BaseDelay, maxDelay: rs.MaxDelay, jitter: rs.Jitter}
		}
		cfg.HttpRetry = r
	}
	if cfg.DeviceID == nil {
		cfg.DeviceID = NewDefaultDeviceIdProvider("", deviceIDHMACKey(&cfg))
	}
	if cfg.CredentialManager == nil {
		if cfg.TokenStorage != nil {
			// Refresh tokens are persisted as XOR + Base64 cipher text keyed by the device id.
			cfg.TokenStorage = NewEncryptedTokenStorage(cfg.TokenStorage, cfg.DeviceID)
		}
		// Real in-memory manager with proactive refresh (Swappable-Interfaces §2). The
		// refresh chain starts lazily on the first StoreToken, so an unused Client holds no timer.
		cfg.CredentialManager = newCredentialManager(cfg.Scheduler, cfg.TokenStorage, cfg.Logger, true, cfg.TokenRefresh)
	}
	if cfg.MaxResponseBodyBytes == 0 {
		cfg.MaxResponseBodyBytes = defaultMaxResponseBodyBytes
	}
	if cfg.MaxUploadBytes <= 0 {
		cfg.MaxUploadBytes = defaultMaxUploadBytes
	}
	if cfg.CacheManager == nil {
		if cfg.EnableCache {
			cfg.CacheManager = NewInMemoryCacheManager()
		} else {
			cfg.CacheManager = NoOpCacheManager{}
		}
	}
	if cfg.FlightID == "" {
		cfg.FlightID = newUUIDv4()
	}
	c := &Client{cfg: cfg, flightID: cfg.FlightID, redactor: logredact.New(cfg.LogRedactKeys...)}
	c.cp = cfg.ConfigProvider
	if c.cp == nil {
		c.cp = newConfigView(&c.cfg)
	}
	if c.cfg.ServerTime == nil {
		c.cfg.ServerTime = NewDefaultServerTimeClock(c, c.cfg.Logger)
	}
	autoSyncServerTime(c.cfg.CredentialManager, c.cfg.ServerTime, c.cp.BaseURL)
	return c
}

// deviceIDHMACKey is the publisher namespace the default DeviceIdProvider keys its HMAC with:
// the ConfigProvider's when one is injected, else Config.PublisherNamespace, falling back to the
// namespace when that is empty.
func deviceIDHMACKey(cfg *Config) string {
	if cfg.ConfigProvider != nil {
		if ns := cfg.ConfigProvider.PublisherNamespace(); ns != "" {
			return ns
		}
		return cfg.ConfigProvider.Namespace()
	}
	if cfg.PublisherNamespace != "" {
		return cfg.PublisherNamespace
	}
	return cfg.Namespace
}

// Config returns a read-only view of the SDK configuration.
func (c *Client) Config() ConfigProvider { return c.cp }

// Credentials returns the credential manager (token lifecycle).
func (c *Client) Credentials() CredentialManager { return c.cfg.CredentialManager }

// HTTP returns the HTTP transport.
func (c *Client) HTTP() HttpClient { return c.cfg.HttpClient }

// Log returns the logger.
func (c *Client) Log() Logger { return c.cfg.Logger }

// Cache returns the cache.
func (c *Client) Cache() Cache { return c.cfg.Cache }

// Schedule returns the scheduler.
func (c *Client) Schedule() Scheduler { return c.cfg.Scheduler }

// Retry returns the HTTP retry policy.
func (c *Client) Retry() HttpRetry { return c.cfg.HttpRetry }

// HTTPTimeout returns the instance HTTP timeout (HttpTimeout): the bound of each attempt of a
// request, 0 when unbounded. The request builder reads it through this accessor.
func (c *Client) HTTPTimeout() time.Duration { return c.cfg.HttpTimeout }

// RetryAllowed reports whether any retry policy may retry a request with this method: GET, HEAD and
// OPTIONS always; PUT, DELETE, POST and PATCH only when that request opted in. The gate is the
// client's, not the policy's, so an injected policy cannot bypass it.
func (c *Client) RetryAllowed(method string, optIn bool) bool {
	return optIn || idempotentMethod(method)
}

// WebSocketSettings returns the configured WebSocket tuning, or nil when none was set.
func (c *Client) WebSocketSettings() *WebSocketSettings { return c.cfg.WebSocket }

// AppName returns the per-client application name used in the User-Agent header.
func (c *Client) AppName() string { return c.cfg.AppName }

// The following methods make *Client satisfy http.ClientAccessor without an import cycle.
func (c *Client) BaseURL() string        { return c.cp.BaseURL() }
func (c *Client) ClientID() string       { return c.cp.ClientID() }
func (c *Client) ClientSecret() string   { return c.cp.ClientSecret() }
func (c *Client) HTTPClient() HttpClient { return c.cfg.HttpClient }

// DeviceID returns the device id provider.
func (c *Client) DeviceID() DeviceIdProvider { return c.cfg.DeviceID }

// ServerTime returns the server-corrected clock.
func (c *Client) ServerTime() ServerTimeClock { return c.cfg.ServerTime }

// CacheManager returns the byte cache.
func (c *Client) CacheManager() CacheManager { return c.cfg.CacheManager }
