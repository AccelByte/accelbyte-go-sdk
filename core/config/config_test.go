// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package config_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/config"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func envOf(m map[string]string) config.LoadOption {
	return config.WithLookupEnv(func(k string) (string, bool) { v, ok := m[k]; return v, ok })
}

func load(t *testing.T, cwd, home string, env map[string]string, args []string, extra ...config.LoadOption) (*config.Loaded, error) {
	t.Helper()
	opts := append([]config.LoadOption{config.WithDir(cwd), config.WithHomeDir(home), envOf(env), config.WithArgs(args)}, extra...)
	return config.Load(opts...)
}

const flatCfg = `{"base_url":"https://x.example","namespace":"game","unknown_key":1,"http_retry_max":5}`
const oauthCfg = `{"client_id":"cid","client_secret":"sec","base_url":"https://ignored.example"}`

func TestLoadFlatFilesAndDefaults(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, flatCfg)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	l, err := load(t, cwd, home, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := l.Settings()
	if s.BaseURL != "https://x.example" || s.ClientID != "cid" || s.ClientSecret != "sec" || s.Namespace != "game" {
		t.Fatalf("identity wrong: %+v", s)
	}
	if s.HTTPRetryMax != 5 || s.HTTPTimeoutSecs != 60 || s.AppName != "UnknownApp" || s.LogLevel != "Warning" ||
		s.TokenRefreshThreshold != 0.8 || s.WSPingIntervalMs != 4000 || !s.Flags["auth.allow_global_role_fetch"] {
		t.Fatalf("defaults/overrides wrong: %+v", s)
	}
	if s.EffectivePublisherNamespace() != "game" {
		t.Fatal("publisher_namespace must fall back to namespace")
	}
}

func TestLoadSearchPathCwdBeforeHome(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, home, config.ConfigFileName, `{"base_url":"https://home.example"}`)
	write(t, home, config.OAuthFileName, oauthCfg)
	l, err := load(t, cwd, home, nil, nil)
	if err != nil || l.Settings().BaseURL != "https://home.example" {
		t.Fatalf("home fallback: %v %+v", err, l)
	}
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://cwd.example"}`)
	l, err = load(t, cwd, home, nil, nil)
	if err != nil || l.Settings().BaseURL != "https://cwd.example" {
		t.Fatalf("cwd must win: %v %+v", err, l)
	}
}

