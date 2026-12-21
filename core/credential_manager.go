// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const defaultRefreshThreshold = 0.8
const defaultSchedulerInterval = 10 * time.Second
const defaultRefreshTimeout = 30 * time.Second

// defaultRefreshMaxRetries is the Settings-Spec token_refresh_max_retries default.
const defaultRefreshMaxRetries = 10

// backgroundRetriesExhaustedMsg is the one Warn logged when the background refresh loop stops.
const backgroundRetriesExhaustedMsg = "background token refresh retries exhausted; stopped until the next login or on-demand refresh"

// refreshWaitGrace lets a caller outwait the refresh timeout so it normally sees the refresh
// function's own result; it only bounds a refresh function that ignores its context.
const refreshWaitGrace = 5 * time.Second

func envRefreshThreshold() float64 {
	if s := os.Getenv("AB_TOKEN_REFRESH_THRESHOLD"); s != "" {
		if v, err := strconv.ParseFloat(s, 64); err == nil && v > 0 && v < 1 {
			return v
		}
	}
	return defaultRefreshThreshold
}

func envSchedulerInterval() time.Duration {
	if s := os.Getenv("AB_TOKEN_REFRESH_INTERVAL"); s != "" {
		if v, err := time.ParseDuration(s); err == nil && v > 0 {
			return v
		}
	}
	return defaultSchedulerInterval
}

func envRefreshTimeout() time.Duration {
	if s := os.Getenv("AB_TOKEN_REFRESH_TIMEOUT"); s != "" {
		if v, err := time.ParseDuration(s); err == nil && v > 0 {
			return v
		}
	}
	return defaultRefreshTimeout
}

// errNoToken and errTokenExpired are returned by GetToken so callers can errors.As-branch
// on ErrorKindAuthError to trigger a re-login flow for both "never logged in" and
// "token expired" cases — semantically equivalent from the caller's perspective.
var errNoToken = &Error{
	Kind:    ErrorKindAuthError,
	Source:  ErrorSourceAuth,
	Message: "no token stored; call StoreToken after login",
}

var errTokenExpired = &Error{
	Kind:    ErrorKindAuthError,
	Source:  ErrorSourceAuth,
	Message: "token is expired; re-login required",
}

// DefaultCredentialManager manages the token lifecycle.
// It is safe for concurrent use.
//
// Lock discipline: mu guards every mutable field below and is never held while calling the
// refresh function, a listener, the scheduler, the logger or TokenStorage. storageMu
// serialises a storage write with the in-memory change it persists (so a stale Save cannot
// resurrect a token after ClearToken); it is taken before mu, held across storage calls
// only, and never while calling the refresh function or a listener.
type DefaultCredentialManager struct {
	mu          sync.Mutex
	storageMu   sync.Mutex
	token       *TokenData
	refreshFunc RefreshFunc
	storage     TokenStorage
	scheduler   Scheduler
	schedHandle SchedulerHandle
	logger      Logger
	stopped     bool

	// chainGen is bumped whenever a tick chain starts or stops; a tick closure only
	// re-arms while its own generation is current, so Stop+StoreToken cannot leave
	// a duplicate chain behind.
	chainGen uint64

	// epoch is bumped by ClearToken, SetRefreshFunc(nil), StoreToken and a rejected
	// refresh. A refresh result that finishes under an older epoch is discarded.
	epoch uint64

	inflight    *refreshCall // non-nil while a refresh runs; shared by all callers
	failures    int          // consecutive failed refreshes; drives backoff
	bgFailures  int          // consecutive failed background (tick) refreshes; drives max_retries
	tune        TokenRefreshSettings // zero fields = spec defaults
	nextAttempt time.Time    // on-demand callers do not start a refresh before this instant
	listeners   []tokenListener

	// events holds token-change notifications in the order the changes were applied;
	// draining is true while one goroutine delivers them (see drain).
	events   []tokenEvent
	draining bool

	now   func() time.Time // clock for nextAttempt; replaced in tests
	joins atomic.Int64     // callers that joined an in-flight refresh (test observability)
}

// tokenEvent is one queued listener notification; tok == nil means the session was dropped.
type tokenEvent struct {
	tok *TokenData
}

// refreshCall is the in-flight record: the leader fills err, then closes done.
type refreshCall struct {
	done chan struct{}
	err  error
}

// NewDefaultCredentialManager constructs a manager and restores any token already in storage.
// logger may be nil — a no-op is used in that case (matching Client convention).
// Durable TokenStorage implementations must encrypt tokens at rest.
func NewDefaultCredentialManager(sched Scheduler, storage TokenStorage, logger Logger) *DefaultCredentialManager {
	return newCredentialManager(sched, storage, logger, false, nil)
}

