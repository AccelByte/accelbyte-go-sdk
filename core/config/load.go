// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

const (
	// ConfigFileName holds every setting except credentials.
	ConfigFileName = "accelbyte_sdk_config.json"
	// OAuthFileName holds client_id and client_secret only; keep it out of version control.
	OAuthFileName = "accelbyte_sdk_oauth.json"
	// HomeDirName is the per-user search directory under the home directory.
	HomeDirName = ".accelbyte"
)

// slotNames are the keys that make a file slot-keyed rather than flat.
var slotNames = []accelbyte.Environment{
	accelbyte.EnvironmentDefault, accelbyte.EnvironmentDevelopment, accelbyte.EnvironmentCertification,
	accelbyte.EnvironmentProduction, accelbyte.EnvironmentSandbox, accelbyte.EnvironmentIntegration,
	accelbyte.EnvironmentQA,
}

type loadOptions struct {
	dir, homeDir string
	args         []string
	argsSet      bool
	lookupEnv    func(string) (string, bool)
	platform     string
	env          accelbyte.Environment
}

// LoadOption customises Load. The defaults read the real process: working directory,
// ~/.accelbyte, os.Args[1:] and os.LookupEnv.
type LoadOption func(*loadOptions)

// WithDir sets the working directory searched first for the JSON files.
func WithDir(dir string) LoadOption { return func(o *loadOptions) { o.dir = dir } }

// WithHomeDir sets the directory searched second (default: ~/.accelbyte).
func WithHomeDir(dir string) LoadOption { return func(o *loadOptions) { o.homeDir = dir } }

// WithArgs sets the command-line arguments scanned for -AB<camelCase> (default: os.Args[1:]).
func WithArgs(args []string) LoadOption {
	return func(o *loadOptions) { o.args, o.argsSet = args, true }
}

// WithLookupEnv replaces os.LookupEnv, for tests.
func WithLookupEnv(f func(string) (string, bool)) LoadOption {
	return func(o *loadOptions) { o.lookupEnv = f }
}

// WithPlatform selects accelbyte_sdk_oauth_<platform>.json (steam, epic, ps4, ps5, xbox,
// nintendo, ios, android, apple) ahead of accelbyte_sdk_oauth.json.
func WithPlatform(platform string) LoadOption { return func(o *loadOptions) { o.platform = platform } }

// WithEnvironment selects the active slot from code; it beats AB_ENVIRONMENT and
// -ABenvironment.
func WithEnvironment(env accelbyte.Environment) LoadOption {
	return func(o *loadOptions) { o.env = env }
}

// Loaded is the result of Load: the settings of every slot plus the active one.
type Loaded struct {
	active accelbyte.Environment
	slots  map[accelbyte.Environment]*Settings
}

// Settings returns the resolved settings of the active environment slot.
func (l *Loaded) Settings() *Settings { return l.slots[l.active] }

// Environment returns the active slot.
func (l *Loaded) Environment() accelbyte.Environment { return l.active }

// For returns the resolved settings of slot env (defaults merged with that slot), or nil
// when env is not one of the seven slots. It is not validated.
func (l *Loaded) For(env accelbyte.Environment) *Settings { return l.slots[env] }

// ClientOptions returns the options that configure an accelbyte.Client from the loaded
// settings: the default slot becomes the Config field values, every other slot an
// EnvironmentSettings override, and the active slot is selected with WithEnvironment, so
// ConfigProvider.SetEnvironment switches between loaded slots at runtime.
func (l *Loaded) ClientOptions() []accelbyte.Option {
	def := l.slots[accelbyte.EnvironmentDefault]
	slots := map[accelbyte.Environment]accelbyte.EnvironmentSettings{}
	for env, s := range l.slots {
		if env == accelbyte.EnvironmentDefault {
			continue
		}
		slots[env] = identity(s)
	}
	opts := []accelbyte.Option{
		accelbyte.WithBaseURL(def.BaseURL),
		accelbyte.WithClientID(def.ClientID),
		accelbyte.WithClientSecret(def.ClientSecret),
		accelbyte.WithNamespace(def.Namespace),
		accelbyte.WithPublisherNamespace(def.PublisherNamespace),
		accelbyte.WithRedirectURI(def.RedirectURI),
		accelbyte.WithGameClientVersion(def.AppVersion),
		accelbyte.WithAppName(def.AppName),
		accelbyte.WithEnvironments(slots),
		accelbyte.WithEnvironment(l.active),
	}
	return append(opts, tuning(l.Settings())...)
}