func TestLoadSlotMergeAndSwitching(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{
	  "default": {"base_url":"https://default.example","namespace":"game","flags":{"mygame.x":true}},
	  "production": {"base_url":"https://prod.example","flags":{"mygame.y":true}}
	}`)
	write(t, cwd, config.OAuthFileName, `{"default":{"client_id":"cid","client_secret":"sec"},"production":{"client_secret":"prod-sec"}}`)

	l, err := load(t, cwd, home, nil, nil)
	if err != nil || l.Environment() != accelbyte.EnvironmentDefault {
		t.Fatalf("default load: %v", err)
	}
	prod := l.For(accelbyte.EnvironmentProduction)
	if prod.BaseURL != "https://prod.example" || prod.Namespace != "game" || prod.ClientID != "cid" ||
		prod.ClientSecret != "prod-sec" || !prod.Flags["mygame.x"] || !prod.Flags["mygame.y"] {
		t.Fatalf("slot must merge onto default and win conflicts: %+v", prod)
	}

	c := l.NewClient()
	if c.BaseURL() != "https://default.example" {
		t.Fatalf("client base = %q", c.BaseURL())
	}
	c.Config().SetEnvironment(accelbyte.EnvironmentProduction)
	if c.BaseURL() != "https://prod.example" || c.ClientSecret() != "prod-sec" || c.Config().ClientID() != "cid" {
		t.Fatalf("client after SetEnvironment: %q %q", c.BaseURL(), c.ClientSecret())
	}

	// env var selects the slot; code beats CLI beats env.
	l, err = load(t, cwd, home, map[string]string{"AB_ENVIRONMENT": "production"}, nil)
	if err != nil || l.Environment() != accelbyte.EnvironmentProduction || l.Settings().BaseURL != "https://prod.example" {
		t.Fatalf("AB_ENVIRONMENT: %v", err)
	}
	l, err = load(t, cwd, home, map[string]string{"AB_ENVIRONMENT": "production"}, []string{"-ABenvironment=default"})
	if err != nil || l.Environment() != accelbyte.EnvironmentDefault {
		t.Fatalf("CLI must beat env: %v", err)
	}
	l, err = load(t, cwd, home, map[string]string{"AB_ENVIRONMENT": "production"}, []string{"-ABenvironment=default"},
		config.WithEnvironment(accelbyte.EnvironmentProduction))
	if err != nil || l.Environment() != accelbyte.EnvironmentProduction {
		t.Fatalf("code must beat CLI: %v", err)
	}
	if _, err = load(t, cwd, home, map[string]string{"AB_ENVIRONMENT": "moon"}, nil); err == nil ||
		!strings.HasPrefix(err.Error(), "ConfigError: environment must be one of: default, development") {
		t.Fatalf("bad slot error = %v", err)
	}
}

func TestOverrideOrderFileEnvCLI(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://file.example","namespace":"file-ns","app_name":"file-app"}`)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	env := map[string]string{"AB_BASE_URL": "https://env.example", "AB_NAMESPACE": "env-ns", "AB_HTTP_RETRY_MAX": "7", "AB_SERVER_MODE": "true"}
	args := []string{"app.exe", "-ABbaseUrl=https://cli.example", "--ABhttpEnableCache", "-ABlogLevel", "debug", "-ABnamespace", "cli-ns", "other"}
	l, err := load(t, cwd, home, env, args)
	if err != nil {
		t.Fatal(err)
	}
	s := l.Settings()
	if s.BaseURL != "https://cli.example" || s.Namespace != "cli-ns" || s.AppName != "file-app" ||
		s.HTTPRetryMax != 7 || !s.ServerMode || !s.HTTPEnableCache || s.LogLevel != "Debug" {
		t.Fatalf("override order wrong: %+v", s)
	}
}

func TestEnvAndCLIMapsAndNoFiles(t *testing.T) {
	env := map[string]string{
		"AB_BASE_URL": "https://localhost:8000", "AB_CLIENT_ID": "i", "AB_CLIENT_SECRET": "s",
		"AB_SERVICE_URLS": `{"iam":"https://iam.internal/"}`, "AB_FLAGS": `{"mygame.f":true}`,
	}
	l, err := load(t, t.TempDir(), t.TempDir(), env, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := l.Settings()
	if s.ServiceURLs["iam"] != "https://iam.internal/" || !s.Flags["mygame.f"] || !s.Flags["auth.suppress_get_role_error"] {
		t.Fatalf("maps wrong: %+v %+v", s.ServiceURLs, s.Flags)
	}
}

func TestPerPlatformOAuthFile(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, flatCfg)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	write(t, cwd, "accelbyte_sdk_oauth_steam.json", `{"client_id":"steam-cid","client_secret":"steam-sec"}`)
	l, err := load(t, cwd, home, nil, nil, config.WithPlatform("Steam"))
	if err != nil || l.Settings().ClientID != "steam-cid" {
		t.Fatalf("platform oauth: %v", err)
	}
	l, err = load(t, cwd, home, nil, nil, config.WithPlatform("epic")) // no epic file: fall back
	if err != nil || l.Settings().ClientID != "cid" {
		t.Fatalf("platform fallback: %v", err)
	}
}