// newCredentialManager builds the manager. With lazy set the proactive-refresh chain is not
// started until a token exists (StoreToken starts it), so a Client that never logs in keeps
// no timer alive. NewClient uses lazy; NewDefaultCredentialManager does not.
func newCredentialManager(sched Scheduler, storage TokenStorage, logger Logger, lazy bool, tune *TokenRefreshSettings) *DefaultCredentialManager {
	if storage == nil {
		storage = newMemoryTokenStorage()
	}
	if logger == nil {
		logger = &noOpLogger{}
	}
	m := &DefaultCredentialManager{scheduler: sched, storage: storage, logger: logger, now: time.Now}
	if tune != nil {
		m.tune = *tune
	}

	// Restore a previously persisted token so callers survive process restarts.
	if td, err := storage.Load("default"); err == nil && td != nil {
		m.token = td
	}

	if lazy && m.token == nil {
		m.stopped = true // the chain starts on the first StoreToken
		return m
	}
	m.startScheduler()
	return m
}

// memoryTokenStorage is the default TokenStorage: a process-local map, thread-safe, nothing
// written to disk. Tokens last for the process only. Inline so the root package needs no
// import of core/auth (auth.InMemoryTokenStorage is the exported equivalent).
type memoryTokenStorage struct {
	mu     sync.Mutex
	tokens map[string]*TokenData
}

func newMemoryTokenStorage() *memoryTokenStorage {
	return &memoryTokenStorage{tokens: make(map[string]*TokenData)}
}

func (s *memoryTokenStorage) Save(key string, token *TokenData) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token == nil {
		delete(s.tokens, key)
		return nil
	}
	s.tokens[key] = cloneToken(token) // copy isolates the stored value from caller mutations
	return nil
}

// Load reports a missing key as (nil, nil), like the other inline defaults.
func (s *memoryTokenStorage) Load(key string) (*TokenData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tokens[key]
	if !ok {
		return nil, nil
	}
	return cloneToken(t), nil
}

func (s *memoryTokenStorage) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, key)
	return nil
}

// startScheduler starts a new tick chain. Must be called with m.mu NOT held.
func (m *DefaultCredentialManager) startScheduler() {
	if m.scheduler == nil {
		return
	}
	var gen uint64
	m.withLock(func() {
		m.chainGen++
		gen = m.chainGen
	})
	m.arm(gen, envSchedulerInterval())
}

// withLock runs f with m.mu held; the unlock is deferred so a panic in f cannot leave m.mu locked.
func (m *DefaultCredentialManager) withLock(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}

// arm schedules the next tick of chain gen. Must be called with m.mu NOT held.
func (m *DefaultCredentialManager) arm(gen uint64, delay time.Duration) {
	h := m.scheduler.ScheduleOnce(delay, func() { m.tick(gen) })
	stale := false
	m.withLock(func() {
		if m.stopped || m.chainGen != gen {
			stale = true
			return
		}
		m.schedHandle = h
	})
	if stale {
		h.Cancel()
	}
}

// tick is the proactive refresh path: refresh if due, then re-arm. While refreshes keep
// failing the next tick is delayed by the larger of the normal interval and the backoff.
// After the first failed tick plus max_retries more failed ticks the chain stops (no re-arm).
func (m *DefaultCredentialManager) tick(gen uint64) {
	var live bool
	m.withLock(func() { live = !m.stopped && m.chainGen == gen })
	if !live {
		return
	}

	// refreshFor bounds the refresh itself; the tick has no caller deadline of its own.
	err := m.refresh(context.Background())
	if err != nil {
		m.logger.Warn("background token refresh failed", LogField{Key: "error", Value: err.Error()})
	}

	var delay time.Duration
	var handle SchedulerHandle
	exhausted := false
	budget := 0
	m.withLock(func() {
		live = !m.stopped && m.chainGen == gen
		if !live {
			return
		}
		budget = m.maxRetries()
		if err == nil {
			m.bgFailures = 0
		} else {
			m.bgFailures++
			if m.bgFailures > budget {
				exhausted = true
				m.stopped = true
				m.chainGen++
				handle = m.schedHandle
				m.schedHandle = nil
				live = false
				return
			}
		}
		delay = envSchedulerInterval()
		if b := m.backoff(m.failures); b > delay {
			delay = b
		}
	})
	if exhausted {
		if handle != nil {
			handle.Cancel()
		}
		m.logger.Warn(backgroundRetriesExhaustedMsg, LogField{Key: "max_retries", Value: budget})
		return
	}
	if live {
		m.arm(gen, delay)
	}
}

