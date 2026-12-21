// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package iam

import (
	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// errNoDeviceID is returned by LoginWithDeviceID when the DeviceIdProvider yields no id.
var errNoDeviceID error = &accelbyte.Error{
	Kind:    accelbyte.ErrorKindConfigError,
	Source:  accelbyte.ErrorSourceAuth,
	Message: "device id unavailable",
}

// errNoStoredRefreshToken is returned by LoginWithStoredRefreshToken when nothing usable is stored.
var errNoStoredRefreshToken error = &accelbyte.Error{
	Kind:    accelbyte.ErrorKindAuthError,
	Source:  accelbyte.ErrorSourceAuth,
	Message: "no stored refresh token",
}

// ErrLoginQueue is returned when a grant answers 2xx without an access token and without a
// usable login-queue ticket, or when the wrapper has no queue support (a test double). A
// normal 202 ticket is not an error: login waits it out (see queue.go).
var ErrLoginQueue error = &accelbyte.Error{
	Kind:    accelbyte.ErrorKindAuthError,
	Source:  accelbyte.ErrorSourceAuth,
	Message: "login queue is not supported: grant returned no access token",
}