func TestValidationMessages(t *testing.T) {
	good := map[string]string{"AB_BASE_URL": "https://x", "AB_CLIENT_ID": "i", "AB_CLIENT_SECRET": "s"}
	with := func(over map[string]string, drop string) map[string]string {
		m := map[string]string{}
		for k, v := range good {
			if k != drop {
				m[k] = v
			}
		}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"no base_url", with(nil, "AB_BASE_URL"), "ConfigError: base_url is required"},
		{"no client_id", with(nil, "AB_CLIENT_ID"), "ConfigError: client_id is required"},
		{"relative base_url", with(map[string]string{"AB_BASE_URL": "x.example"}, ""), "ConfigError: base_url must be an absolute https:// URL"},
		{"plain http remote base_url", with(map[string]string{"AB_BASE_URL": "http" + "://iam.example.com"}, ""), "ConfigError: insecure scheme is not allowed"},
		{"plain ws remote base_url", with(map[string]string{"AB_BASE_URL": "ws" + "://lobby.example.com"}, ""), "ConfigError: insecure scheme is not allowed"},
		{"ftp base_url", with(map[string]string{"AB_BASE_URL": "ftp://files.example.com"}, ""), "ConfigError: base_url must be an absolute https:// URL"},
		{"plain http remote service override", with(map[string]string{"AB_SERVICE_URLS": `{"iam":"` + "http" + `://iam.internal"}`}, ""), "ConfigError: insecure scheme is not allowed"},
		{"ftp service override", with(map[string]string{"AB_SERVICE_URLS": `{"iam":"ftp://iam.internal"}`}, ""), "ConfigError: insecure scheme is not allowed"},
		{"file service override", with(map[string]string{"AB_SERVICE_URLS": `{"iam":"file:///etc/x"}`}, ""), "ConfigError: insecure scheme is not allowed"},
		{"reconnect base delay zero", with(map[string]string{"AB_WS_RECONNECT_BASE_DELAY_MS": "0"}, ""), "ConfigError: ws_reconnect_base_delay_ms must be greater than 0"},
		{"retry base delay zero", with(map[string]string{"AB_HTTP_RETRY_BASE_DELAY_MS": "0"}, ""), "ConfigError: http_retry_base_delay_ms must be greater than 0"},
		{"reconnect attempts zero", with(map[string]string{"AB_WS_RECONNECT_MAX_ATTEMPTS": "0"}, ""), "ConfigError: ws_reconnect_max_attempts must be at least 1"},
		{"reconnect attempts negative", with(map[string]string{"AB_WS_RECONNECT_MAX_ATTEMPTS": "-1"}, ""), "ConfigError: ws_reconnect_max_attempts must be at least 1"},
		{"reconnect total zero", with(map[string]string{"AB_WS_RECONNECT_TOTAL_TIMEOUT_SECS": "0"}, ""), "ConfigError: ws_reconnect_total_timeout_secs must be at least 1"},
		{"threshold high", with(map[string]string{"AB_TOKEN_REFRESH_THRESHOLD": "1"}, ""), "ConfigError: token_refresh_threshold must be between 0 and 1"},
		{"threshold zero", with(map[string]string{"AB_TOKEN_REFRESH_THRESHOLD": "0"}, ""), "ConfigError: token_refresh_threshold must be between 0 and 1"},
		{"log level", with(map[string]string{"AB_LOG_LEVEL": "Loud"}, ""), "ConfigError: log_level must be one of: Verbose, Debug, Info, Warning, Error, Off"},
		{"bad int", with(map[string]string{"AB_HTTP_RETRY_MAX": "many"}, ""), "ConfigError: http_retry_max must be an integer"},
	}
	for _, tc := range cases {
		_, err := load(t, t.TempDir(), t.TempDir(), tc.env, nil)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
			continue
		}
		var e *accelbyte.Error
		if !errorsAs(err, &e) || e.Kind != accelbyte.ErrorKindConfigError {
			t.Errorf("%s: want ErrorKindConfigError, got %v", tc.name, err)
		}
	}
	// invalid JSON is a ConfigError too
	cwd := t.TempDir()
	write(t, cwd, config.ConfigFileName, `{not json`)
	if _, err := load(t, cwd, t.TempDir(), good, nil); err == nil || !strings.HasPrefix(err.Error(), "ConfigError: ") {
		t.Fatalf("invalid JSON err = %v", err)
	}
}