// tuning maps the HTTP, retry, token-refresh, WebSocket, cache and logging keys of the active
// slot onto client options. Not mapped: telemetry_*, qos_*, user_agent_enabled, server_mode and
// DS keys, flags (no consumer in core).
func tuning(s *Settings) []accelbyte.Option {
	secs := func(n int) time.Duration { return time.Duration(n) * time.Second }
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	// The loader always resolves token_refresh_max_retries (default 10), so the pointer is
	// always set: an explicit 0 stays 0 (no retries).
	maxRetries := s.TokenRefreshMaxRetries
	opts := []accelbyte.Option{
		accelbyte.WithHttpTimeout(secs(s.HTTPTimeoutSecs)),
		accelbyte.WithHttpConnectTimeout(secs(s.HTTPConnectTimeoutSecs)),
		accelbyte.WithRetrySettings(accelbyte.RetrySettings{
			MaxAttempts: s.HTTPRetryMax, BaseDelay: ms(s.HTTPRetryBaseDelayMs),
			MaxDelay: ms(s.HTTPRetryMaxDelayMs), Jitter: s.HTTPRetryJitterFactor,
		}),
		accelbyte.WithTokenRefreshSettings(accelbyte.TokenRefreshSettings{
			Threshold: s.TokenRefreshThreshold, MaxRetries: &maxRetries,
			BaseDelay: ms(s.TokenRefreshBaseDelayMs), MaxDelay: ms(s.TokenRefreshMaxDelayMs),
		}),
		accelbyte.WithWebSocketSettings(accelbyte.WebSocketSettings{
			PingInterval:          ms(s.WSPingIntervalMs),
			ReconnectMaxAttempts:  s.WSReconnectMaxAttempts,
			ReconnectTotalTimeout: secs(s.WSReconnectTotalTimeoutSecs),
			ReconnectBaseDelay:    ms(s.WSReconnectBaseDelayMs),
			ReconnectMaxDelay:     ms(s.WSReconnectMaxDelayMs),
			MassiveOutage:         secs(s.WSMassiveOutageThresholdSec),
			DSID:                  s.DSID,
			AMSHeartbeatInterval:  secs(s.AMSHeartbeatIntervalSecs),
		}),
		accelbyte.WithServiceURLs(s.ServiceURLs),
		accelbyte.WithCacheEnabled(s.HTTPEnableCache),
		accelbyte.WithHttpLogging(s.HTTPEnableBodyLogging || s.LogHTTPBody),
		accelbyte.WithHttpBodyLogging(s.HTTPEnableBodyLogging || s.LogHTTPBody),
		accelbyte.WithLogRedactKeys(s.LogRedactKeys...),
		accelbyte.WithTraceIDEnabled(s.TraceIDEnabled),
		accelbyte.WithTraceIDVersion(s.TraceIDVersion),
		accelbyte.WithFlightID(s.FlightID), // empty: NewClient generates a UUID v4
	}
	if lvl, ok := parseLogLevel(s.LogLevel); ok {
		opts = append(opts, accelbyte.WithLogLevel(lvl))
	}
	return opts
}

// parseLogLevel maps the Settings-Spec log_level names (Verbose/Debug/Info/Warning/Error/Off,
// case-insensitive) to a LogLevel; ok is false for an unknown name.
func parseLogLevel(name string) (accelbyte.LogLevel, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "verbose", "trace":
		return accelbyte.LogLevelTrace, true
	case "debug":
		return accelbyte.LogLevelDebug, true
	case "info":
		return accelbyte.LogLevelInfo, true
	case "warning", "warn":
		return accelbyte.LogLevelWarn, true
	case "error":
		return accelbyte.LogLevelError, true
	case "off":
		return accelbyte.LogLevelOff, true
	}
	return 0, false
}

