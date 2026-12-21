// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package config_test

import (
	"context"
	"strings"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/config"
)

// fileOpts are the LoadOptions NewClientFromFiles needs for an offline, deterministic run.
func fileOpts(cwd, home string, env map[string]string) []config.LoadOption {
	return []config.LoadOption{config.WithDir(cwd), config.WithHomeDir(home), envOf(env), config.WithArgs(nil)}
}

func TestNewClientFromFilesReadsBothFiles(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://files.example","namespace":"file-ns"}`)
	write(t, cwd, config.OAuthFileName, `{"client_id":"file-cid","client_secret":"file-sec"}`)

	c, err := config.NewClientFromFiles(fileOpts(cwd, home, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if c.BaseURL() != "https://files.example" || c.Config().Namespace() != "file-ns" || c.ClientID() != "file-cid" {
		t.Fatalf("client identity = %q / %q / %q", c.BaseURL(), c.Config().Namespace(), c.ClientID())
	}

	// The default credential manager is wired in: a stored token is readable back.
	if err := c.Credentials().StoreToken(&accelbyte.TokenData{AccessToken: "tok", TokenType: "bearer", ExpiresIn: 3600, IssuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	got, err := c.Credentials().GetToken(context.Background())
	if err != nil || got != "tok" {
		t.Fatalf("GetToken = %q, %v; want the stored token", got, err)
	}
}

func TestNewClientFromFilesEmptyDirIsConfigError(t *testing.T) {
	c, err := config.NewClientFromFiles(fileOpts(t.TempDir(), t.TempDir(), nil)...)
	if c != nil {
		t.Fatal("client must be nil on a load error")
	}
	if err == nil || !strings.HasPrefix(err.Error(), "ConfigError: ") || !strings.Contains(err.Error(), "base_url is required") {
		t.Fatalf("err = %v, want ConfigError containing \"base_url is required\"", err)
	}
}

func TestNewClientFromFilesEnvNamespaceWins(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://files.example","namespace":"file-ns"}`)
	write(t, cwd, config.OAuthFileName, `{"client_id":"file-cid"}`)

	c, err := config.NewClientFromFiles(fileOpts(cwd, home, map[string]string{"AB_NAMESPACE": "env-ns"})...)
	if err != nil {
		t.Fatal(err)
	}
	if c.Config().Namespace() != "env-ns" {
		t.Fatalf("namespace = %q, want env-ns (AB_NAMESPACE beats the JSON)", c.Config().Namespace())
	}
}