func errorsAs(err error, target **accelbyte.Error) bool {
	e, ok := err.(*accelbyte.Error)
	if ok {
		*target = e
	}
	return ok
}

func TestClientOptionsWireTuningKeys(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","namespace":"game",
		"http_retry_max":1,"http_retry_base_delay_ms":1,"http_retry_max_delay_ms":5,"http_retry_jitter_factor":0,
		"ws_ping_interval_ms":1234,"ws_reconnect_max_attempts":7,"ws_reconnect_base_delay_ms":50,
		"ws_massive_outage_threshold_secs":9,"http_enable_cache":true}`)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	l, err := load(t, cwd, home, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	c := l.NewClient(accelbyte.WithBaseURL(srv.URL))
	if _, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/", Auth: accelbyte.AuthNone}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 { // http_retry_max=1: first try + 1 retry
		t.Fatalf("calls = %d, want 2 (http_retry_max honoured)", calls)
	}
	ws := c.WebSocketSettings()
	if ws == nil || ws.PingInterval != 1234*time.Millisecond || ws.ReconnectMaxAttempts != 7 ||
		ws.ReconnectBaseDelay != 50*time.Millisecond || ws.MassiveOutage != 9*time.Second {
		t.Fatalf("ws settings not wired: %+v", ws)
	}
	c.CacheManager().Set("k", []byte("v"), time.Minute)
	if !c.CacheManager().Has("k") {
		t.Fatal("http_enable_cache must install an in-memory CacheManager")
	}
}

func TestClientOptionsWireLogLevel(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","log_level":"Error"}`)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	l, err := load(t, cwd, home, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	lg := &levelLogger{}
	l.NewClient(accelbyte.WithLogger(lg))
	if !lg.set || lg.level != accelbyte.LogLevelError {
		t.Fatalf("log_level not applied to LevelController logger: %+v", lg)
	}
}

type levelLogger struct {
	level accelbyte.LogLevel
	set   bool
}

func (*levelLogger) Info(string, ...accelbyte.LogField)  {}
func (*levelLogger) Debug(string, ...accelbyte.LogField) {}
func (*levelLogger) Warn(string, ...accelbyte.LogField)  {}
func (*levelLogger) Error(string, ...accelbyte.LogField) {}
func (*levelLogger) Trace(string, ...accelbyte.LogField) {}
func (l *levelLogger) SetLevel(v accelbyte.LogLevel)     { l.level, l.set = v, true }
func (l *levelLogger) Level() accelbyte.LogLevel         { return l.level }

func TestClientOptionsHttpTimeout(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","http_timeout_secs":1,"http_retry_max":0}`)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	l, err := load(t, cwd, home, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer srv.Close()
	c := l.NewClient(accelbyte.WithBaseURL(srv.URL))
	start := time.Now()
	_, err = c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/", Auth: accelbyte.AuthNone})
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("http_timeout_secs=1 must bound the call; err=%v after %v", err, time.Since(start))
	}
}