// NewClient builds a client from the loaded settings; extra options are applied after them.
func (l *Loaded) NewClient(extra ...accelbyte.Option) *accelbyte.Client {
	return accelbyte.NewClient(append(l.ClientOptions(), extra...)...)
}

// NewClientFromFiles is Load followed by Loaded.NewClient: it reads accelbyte_sdk_config.json and
// accelbyte_sdk_oauth.json (working directory, then ~/.accelbyte), applies AB_* environment
// overrides and builds a client. Load errors are returned unchanged ("ConfigError: ...").
// The client gets the default in-memory credential manager that NewClient installs, which
// refreshes tokens in the background and honours the token_refresh_* settings.
func NewClientFromFiles(opts ...LoadOption) (*accelbyte.Client, error) {
	l, err := Load(opts...)
	if err != nil {
		return nil, err
	}
	return l.NewClient(), nil
}

func identity(s *Settings) accelbyte.EnvironmentSettings {
	return accelbyte.EnvironmentSettings{
		BaseURL: s.BaseURL, ClientID: s.ClientID, ClientSecret: s.ClientSecret,
		Namespace: s.Namespace, PublisherNamespace: s.PublisherNamespace,
		RedirectURI: s.RedirectURI, GameClientVersion: s.AppVersion,
	}
}

// Load reads the settings. Order, low to high: built-in defaults, JSON file (active slot
// merged onto "default"), AB_<UPPER_SNAKE> environment variables, -AB<camelCase> arguments.
// Missing files are fine. The active slot is validated; a failure is a "ConfigError: ..."
// *accelbyte.Error. Unknown keys are ignored.
//
// The active slot comes from WithEnvironment, else -ABenvironment, else AB_ENVIRONMENT, else
// "default" (the Settings-Spec lists the three sources without saying which wins; later,
// more explicit sources win, matching the value override order).
func Load(opts ...LoadOption) (*Loaded, error) {
	o := &loadOptions{lookupEnv: os.LookupEnv}
	for _, f := range opts {
		f(o)
	}
	if o.dir == "" {
		o.dir, _ = os.Getwd()
	}
	if o.homeDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			o.homeDir = filepath.Join(h, HomeDirName)
		}
	}
	if !o.argsSet {
		o.args = os.Args[1:]
	}

	cfgSlots, err := readSlots(o, ConfigFileName, nil)
	if err != nil {
		return nil, err
	}
	var oauthSlots map[accelbyte.Environment]map[string]any
	oauthKeys := map[string]bool{"client_id": true, "client_secret": true}
	if o.platform != "" {
		oauthSlots, err = readSlots(o, "accelbyte_sdk_oauth_"+strings.ToLower(o.platform)+".json", oauthKeys)
		if err != nil {
			return nil, err
		}
	}
	if oauthSlots == nil {
		if oauthSlots, err = readSlots(o, OAuthFileName, oauthKeys); err != nil {
			return nil, err
		}
	}

	envOverlay := map[string]any{}
	for _, k := range keys {
		if v, ok := o.lookupEnv(envName(k.name)); ok {
			envOverlay[k.name] = v
		}
	}
	cliOverlay := parseArgs(o.args)

	active := accelbyte.EnvironmentDefault
	pick := func(name string, v any, ok bool) error {
		if !ok {
			return nil
		}
		s, _ := v.(string)
		e, valid := accelbyte.ParseEnvironment(s)
		if !valid {
			return configErr("%s must be one of: %s", name, slotList())
		}
		active = e
		return nil
	}
	if v, ok := o.lookupEnv("AB_ENVIRONMENT"); ok {
		if err := pick("environment", v, true); err != nil {
			return nil, err
		}
	}
	if v, ok := cliOverlay["environment"]; ok {
		if err := pick("environment", v, true); err != nil {
			return nil, err
		}
	}
	if o.env != "" {
		if !o.env.Valid() {
			return nil, configErr("environment must be one of: %s", slotList())
		}
		active = o.env
	}

	l := &Loaded{active: active, slots: map[accelbyte.Environment]*Settings{}}
	for _, env := range slotNames {
		s := defaults()
		s.Environment = env
		for _, layer := range []map[string]any{
			cfgSlots[accelbyte.EnvironmentDefault], oauthSlots[accelbyte.EnvironmentDefault],
			slotOf(cfgSlots, env), slotOf(oauthSlots, env),
			envOverlay, cliOverlay,
		} {
			if err := applyLayer(&s, layer); err != nil {
				return nil, err
			}
		}
		l.slots[env] = &s
	}
	if err := l.Settings().Validate(); err != nil {
		return nil, err
	}
	return l, nil
}

