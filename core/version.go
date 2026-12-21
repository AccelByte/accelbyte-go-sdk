// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"strings"
)

// Version is set at build time via -ldflags "-X github.com/AccelByte/accelbyte-go-sdk.Version=x.y.z".
// Falls back to "2.0.0" when not set.
var Version = "2.0.0"

// DefaultAppName is the Settings-Spec default for app_name. It is no longer part of the User-Agent.
const DefaultAppName = "UnknownApp"

// UserAgent returns the default SDK User-Agent string: "accelbyte-go-sdk/<version>".
// The application name is not included; the value is never empty.
func UserAgent() string {
	return "accelbyte-go-sdk/" + strings.TrimSpace(Version)
}