// refresh runs a refresh if the token needs one, or joins the one already in flight, and
// returns its outcome. Must NOT be called with m.mu held.
func (m *DefaultCredentialManager) refresh(ctx context.Context) error {
	return m.refreshFor(ctx, nil, false)
}

// refreshFor is refresh with an optional rejected access token. With rejected set the
// refresh is forced (regardless of the threshold) but only if the stored access token still
// equals *rejected; a token already renewed by someone else is left alone. With onDemand set
// (GetToken) no new refresh starts while the failure backoff (nextAttempt) is running.
//
// The refresh itself runs on its own goroutine with a context detached from every caller
// (bounded by AB_TOKEN_REFRESH_TIMEOUT); ctx only bounds this caller's wait for the outcome.
func (m *DefaultCredentialManager) refreshFor(ctx context.Context, rejected *string, onDemand bool) error {
	var call *refreshCall
	skip := true
	m.withLock(func() {
		if rejected != nil && (m.token == nil || m.token.AccessToken != *rejected) {
			return
		}
		if m.token == nil || m.refreshFunc == nil {
			return
		}
		call = m.inflight
		if call != nil {
			m.joins.Add(1)
		} else {
			if rejected == nil && !m.needsRefresh() {
				return
			}
			if onDemand && rejected == nil && m.now().Before(m.nextAttempt) {
				return // backing off: keep serving the current token
			}
			call = &refreshCall{done: make(chan struct{})}
			m.inflight = call
			fn, epoch, rt := m.refreshFunc, m.epoch, m.token.RefreshToken
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), envRefreshTimeout())
			go func() {
				defer cancel()
				m.runRefresh(rctx, call, fn, rt, epoch)
			}()
		}
		skip = false
	})
	if skip {
		return nil
	}

	wctx, cancel := context.WithTimeout(ctx, envRefreshTimeout()+refreshWaitGrace)
	defer cancel()
	select {
	case <-call.done:
		return call.err
	case <-wctx.Done():
		return wctx.Err()
	}
}

// runRefresh is the shared refresh. However it ends (including a panic in the refresh
// function, storage or logger) the in-flight record is cleared and done closed before any
// listener runs, so listeners may call back into the manager.
func (m *DefaultCredentialManager) runRefresh(ctx context.Context, call *refreshCall, fn RefreshFunc, rt string, epoch uint64) {
	defer func() {
		m.withLock(func() { m.inflight = nil })
		close(call.done)
		m.drain()
	}()
	defer func() {
		if r := recover(); r != nil {
			call.err = fmt.Errorf("token refresh panicked: %v", r)
			m.safeLog(func() {
				m.logger.Error("token refresh panicked", LogField{Key: "panic", Value: fmt.Sprintf("%v", r)})
			})
		}
	}()
	call.err = m.execute(ctx, fn, rt, epoch)
}

// safeLog runs a logging call and swallows a panic from the logger.
func (m *DefaultCredentialManager) safeLog(f func()) {
	defer func() { _ = recover() }()
	f()
}

// execute calls fn (a panic is recovered as a transient error) and applies the outcome.
func (m *DefaultCredentialManager) execute(ctx context.Context, fn RefreshFunc, rt string, epoch uint64) (err error) {
	var tok *TokenData
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("refreshFunc panicked: %v", r)
				m.safeLog(func() {
					m.logger.Error("token refresh panicked", LogField{Key: "panic", Value: fmt.Sprintf("%v", r)})
				})
			}
		}()
		tok, err = fn(ctx, rt)
	}()

	if errors.Is(err, ErrRefreshTokenRejected) {
		if applied, derr := m.drop(true, epoch); applied {
			m.logger.Warn("refresh token rejected; session dropped")
			if derr != nil {
				m.logger.Warn("deleting rejected token from storage failed", LogField{Key: "error", Value: derr.Error()})
			}
		}
		return err
	}
	if err == nil && tok == nil {
		err = errors.New("refresh function returned no token")
	}
	if err != nil {
		// A cancelled attempt says nothing about backend health; only real failures back off.
		if !errors.Is(err, context.Canceled) {
			m.withLock(func() {
				if m.epoch == epoch {
					m.failures++
					m.nextAttempt = m.now().Add(m.backoff(m.failures))
				}
			})
		}
		return err
	}
	_, err = m.commit(tok, true, epoch, true)
	return err
}

