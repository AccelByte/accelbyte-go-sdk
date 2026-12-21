// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package auth

import "github.com/AccelByte/accelbyte-go-sdk/core/v2"

// DefaultCredentialManager is the in-memory credential manager with proactive refresh.
// The implementation lives in the root package so accelbyte.NewClient can install it by
// default without an import cycle; this alias keeps the original import path working.
type DefaultCredentialManager = accelbyte.DefaultCredentialManager

// NewDefaultCredentialManager constructs a manager and restores any token already in storage.
// See accelbyte.NewDefaultCredentialManager.
func NewDefaultCredentialManager(sched accelbyte.Scheduler, storage accelbyte.TokenStorage, logger accelbyte.Logger) *DefaultCredentialManager {
	return accelbyte.NewDefaultCredentialManager(sched, storage, logger)
}
