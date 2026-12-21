// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"context"
	"time"
)

// TokenBan is a ban carried by the access token (the IAM JWT bans claim).
type TokenBan struct {
	Ban     string     // ban type, e.g. CHAT_SEND, MATCHMAKING
	EndDate *time.Time // nil = permanent
	Enabled bool
}

// TokenData holds the decoded token payload returned after a successful login.
type TokenData struct {
	AccessToken      string
	RefreshToken     string
	ExpiresIn        int // seconds
	RefreshExpiresIn int // seconds
	TokenType        string
	IssuedAt         time.Time
	UserID           string
	Namespace        string
	Bans             []TokenBan
}

// RefreshFunc exchanges refreshToken (empty when the session has none) for a new token.
// The CredentialManager stores the returned token itself.
type RefreshFunc func(ctx context.Context, refreshToken string) (*TokenData, error)

// ErrRefreshTokenRejected signals the refresh token is dead (e.g. invalid_grant); the session must be dropped.
var ErrRefreshTokenRejected error = &Error{
	Kind:    ErrorKindAuthError,
	Source:  ErrorSourceAuth,
	Message: "refresh token rejected",
}

// LogField is a structured log entry field.
type LogField struct {
	Key       string
	Value     any
	Sensitive bool // true = PII; implementations should mask the value
}