// commit stores tok and queues the listener notification (delivered by drain, which callers
// run once no lock is held). It is the single code path for StoreToken and refresh results.
// With guard set the result is discarded (applied=false, no notification) if the epoch moved.
// keepRefresh carries the previous refresh token over when tok has none.
// Must NOT be called with m.mu held.
func (m *DefaultCredentialManager) commit(tok *TokenData, guard bool, epoch uint64, keepRefresh bool) (applied bool, err error) {
	cp := cloneToken(tok)
	if cp.IssuedAt.IsZero() {
		if !guard { // an external StoreToken should set IssuedAt; refresh results default silently
			m.logger.Warn("StoreToken: IssuedAt is zero — defaulting to time.Now(); set IssuedAt from the IAM response to avoid silent drift")
		}
		cp.IssuedAt = time.Now()
	}

	needsRestart := false
	func() {
		m.storageMu.Lock()
		defer m.storageMu.Unlock()
		var snapshot *TokenData
		m.withLock(func() {
			if guard && m.epoch != epoch {
				return
			}
			applied = true
			if keepRefresh && cp.RefreshToken == "" && m.token != nil {
				cp.RefreshToken = m.token.RefreshToken
			}
			m.token = cp
			m.failures = 0
			m.nextAttempt = time.Time{}
			if !guard { // a new login supersedes any refresh still in flight
				m.epoch++
				needsRestart = m.stopped && m.scheduler != nil
				if needsRestart {
					m.stopped = false
				}
			}
			snapshot = cloneToken(cp) // m.token is shared state; storage and listeners get copies
			m.events = append(m.events, tokenEvent{tok: cloneToken(cp)})
		})
		if !applied {
			return
		}
		err = m.storage.Save("default", snapshot)
	}()

	if needsRestart {
		m.startScheduler()
	}
	return applied, err
}

// drop clears the session: token, storage entry and schedule; the notification (nil) is
// queued for drain. With guard set it does nothing (applied=false) if the epoch moved.
// Must NOT be called with m.mu held.
func (m *DefaultCredentialManager) drop(guard bool, epoch uint64) (applied bool, err error) {
	m.storageMu.Lock()
	defer m.storageMu.Unlock()
	var handle SchedulerHandle
	stale := false
	m.withLock(func() {
		if guard && m.epoch != epoch {
			stale = true
			return
		}
		m.token = nil
		m.epoch++
		m.failures = 0
		m.nextAttempt = time.Time{}
		m.stopped = true
		m.chainGen++
		handle = m.schedHandle
		m.schedHandle = nil
		m.events = append(m.events, tokenEvent{})
	})
	if stale {
		return false, nil
	}
	if handle != nil {
		handle.Cancel()
	}
	err = m.storage.Delete("default")
	return true, err
}

func cloneToken(t *TokenData) *TokenData {
	cp := *t
	if t.Bans != nil {
		cp.Bans = make([]TokenBan, len(t.Bans))
		for i, b := range t.Bans {
			cp.Bans[i] = b
			if b.EndDate != nil {
				end := *b.EndDate
				cp.Bans[i].EndDate = &end
			}
		}
	}
	return &cp
}

// GetToken returns a valid bearer token, refreshing automatically when past the soft threshold.
// Concurrent callers share one refresh. A failed refresh keeps serving the old token until it
// hard-expires, at which point errTokenExpired tells callers to re-login.
func (m *DefaultCredentialManager) GetToken(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	var hasToken, due bool
	m.withLock(func() {
		hasToken = m.token != nil
		due = hasToken && m.refreshFunc != nil && m.needsRefresh()
	})
	if !hasToken {
		return "", errNoToken
	}

	if due {
		if err := m.refreshFor(ctx, nil, true); err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return "", cerr
			}
			m.logger.Warn("on-demand token refresh failed", LogField{Key: "error", Value: err.Error()})
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.token == nil {
		return "", errNoToken
	}
	if m.isExpired() {
		return "", errTokenExpired
	}
	return m.token.AccessToken, nil
}

// HasToken implements TokenHolder: it reports whether a token is stored, even a hard-expired
// one that cannot be refreshed. It never refreshes.
func (m *DefaultCredentialManager) HasToken() bool {
	var has bool
	m.withLock(func() { has = m.token != nil })
	return has
}

var _ TokenHolder = (*DefaultCredentialManager)(nil)

// OnTokenRejected implements TokenRejectionHandler. It forces a refresh when the
// stored access token still equals rejected, sharing the in-flight refresh with concurrent
// callers. If the stored token already differs it returns nil without refreshing. Without a
// refresh function it returns an error.
func (m *DefaultCredentialManager) OnTokenRejected(ctx context.Context, rejected string) error {
	var hasFn bool
	m.withLock(func() { hasFn = m.refreshFunc != nil })
	if !hasFn {
		return &Error{
			Kind:    ErrorKindAuthError,
			Source:  ErrorSourceAuth,
			Message: "token rejected and no refresh function is set",
		}
	}
	return m.refreshFor(ctx, &rejected, false)
}

