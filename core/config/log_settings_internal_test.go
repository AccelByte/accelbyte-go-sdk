// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// loadWith loads a single flat config file in a fresh directory plus the given env map.
func loadWith(t *testing.T, file string, env map[string]string) (*Loaded, error) {
	t.Helper()
	cwd, home := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, ConfigFileName), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(
		WithDir(cwd), WithHomeDir(home), WithArgs(nil),
		WithLookupEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok }),
	)
}

func TestLogRedactKeysFromJSONArray(t *testing.T) {
	l, err := loadWith(t, `{"base_url":"https://x.example","client_id":"c","log_redact_keys":["favouriteColour"," nickname ",""]}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"favouriteColour", "nickname"}
	if got := l.Settings().LogRedactKeys; !reflect.DeepEqual(got, want) {
		t.Fatalf("LogRedactKeys = %q, want %q", got, want)
	}
}

func TestLogRedactKeysFromEnvCommaSeparated(t *testing.T) {
	l, err := loadWith(t, `{"base_url":"https://x.example","client_id":"c"}`, map[string]string{"AB_LOG_REDACT_KEYS": "a, b ,,c"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := l.Settings().LogRedactKeys, []string{"a", "b", "c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LogRedactKeys = %q, want %q", got, want)
	}
}

func TestLogRedactKeysDefaultIsEmpty(t *testing.T) {
	l, err := loadWith(t, `{"base_url":"https://x.example","client_id":"c"}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.Settings().LogRedactKeys; len(got) != 0 {
		t.Fatalf("default LogRedactKeys = %q, want empty", got)
	}
}

func TestLogRedactKeysWrongTypeIsConfigError(t *testing.T) {
	_, err := loadWith(t, `{"base_url":"https://x.example","client_id":"c","log_redact_keys":5}`, nil)
	if err == nil {
		t.Fatal("expected a ConfigError for a non-list log_redact_keys")
	}
}

func TestLogRedactKeysReachTheClientConfig(t *testing.T) {
	l, err := loadWith(t, `{"base_url":"https://x.example","client_id":"c","log_redact_keys":["favouriteColour"]}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := tuningConfig(l.Settings())
	if want := []string{"favouriteColour"}; !reflect.DeepEqual(cfg.LogRedactKeys, want) {
		t.Fatalf("Config.LogRedactKeys = %q, want %q", cfg.LogRedactKeys, want)
	}
}

// log_http_body is the alias of http_enable_body_logging: either one turns body logging on.
func TestLogHTTPBodyAliasEnablesBodyLogging(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		want       bool
	}{
		{"default", `{"base_url":"https://x.example","client_id":"c"}`, false},
		{"http_enable_body_logging", `{"base_url":"https://x.example","client_id":"c","http_enable_body_logging":true}`, true},
		{"log_http_body", `{"base_url":"https://x.example","client_id":"c","log_http_body":true}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := loadWith(t, tc.file, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := tuningConfig(l.Settings()).HttpBodyLogging; got != tc.want {
				t.Fatalf("HttpBodyLogging = %v, want %v", got, tc.want)
			}
		})
	}
}
