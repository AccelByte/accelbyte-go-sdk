// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import "time"

// RetrySettings are the knobs of the default HTTP retry policy (Settings-Spec section 5).
type RetrySettings struct {
	MaxAttempts int // retries after the first try; 0 = never retry
	BaseDelay   time.Duration
	MaxDelay    time.Duration // 0 = no cap
	Jitter      float64       // +/- fraction, 0 = none
}

// TokenRefreshSettings tune the default CredentialManager (Settings-Spec section 7).
type TokenRefreshSettings struct {
	// Threshold is the fraction of the token lifetime after which it is refreshed (0 < t < 1;
	// anything else keeps the default 0.8).
	Threshold float64
	// MaxRetries is the Settings-Spec retry budget for the background refresh: after the first
	// failed proactive refresh, at most *MaxRetries more are attempted, then the background loop
	// stops (the token stays until it expires). nil = spec default (10); a pointer to 0 = no
	// retries (the first failed background refresh stops the chain).
	MaxRetries *int
	// BaseDelay and MaxDelay shape the failure backoff (default 30s base, 1h cap).
	BaseDelay time.Duration
	MaxDelay  time.Duration
}

// WebSocketSettings are the connection knobs of Settings-Spec section 6, read by the managed
// WebSocket wrappers via Client.WebSocketSettings.
type WebSocketSettings struct {
	PingInterval          time.Duration // 0 disables the heartbeat
	ReconnectMaxAttempts  int           // attempts before giving up; 0 never reconnects
	ReconnectTotalTimeout time.Duration // total time spent reconnecting before giving up; 0 = ws.DefaultReconnectTotalTimeout
	ReconnectBaseDelay    time.Duration
	ReconnectMaxDelay     time.Duration
	MassiveOutage         time.Duration // 0 disables OnMassiveOutage

	// DSID is the ds_id setting and AMSHeartbeatInterval the ams_heartbeat_interval_secs setting,
	// read by the watchdog wrapper. Empty / 0 = not set.
	DSID                 string
	AMSHeartbeatInterval time.Duration
}