func TestServiceURLsReachTheClient(t *testing.T) {
	env := map[string]string{
		"AB_BASE_URL": "https://x.io", "AB_CLIENT_ID": "i", "AB_CLIENT_SECRET": "s",
		"AB_SERVICE_URLS": `{"iam":"https://iam.internal/"}`,
	}
	l, err := load(t, t.TempDir(), t.TempDir(), env, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := l.NewClient()
	if got := c.ResolveServiceURL("https://x.io/iam/v3/a", false); got != "https://iam.internal/v3/a" {
		t.Fatalf("got %q", got)
	}
	if got := c.ResolveServiceURL("https://x.io/basic/v1/a", false); got != "https://x.io/basic/v1/a" {
		t.Fatalf("got %q", got)
	}
}

func TestClientPolicyFromLoadedSettings(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cfg          string
		attempts     int
		base, maxDel time.Duration
	}{
		{"defaults", `{}`, 10, time.Second, 30 * time.Second},
		{"explicit 3", `{"ws_reconnect_max_attempts":3}`, 3, time.Second, 30 * time.Second},
		{"explicit 1 minimum", `{"ws_reconnect_max_attempts":1}`, 1, time.Second, 30 * time.Second},
		{"explicit delays", `{"ws_reconnect_base_delay_ms":50,"ws_reconnect_max_delay_ms":700}`, 10, 50 * time.Millisecond, 700 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, home := t.TempDir(), t.TempDir()
			write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","namespace":"game",`+tc.cfg[1:])
			if tc.cfg == `{}` {
				write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","namespace":"game"}`)
			}
			write(t, cwd, config.OAuthFileName, oauthCfg)
			l, err := load(t, cwd, home, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			def := ws.ClientDefaultPolicy()
			got := ws.PolicyFromSettings(def, l.NewClient().WebSocketSettings())
			if got.MaxAttempts != tc.attempts || got.BaseDelay != tc.base || got.MaxDelay != tc.maxDel ||
				got.Jitter != def.Jitter || len(got.CodeActions) != 4 {
				t.Fatalf("policy = %+v", got)
			}
			// a server service takes the same budget from the settings; it only drops the stop codes
			srv := ws.PolicyFromSettings(ws.ServerDefaultPolicy(), l.NewClient().WebSocketSettings())
			if srv.MaxAttempts != tc.attempts || srv.TotalTimeout != time.Minute || len(srv.CodeActions) != 0 {
				t.Fatalf("server policy = %+v", srv)
			}
		})
	}
}

func TestServerPolicyFollowsExplicitReconnectSettings(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cfg          string
		attempts     int
		base, maxDel time.Duration
	}{
		{"unset keeps the 10 attempt default", `"base_url":"https://x.example"`, 10, time.Second, 30 * time.Second},
		{"explicit max attempts 3", `"ws_reconnect_max_attempts":3`, 3, time.Second, 30 * time.Second},
		{"explicit base and max delay", `"ws_reconnect_base_delay_ms":50,"ws_reconnect_max_delay_ms":700`, 10, 50 * time.Millisecond, 700 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd, home := t.TempDir(), t.TempDir()
			write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","namespace":"game",`+tc.cfg+`}`)
			write(t, cwd, config.OAuthFileName, oauthCfg)
			l, err := load(t, cwd, home, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := ws.PolicyFromSettings(ws.ServerDefaultPolicy(), l.NewClient().WebSocketSettings())
			if got.MaxAttempts != tc.attempts || got.BaseDelay != tc.base || got.MaxDelay != tc.maxDel || len(got.CodeActions) != 0 {
				t.Fatalf("server policy = %+v", got)
			}
		})
	}
}

func TestReconnectDefaultsAreTenAttemptsSixtySeconds(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","namespace":"game"}`)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	l, err := load(t, cwd, home, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := l.Settings()
	if s.WSReconnectMaxAttempts != 10 || s.WSReconnectTotalTimeoutSecs != 60 {
		t.Fatalf("defaults = %d / %d", s.WSReconnectMaxAttempts, s.WSReconnectTotalTimeoutSecs)
	}
	ws := l.NewClient().WebSocketSettings()
	if ws == nil || ws.ReconnectTotalTimeout != time.Minute {
		t.Fatalf("ws settings = %+v", ws)
	}
}

