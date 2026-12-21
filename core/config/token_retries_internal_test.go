// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package config

import (
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// tuningConfig applies the tuning options of s to a bare Config, for inspection.
func tuningConfig(s *Settings) accelbyte.Config {
	var cfg accelbyte.Config
	for _, o := range tuning(s) {
		o(&cfg)
	}
	return cfg
}

func TestTokenRefreshMaxRetriesExplicitZeroReachesConfig(t *testing.T) {
	s := defaults()
	s.TokenRefreshMaxRetries = 0
	cfg := tuningConfig(&s)
	if cfg.TokenRefresh == nil || cfg.TokenRefresh.MaxRetries == nil {
		t.Fatal("TokenRefresh.MaxRetries is nil; loader must always pass the effective value")
	}
	if *cfg.TokenRefresh.MaxRetries != 0 {
		t.Fatalf("MaxRetries = %d, want 0 (explicit zero)", *cfg.TokenRefresh.MaxRetries)
	}
}

func TestTokenRefreshMaxRetriesDefaultIsTen(t *testing.T) {
	s := defaults()
	cfg := tuningConfig(&s)
	if cfg.TokenRefresh == nil || cfg.TokenRefresh.MaxRetries == nil {
		t.Fatal("TokenRefresh.MaxRetries is nil; loader must always pass the effective value")
	}
	if *cfg.TokenRefresh.MaxRetries != 10 {
		t.Fatalf("MaxRetries = %d, want 10 (spec default)", *cfg.TokenRefresh.MaxRetries)
	}
}
