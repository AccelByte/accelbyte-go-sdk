// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"context"
	"crypto/rand"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// --- Minimal inline defaults used by NewClient (avoids import cycles) ---
// Users should prefer the richer implementations in the sub-packages.

// Default retry configuration for the inline exponential backoff in NewClient
// (SDK-V2-Swappable-Interfaces §5, SDK-V2-Settings-Spec §5). The richer
// http.NewExponentialRetry / http.NewLinearRetry share these via the http.Default*
// constants, which are kept in sync with these values.
const (
	// defaultRetryMaxAttempts is the number of retries after the first try.
	defaultRetryMaxAttempts  = 3
	defaultRetryInitialDelay = 1000 * time.Millisecond
	defaultRetryMaxDelay     = 30 * time.Second
	// defaultRetryJitter is the +/- fraction applied to every delay.
	defaultRetryJitter = 0.25
	// caps the bit-shift in exponentialRetry.Delay; mirrors http.maxBackoffShift.
	defaultRetryMaxBackoffShift = 30
)

// retryableHTTPStatuses is the set of status codes the default retry policy
// treats as transient: 5xx only. 4xx is a caller error and never retried
// (Swappable-Interfaces §5). The http sub-package mirrors this list in
// http/constants.go retryableStatusCodes.
var retryableHTTPStatuses = map[int]bool{
	500: true, // Internal Server Error
	502: true, // Bad Gateway
	503: true, // Service Unavailable
	504: true, // Gateway Timeout
}

// idempotentMethod: the default policy retries only GET, HEAD and OPTIONS. PUT, DELETE, POST and PATCH are not
// retried (AGS gives no idempotency guarantee for writes) unless that one request opts in (Request.RetryNonIdempotent). The gate holds for every policy.
func idempotentMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions, "":
		return true
	}
	return false
}

// connectTimeoutTransport returns a transport whose dialer gives up after d; nil (the
// net/http default transport) when d <= 0.
func connectTimeoutTransport(d time.Duration) http.RoundTripper {
	if d <= 0 {
		return nil
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: d, KeepAlive: 30 * time.Second}).DialContext
	return t
}

// defaultHttpClient wraps net/http.Client.
type defaultHttpClient struct{ inner *http.Client }

func (c *defaultHttpClient) Do(ctx context.Context, req *http.Request) (*http.Response, error) {
	return c.inner.Do(req.WithContext(ctx))
}

// noOpLogger discards all log entries.
type noOpLogger struct{}

func (n *noOpLogger) Info(_ string, _ ...LogField)  {}
func (n *noOpLogger) Debug(_ string, _ ...LogField) {}
func (n *noOpLogger) Warn(_ string, _ ...LogField)  {}
func (n *noOpLogger) Error(_ string, _ ...LogField) {}
func (n *noOpLogger) Trace(_ string, _ ...LogField) {}

// SetLevel and Level make the no-op logger a LevelController; it discards everything, so
// its level is always Off.
func (n *noOpLogger) SetLevel(_ LogLevel) {}
func (n *noOpLogger) Level() LogLevel     { return LogLevelOff }

// noOpCache discards writes and always returns a miss on Get.
type noOpCache struct{}

func (n *noOpCache) Get(_ context.Context, _ string, _ any) error                  { return ErrCacheMiss }
func (n *noOpCache) Set(_ context.Context, _ string, _ any, _ time.Duration) error { return nil }
func (n *noOpCache) Delete(_ context.Context, _ string) error                      { return nil }
func (n *noOpCache) Clear(_ context.Context) error                                 { return nil }
func (n *noOpCache) Has(_ context.Context, _ string) (bool, error)                 { return false, nil }
func (n *noOpCache) Size(_ context.Context) (int, error)                           { return 0, nil }

// defaultScheduler runs functions in background goroutines. It implements Scheduler and
// RecurringScheduler; the zero value is ready to use.
type defaultScheduler struct {
	mu      sync.Mutex
	active  map[*schedulerHandle]struct{}
	stopped bool
}

type schedulerHandle struct {
	cancel context.CancelFunc
	s      *defaultScheduler
}

func (h *schedulerHandle) Cancel() {
	h.cancel()
	if h.s != nil {
		h.s.mu.Lock()
		delete(h.s.active, h)
		h.s.mu.Unlock()
	}
}

// start registers a new handle; after Dispose it returns an already-cancelled one.
func (s *defaultScheduler) start() (context.Context, *schedulerHandle) {
	ctx, cancel := context.WithCancel(context.Background())
	h := &schedulerHandle{cancel: cancel, s: s}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		cancel()
		return ctx, h
	}
	if s.active == nil {
		s.active = map[*schedulerHandle]struct{}{}
	}
	s.active[h] = struct{}{}
	return ctx, h
}