func TestBaseURLSchemeRules(t *testing.T) {
	// Plain schemes are built from parts; there is no loopback exception.
	plain := func(host string) string { return "http" + "://" + host }
	plainWS := func(host string) string { return "ws" + "://" + host }
	for _, tc := range []struct {
		name string
		base string
		ok   bool
	}{
		{"https accepted", "https://iam.example.com", true},
		{"https localhost accepted", "https://localhost:8000", true},
		{"remote plain http rejected", plain("iam.example.com"), false},
		{"127.0.0.1 plain http rejected", plain("127.0.0.1:8000"), false},
		{"localhost plain http rejected", plain("localhost:8000"), false},
		{"ipv6 loopback plain http rejected", plain("[::1]:8000"), false},
		{"localhost plain ws rejected", plainWS("localhost:8000"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"AB_BASE_URL": tc.base, "AB_CLIENT_ID": "i", "AB_CLIENT_SECRET": "s"}
			_, err := load(t, t.TempDir(), t.TempDir(), env, nil)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if !tc.ok && !strings.Contains(err.Error(), "insecure scheme is not allowed") {
				t.Fatalf("err = %v, want the insecure scheme ConfigError", err)
			}
		})
	}
}

func TestDsIdAndHeartbeatSettingsReachTheClient(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{"base_url":"https://x.example","namespace":"game","ds_id":"ds_cfg","ams_heartbeat_interval_secs":7}`)
	write(t, cwd, config.OAuthFileName, oauthCfg)
	l, err := load(t, cwd, home, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := l.NewClient().WebSocketSettings()
	if s == nil || s.DSID != "ds_cfg" || s.AMSHeartbeatInterval != 7*time.Second {
		t.Fatalf("settings = %+v", s)
	}
}

func TestIntegrationSlotSelectedAndMergedOntoDefault(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.ConfigFileName, `{
	  "default": {"base_url":"https://default.example","namespace":"game"},
	  "integration": {"base_url":"https://integration.example"}
	}`)
	write(t, cwd, config.OAuthFileName, `{"default":{"client_id":"cid","client_secret":"sec"},"integration":{"client_secret":"int-sec"}}`)

	l, err := load(t, cwd, home, map[string]string{"AB_ENVIRONMENT": "integration"}, nil)
	if err != nil || l.Environment() != accelbyte.EnvironmentIntegration {
		t.Fatalf("AB_ENVIRONMENT=integration: %v %v", err, l.Environment())
	}
	s := l.Settings()
	if s.BaseURL != "https://integration.example" || s.Namespace != "game" || s.ClientID != "cid" || s.ClientSecret != "int-sec" {
		t.Fatalf("integration slot must merge onto default and win conflicts: %+v", s)
	}

	l, err = load(t, cwd, home, nil, []string{"-ABenvironment=integration"})
	if err != nil || l.Environment() != accelbyte.EnvironmentIntegration {
		t.Fatalf("-ABenvironment=integration: %v", err)
	}

	c := l.NewClient()
	if c.BaseURL() != "https://integration.example" {
		t.Fatalf("client base = %q", c.BaseURL())
	}
	c.Config().SetEnvironment(accelbyte.EnvironmentDefault)
	if c.BaseURL() != "https://default.example" {
		t.Fatalf("after switch to default: %q", c.BaseURL())
	}
	c.Config().SetEnvironment(accelbyte.EnvironmentIntegration)
	if c.BaseURL() != "https://integration.example" || c.ClientSecret() != "int-sec" {
		t.Fatalf("after SetEnvironment(integration): %q %q", c.BaseURL(), c.ClientSecret())
	}
}

// client_secret is optional: a public client (empty secret) loads.
func TestEmptyClientSecretLoadsAsPublicClient(t *testing.T) {
	cwd, home := t.TempDir(), t.TempDir()
	write(t, cwd, config.OAuthFileName, `{"client_id":"cid"}`)
	l, err := load(t, cwd, home, map[string]string{"AB_BASE_URL": "https://x.example"}, nil)
	if err != nil {
		t.Fatalf("public client (no client_secret) must load: %v", err)
	}
	if s := l.Settings(); s.ClientID != "cid" || s.ClientSecret != "" {
		t.Fatalf("identity wrong: %+v", s)
	}
}