func slotOf(m map[accelbyte.Environment]map[string]any, env accelbyte.Environment) map[string]any {
	if env == accelbyte.EnvironmentDefault {
		return nil
	}
	return m[env]
}

func slotList() string {
	names := make([]string, len(slotNames))
	for i, e := range slotNames {
		names[i] = string(e)
	}
	return strings.Join(names, ", ")
}

// applyLayer applies every known key present in layer onto s; unknown keys are ignored.
func applyLayer(s *Settings, layer map[string]any) error {
	for name, v := range layer {
		k, ok := keyIndex[name]
		if !ok {
			continue
		}
		if str, isStr := v.(string); isStr && (k.kind == kStringMap || k.kind == kBoolMap) {
			var obj map[string]any // env/CLI carry maps as a JSON object string
			if err := json.Unmarshal([]byte(str), &obj); err != nil {
				return configErr("%s must be a JSON object", name)
			}
			v = obj
		}
		if err := apply(k, s, v); err != nil {
			return err
		}
	}
	return nil
}

// readSlots finds name (working directory, then the home directory; first hit wins), parses
// it and splits it into slots. Missing file: nil, nil. only, when non-nil, restricts the keys
// kept. A file without slot keys is treated as the whole "default" slot.
func readSlots(o *loadOptions, name string, only map[string]bool) (map[accelbyte.Environment]map[string]any, error) {
	for _, dir := range []string{o.dir, o.homeDir} {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, configErr("cannot read %s: %v", path, err)
		}
		var top map[string]any
		if err := json.Unmarshal(data, &top); err != nil {
			return nil, configErr("%s is not valid JSON: %v", path, err)
		}
		out := map[accelbyte.Environment]map[string]any{}
		slotted := false
		for _, env := range slotNames {
			if obj, ok := top[string(env)].(map[string]any); ok {
				out[env] = filterKeys(obj, only)
				slotted = true
			}
		}
		if !slotted {
			out[accelbyte.EnvironmentDefault] = filterKeys(top, only)
		}
		return out, nil
	}
	return nil, nil
}

func filterKeys(m map[string]any, only map[string]bool) map[string]any {
	if only == nil {
		return m
	}
	out := map[string]any{}
	for k, v := range m {
		if only[k] {
			out[k] = v
		}
	}
	return out
}

// parseArgs extracts -AB<camelCase>[=value] arguments (one or two dashes). The value may be
// the next argument; a bare boolean flag means true. The result is keyed by snake_case name,
// plus "environment". Arguments that are not -AB* are ignored.
func parseArgs(args []string) map[string]any {
	byCLI := map[string]key{}
	for _, k := range keys {
		byCLI[strings.ToLower(cliName(k.name))] = k
	}
	out := map[string]any{}
	for i := 0; i < len(args); i++ {
		a := strings.TrimLeft(args[i], "-")
		if len(a) == len(args[i]) || !strings.HasPrefix(a, "AB") {
			continue
		}
		name, val, hasVal := strings.Cut(a, "=")
		lname := strings.ToLower(name)
		target := "environment"
		var k key
		isEnv := lname == "abenvironment"
		if !isEnv {
			var ok bool
			if k, ok = byCLI[lname]; !ok {
				continue
			}
			target = k.name
		}
		if !hasVal {
			boolFlag := !isEnv && k.kind == kBool
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				if _, err := strconv.ParseBool(args[i+1]); !boolFlag || err == nil {
					val, hasVal = args[i+1], true
					i++
				}
			}
			if !hasVal {
				val = "true"
			}
		}
		out[target] = val
	}
	return out
}