func (s *defaultScheduler) ScheduleOnce(delay time.Duration, fn func()) SchedulerHandle {
	ctx, h := s.start()
	go func() {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-t.C:
			fn()
			h.Cancel() // one-shot: done, drop the registration
		case <-ctx.Done():
		}
	}()
	return h
}

func (s *defaultScheduler) Schedule(interval time.Duration, fn func()) SchedulerHandle {
	if interval <= 0 {
		interval = time.Millisecond
	}
	ctx, h := s.start()
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				fn()
			case <-ctx.Done():
				return
			}
		}
	}()
	return h
}

func (s *defaultScheduler) Cancel(h SchedulerHandle) { h.Cancel() }

// Dispose cancels every active handle; handles created afterwards are born cancelled.
func (s *defaultScheduler) Dispose() {
	s.mu.Lock()
	s.stopped = true
	hs := make([]*schedulerHandle, 0, len(s.active))
	for h := range s.active {
		hs = append(hs, h)
	}
	s.mu.Unlock()
	for _, h := range hs {
		h.Cancel()
	}
}

// exponentialRetry is exponential backoff with jitter. attempt is 1-based: attempt=1
// is the decision after the first failure. maxAttempts counts retries after the first try.
type exponentialRetry struct {
	maxAttempts int
	initial     time.Duration
	maxDelay    time.Duration // 0 = no cap
	jitter      float64       // +/- fraction, 0 = none
}

func (r *exponentialRetry) ShouldRetry(attempt int, resp *http.Response, err error) bool {
	if attempt > r.maxAttempts {
		return false
	}
	if err != nil {
		return true
	}
	return resp != nil && retryableHTTPStatuses[resp.StatusCode]
}

// Delay mirrors http.ExponentialRetry.Delay: base * 2^(attempt-1), jittered by +/-jitter,
// then capped at maxDelay. Kept in sync with http.ExponentialRetry; import cycles prevent
// sharing the implementation.
func (r *exponentialRetry) Delay(attempt int) time.Duration {
	shift := attempt - 1
	if shift < 0 {
		shift = 0
	}
	if shift > defaultRetryMaxBackoffShift {
		shift = defaultRetryMaxBackoffShift
	}
	d := saturatingBackoff(r.initial, shift)
	if d > 0 && r.jitter > 0 {
		if n, err := rand.Int(rand.Reader, big.NewInt(1<<20)); err == nil {
			f := float64(n.Int64())/float64(1<<20)*2 - 1 // [-1, 1)
			d += time.Duration(float64(d) * r.jitter * f)
		}
	}
	if r.maxDelay > 0 && d > r.maxDelay {
		d = r.maxDelay
	}
	return d
}

// maxBackoffBase is the saturation point of the pre-jitter backoff: a quarter of the int64
// range, so jitter of up to +/-100% cannot overflow time.Duration.
const maxBackoffBase = time.Duration(1<<63-1) / 4

// saturatingBackoff returns initial * 2^shift, saturating at maxBackoffBase instead of
// overflowing to a negative duration (huge base delays).
func saturatingBackoff(initial time.Duration, shift int) time.Duration {
	if initial <= 0 {
		return initial
	}
	if initial > maxBackoffBase>>uint(shift) {
		return maxBackoffBase
	}
	return initial << uint(shift)
}

// noRetry never retries; Dispatch uses it for methods the default policy must not repeat.
type noRetry struct{}

func (noRetry) ShouldRetry(int, *http.Response, error) bool { return false }
func (noRetry) Delay(int) time.Duration                     { return 0 }

// noOpCredentialManager is kept only for tests of the CredentialManager contract; NewClient
// installs the real DefaultCredentialManager.
// GetToken returns an error so callers that call WithBearerToken() without a real CredentialManager
// fail loudly at the call site instead of sending Authorization: Bearer (empty).
type noOpCredentialManager struct{}

func (n *noOpCredentialManager) GetToken(_ context.Context) (string, error) {
	return "", &Error{Kind: ErrorKindConfigError, Message: "no CredentialManager configured; use WithCredentialManager(...)"}
}
func (n *noOpCredentialManager) StoreToken(_ *TokenData) error                 { return nil }
func (n *noOpCredentialManager) SetRefreshFunc(_ RefreshFunc)                  {}
func (n *noOpCredentialManager) ClearToken() error                             { return nil }
func (n *noOpCredentialManager) AddTokenListener(_ string, _ func(*TokenData)) {}
func (n *noOpCredentialManager) RemoveTokenListener(_ string)                  {}