var _ TokenRejectionHandler = (*DefaultCredentialManager)(nil)

// StoreToken stores a new token. token must not be nil.
// If token.IssuedAt is the zero value, it is defaulted to time.Now() — a missing IssuedAt
// would otherwise cause the token to appear permanently expired (time.Since(zero) ≈ decades).
// A new token supersedes any refresh still in flight (its result is discarded).
func (m *DefaultCredentialManager) StoreToken(token *TokenData) error {
	if token == nil {
		return &Error{
			Kind:    ErrorKindConfigError,
			Source:  ErrorSourceAuth,
			Message: "StoreToken: token must not be nil",
		}
	}
	defer m.drain()
	_, err := m.commit(token, false, 0, false)
	return err
}

// SetRefreshFunc installs the refresh function. nil detaches it and discards any refresh
// result still in flight.
func (m *DefaultCredentialManager) SetRefreshFunc(fn RefreshFunc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshFunc = fn
	if fn == nil {
		m.epoch++
	}
}

// LoadStoredRefreshToken returns the refresh token the TokenStorage holds, ok=false when none is
// stored (an expired or undecodable entry counts as none).
func (m *DefaultCredentialManager) LoadStoredRefreshToken() (token string, ok bool) {
	m.storageMu.Lock()
	defer m.storageMu.Unlock()
	td, err := m.storage.Load("default")
	if err != nil || td == nil || td.RefreshToken == "" {
		return "", false
	}
	return td.RefreshToken, true
}

// Stop cancels the background refresh loop without clearing the token or storage.
// Safe to call multiple times. Use for graceful SDK client shutdown.
// Best-effort: a tick already running completes its refresh before checking stopped.
func (m *DefaultCredentialManager) Stop() {
	var handle SchedulerHandle
	m.withLock(func() {
		m.stopped = true
		m.chainGen++ // invalidate any currently-running tick chain
		handle = m.schedHandle
		m.schedHandle = nil
	})

	if handle != nil {
		handle.Cancel()
	}
}

// ClearToken stops the background scheduler, clears the in-memory token, removes it from
// storage and fires listeners with nil. Any refresh in flight is discarded. Use for logout.
func (m *DefaultCredentialManager) ClearToken() error {
	defer m.drain()
	_, err := m.drop(false, 0)
	return err
}

// needsRefresh reports whether the token has consumed ≥ threshold of its lifetime (soft check).
// ExpiresIn <= 0 means unknown lifetime — treat as needing refresh immediately.
// Must be called with m.mu held.
func (m *DefaultCredentialManager) needsRefresh() bool {
	if m.token == nil {
		return false
	}
	if m.token.ExpiresIn <= 0 {
		return true // unknown lifetime → always needs refresh
	}
	lifetime := time.Duration(m.token.ExpiresIn) * time.Second
	elapsed := time.Since(m.token.IssuedAt)
	return elapsed >= time.Duration(float64(lifetime)*m.threshold())
}

// isExpired reports whether the token is past its hard expiry (elapsed >= ExpiresIn).
// ExpiresIn <= 0 means unknown lifetime — treat as expired (fail-closed).
// Must be called with m.mu held.
func (m *DefaultCredentialManager) isExpired() bool {
	if m.token == nil {
		return false
	}
	if m.token.ExpiresIn <= 0 {
		return true // unknown lifetime → treat as expired
	}
	lifetime := time.Duration(m.token.ExpiresIn) * time.Second
	return time.Since(m.token.IssuedAt) >= lifetime
}

// threshold is the configured refresh fraction, else AB_TOKEN_REFRESH_THRESHOLD, else 0.8.
func (m *DefaultCredentialManager) threshold() float64 {
	if t := m.tune.Threshold; t > 0 && t < 1 {
		return t
	}
	return envRefreshThreshold()
}

// maxRetries is the configured token_refresh_max_retries, else the spec default (10). An explicit
// 0 is honoured: no retries. Must be called with m.mu held.
func (m *DefaultCredentialManager) maxRetries() int {
	if m.tune.MaxRetries != nil {
		return *m.tune.MaxRetries
	}
	return defaultRefreshMaxRetries
}

// backoff is backoffDelay with the configured base and cap.
func (m *DefaultCredentialManager) backoff(failures int) time.Duration {
	return backoffDelayWith(failures, m.tune.BaseDelay, m.tune.MaxDelay)
}
