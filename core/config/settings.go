// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

// Package config implements the SDK v2 Settings-Spec loader: JSON files (working
// directory, then ~/.accelbyte) keyed by environment slot, AB_* environment variables and
// -AB* command-line arguments, applied in that order on top of the built-in defaults.
package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/internal/urlscheme"
)

// Settings is the fully resolved configuration of one environment slot (Settings-Spec
// keys 1-13). Field names mirror the on-disk snake_case keys.
type Settings struct {
	// 1-3: identity, namespace, OAuth / app identity
	BaseURL            string
	ClientID           string
	ClientSecret       string
	Namespace          string
	PublisherNamespace string // falls back to Namespace when empty (see EffectivePublisherNamespace)
	RedirectURI        string
	AppName            string
	AppVersion         string

	// 4: per-service URL overrides
	ServiceURLs map[string]string

	// 5: HTTP client
	HTTPTimeoutSecs        int
	HTTPConnectTimeoutSecs int
	HTTPRetryMax           int
	HTTPRetryBaseDelayMs   int
	HTTPRetryMaxDelayMs    int
	HTTPRetryJitterFactor  float64
	HTTPEnableCache        bool
	HTTPCacheMaxEntries    int
	HTTPEnableBodyLogging  bool

	// 6: WebSocket client
	WSPingIntervalMs            int
	WSReconnectMaxAttempts      int
	WSReconnectTotalTimeoutSecs int
	WSReconnectBaseDelayMs      int
	WSReconnectMaxDelayMs       int
	WSMassiveOutageThresholdSec int

	// 7: token refresh
	TokenRefreshThreshold   float64
	TokenRefreshMaxRetries  int
	TokenRefreshBaseDelayMs int
	TokenRefreshMaxDelayMs  int

	// 8: telemetry
	TelemetryFlushIntervalSecs           int
	TelemetryPresenceIntervalSecs        int
	TelemetryClientAnalyticsIntervalSecs int
	TelemetryEnablePredefinedEvents      bool
	TelemetryEnableCache                 bool

	// 9: QoS
	QoSLatencyPollIntervalSecs int
	QoSPingTimeoutSecs         float64
	QoSAutoPollDisabled        bool

	// 10: tracing
	TraceIDEnabled   bool
	TraceIDVersion   string
	FlightID         string // empty = generate a UUID at startup (done by the consumer of the setting)
	UserAgentEnabled bool

	// 11: logging
	LogLevel       string
	LogHTTPBody    bool     // alias of HTTPEnableBodyLogging
	LogRedactKeys  []string // extra body keys masked in logged bodies, added to the built-in list

	// 12: server / DS mode
	ServerMode               bool
	DSID                     string
	AMSHeartbeatIntervalSecs int
	StatsDURL                string
	StatsDPort               int
	StatsDMetricIntervalSecs int

	// 13: feature flags
	Flags map[string]bool

	// Environment is the slot these settings were resolved for.
	Environment accelbyte.Environment

	// explicit holds the keys a file, env var or argument set, as opposed to a built-in default.
	explicit map[string]bool
}

// defaults returns the built-in defaults of the Settings-Spec.
func defaults() Settings {
	return Settings{
		AppName: "UnknownApp", AppVersion: "0.0.0",
		ServiceURLs:     map[string]string{},
		HTTPTimeoutSecs: 60, HTTPConnectTimeoutSecs: 10, HTTPRetryMax: 3,
		HTTPRetryBaseDelayMs: 1000, HTTPRetryMaxDelayMs: 30000, HTTPRetryJitterFactor: 0.25,
		HTTPCacheMaxEntries:    512,
		WSPingIntervalMs:       4000,
		WSReconnectMaxAttempts: 10, WSReconnectTotalTimeoutSecs: 60,
		WSReconnectBaseDelayMs: 1000, WSReconnectMaxDelayMs: 30000,
		WSMassiveOutageThresholdSec: 30,
		TokenRefreshThreshold:       0.8, TokenRefreshMaxRetries: 10,
		TokenRefreshBaseDelayMs: 30000, TokenRefreshMaxDelayMs: 3600000,
		TelemetryFlushIntervalSecs: 5, TelemetryPresenceIntervalSecs: 600,
		TelemetryClientAnalyticsIntervalSecs: 10, TelemetryEnableCache: true,
		QoSLatencyPollIntervalSecs: 600, QoSPingTimeoutSecs: 0.6,
		TraceIDEnabled: true, TraceIDVersion: "1", UserAgentEnabled: true,
		LogLevel:                 "Warning",
		AMSHeartbeatIntervalSecs: 15,
		Flags: map[string]bool{
			"auth.allow_global_role_fetch":   true,
			"auth.suppress_get_role_error":   true,
			"http.enable_retry_count_header": false,
			"telemetry.game_standard_events": false,
		},
		Environment: accelbyte.EnvironmentDefault,
	}
}

// EffectivePublisherNamespace returns PublisherNamespace, or Namespace when it is unset.
func (s *Settings) EffectivePublisherNamespace() string {
	if s.PublisherNamespace == "" {
		return s.Namespace
	}
	return s.PublisherNamespace
}

// kind is the value type of a settings key.
type kind int

const (
	kString kind = iota
	kInt
	kFloat
	kBool
	kStringMap
	kBoolMap
	kStringList
)

// key describes one settings key: its snake_case name, type and field.
type key struct {
	name string
	kind kind
	ptr  func(*Settings) any // *string, *int, *float64, *bool, *map[string]string, *map[string]bool or *[]string
}

// keys is the key table; every Settings-Spec key appears exactly once.
var keys = []key{
	{"base_url", kString, func(s *Settings) any { return &s.BaseURL }},
	{"client_id", kString, func(s *Settings) any { return &s.ClientID }},
	{"client_secret", kString, func(s *Settings) any { return &s.ClientSecret }},
	{"namespace", kString, func(s *Settings) any { return &s.Namespace }},
	{"publisher_namespace", kString, func(s *Settings) any { return &s.PublisherNamespace }},
	{"redirect_uri", kString, func(s *Settings) any { return &s.RedirectURI }},
	{"app_name", kString, func(s *Settings) any { return &s.AppName }},
	{"app_version", kString, func(s *Settings) any { return &s.AppVersion }},
	{"service_urls", kStringMap, func(s *Settings) any { return &s.ServiceURLs }},
	{"http_timeout_secs", kInt, func(s *Settings) any { return &s.HTTPTimeoutSecs }},
	{"http_connect_timeout_secs", kInt, func(s *Settings) any { return &s.HTTPConnectTimeoutSecs }},
	{"http_retry_max", kInt, func(s *Settings) any { return &s.HTTPRetryMax }},
	{"http_retry_base_delay_ms", kInt, func(s *Settings) any { return &s.HTTPRetryBaseDelayMs }},
	{"http_retry_max_delay_ms", kInt, func(s *Settings) any { return &s.HTTPRetryMaxDelayMs }},
	{"http_retry_jitter_factor", kFloat, func(s *Settings) any { return &s.HTTPRetryJitterFactor }},
	{"http_enable_cache", kBool, func(s *Settings) any { return &s.HTTPEnableCache }},
	{"http_cache_max_entries", kInt, func(s *Settings) any { return &s.HTTPCacheMaxEntries }},
	{"http_enable_body_logging", kBool, func(s *Settings) any { return &s.HTTPEnableBodyLogging }},
	{"ws_ping_interval_ms", kInt, func(s *Settings) any { return &s.WSPingIntervalMs }},
	{"ws_reconnect_max_attempts", kInt, func(s *Settings) any { return &s.WSReconnectMaxAttempts }},
	{"ws_reconnect_total_timeout_secs", kInt, func(s *Settings) any { return &s.WSReconnectTotalTimeoutSecs }},
	{"ws_reconnect_base_delay_ms", kInt, func(s *Settings) any { return &s.WSReconnectBaseDelayMs }},
	{"ws_reconnect_max_delay_ms", kInt, func(s *Settings) any { return &s.WSReconnectMaxDelayMs }},
	{"ws_massive_outage_threshold_secs", kInt, func(s *Settings) any { return &s.WSMassiveOutageThresholdSec }},
	{"token_refresh_threshold", kFloat, func(s *Settings) any { return &s.TokenRefreshThreshold }},
	{"token_refresh_max_retries", kInt, func(s *Settings) any { return &s.TokenRefreshMaxRetries }},
	{"token_refresh_base_delay_ms", kInt, func(s *Settings) any { return &s.TokenRefreshBaseDelayMs }},
	{"token_refresh_max_delay_ms", kInt, func(s *Settings) any { return &s.TokenRefreshMaxDelayMs }},
	{"telemetry_flush_interval_secs", kInt, func(s *Settings) any { return &s.TelemetryFlushIntervalSecs }},
	{"telemetry_presence_interval_secs", kInt, func(s *Settings) any { return &s.TelemetryPresenceIntervalSecs }},
	{"telemetry_client_analytics_interval_secs", kInt, func(s *Settings) any { return &s.TelemetryClientAnalyticsIntervalSecs }},
	{"telemetry_enable_predefined_events", kBool, func(s *Settings) any { return &s.TelemetryEnablePredefinedEvents }},
	{"telemetry_enable_cache", kBool, func(s *Settings) any { return &s.TelemetryEnableCache }},
	{"qos_latency_poll_interval_secs", kInt, func(s *Settings) any { return &s.QoSLatencyPollIntervalSecs }},
	{"qos_ping_timeout_secs", kFloat, func(s *Settings) any { return &s.QoSPingTimeoutSecs }},
	{"qos_auto_poll_disabled", kBool, func(s *Settings) any { return &s.QoSAutoPollDisabled }},
	{"trace_id_enabled", kBool, func(s *Settings) any { return &s.TraceIDEnabled }},
	{"trace_id_version", kString, func(s *Settings) any { return &s.TraceIDVersion }},
	{"flight_id", kString, func(s *Settings) any { return &s.FlightID }},
	{"user_agent_enabled", kBool, func(s *Settings) any { return &s.UserAgentEnabled }},
	{"log_level", kString, func(s *Settings) any { return &s.LogLevel }},
	{"log_http_body", kBool, func(s *Settings) any { return &s.LogHTTPBody }},
	{"log_redact_keys", kStringList, func(s *Settings) any { return &s.LogRedactKeys }},
	{"server_mode", kBool, func(s *Settings) any { return &s.ServerMode }},
	{"ds_id", kString, func(s *Settings) any { return &s.DSID }},
	{"ams_heartbeat_interval_secs", kInt, func(s *Settings) any { return &s.AMSHeartbeatIntervalSecs }},
	{"statsd_url", kString, func(s *Settings) any { return &s.StatsDURL }},
	{"statsd_port", kInt, func(s *Settings) any { return &s.StatsDPort }},
	{"statsd_metric_interval_secs", kInt, func(s *Settings) any { return &s.StatsDMetricIntervalSecs }},
	{"flags", kBoolMap, func(s *Settings) any { return &s.Flags }},
}

var keyIndex = func() map[string]key {
	m := make(map[string]key, len(keys))
	for _, k := range keys {
		m[k.name] = k
	}
	return m
}()

// envName returns the AB_ variable of a key (base_url -> AB_BASE_URL).
func envName(k string) string { return "AB_" + strings.ToUpper(k) }

// cliName returns the -AB argument name of a key (base_url -> ABbaseUrl).
func cliName(k string) string {
	parts := strings.Split(k, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return "AB" + strings.Join(parts, "")
}

// configErr builds the structured startup error: "ConfigError: <msg>".
func configErr(format string, args ...any) error {
	return &accelbyte.Error{
		Kind:    accelbyte.ErrorKindConfigError,
		Source:  accelbyte.ErrorSourceHTTP,
		Message: "ConfigError: " + fmt.Sprintf(format, args...),
	}
}

// parseScalar converts v (from JSON: string/float64/bool/json.Number, or a string from
// env/CLI) to the field type of k and stores it through ptr.
func apply(k key, s *Settings, v any) error {
	if s.explicit == nil {
		s.explicit = map[string]bool{}
	}
	s.explicit[k.name] = true
	p := k.ptr(s)
	switch k.kind {
	case kString:
		str, ok := v.(string)
		if !ok {
			return configErr("%s must be a string", k.name)
		}
		*(p.(*string)) = str
	case kInt:
		n, ok := toInt(v)
		if !ok {
			return configErr("%s must be an integer", k.name)
		}
		*(p.(*int)) = n
	case kFloat:
		f, ok := toFloat(v)
		if !ok {
			return configErr("%s must be a number", k.name)
		}
		*(p.(*float64)) = f
	case kBool:
		b, ok := toBool(v)
		if !ok {
			return configErr("%s must be a boolean", k.name)
		}
		*(p.(*bool)) = b
	case kStringMap:
		m, ok := v.(map[string]any)
		if !ok {
			return configErr("%s must be an object of strings", k.name)
		}
		dst := *(p.(*map[string]string))
		if dst == nil {
			dst = map[string]string{}
		}
		for mk, mv := range m {
			ms, ok := mv.(string)
			if !ok {
				return configErr("%s.%s must be a string", k.name, mk)
			}
			dst[mk] = ms
		}
		*(p.(*map[string]string)) = dst
	case kStringList:
		list, err := toStringList(v)
		if err != nil {
			return configErr("%s %s", k.name, err)
		}
		*(p.(*[]string)) = list
	case kBoolMap:
		m, ok := v.(map[string]any)
		if !ok {
			return configErr("%s must be an object of booleans", k.name)
		}
		dst := *(p.(*map[string]bool))
		if dst == nil {
			dst = map[string]bool{}
		}
		for mk, mv := range m {
			mb, ok := toBool(mv)
			if !ok {
				return configErr("%s.%s must be a boolean", k.name, mk)
			}
			dst[mk] = mb
		}
		*(p.(*map[string]bool)) = dst
	}
	return nil
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		if x != float64(int(x)) {
			return 0, false
		}
		return int(x), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

// toStringList accepts a JSON array of strings (config file) or a comma-separated string
// (AB_* environment variable, -AB argument). Blank items are dropped.
func toStringList(v any) ([]string, error) {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("must be a list of strings")
			}
			out = append(out, s)
		}
	case string:
		out = strings.Split(x, ",")
	default:
		return nil, fmt.Errorf("must be a list of strings")
	}
	var clean []string
	for _, s := range out {
		if s = strings.TrimSpace(s); s != "" {
			clean = append(clean, s)
		}
	}
	return clean, nil
}

func toBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(x))
		return b, err == nil
	}
	return false, false
}

// allowedLogLevels is the Settings-Spec log_level set, in display order.
var allowedLogLevels = []string{"Verbose", "Debug", "Info", "Warning", "Error", "Off"}

// Validate applies the Settings-Spec validation rules in table order and returns the first
// failure as a "ConfigError: ..." error. A log_level written in another case is normalised.
func (s *Settings) Validate() error {
	switch {
	case s.BaseURL == "":
		return configErr("base_url is required")
	case s.ClientID == "":
		return configErr("client_id is required")
	}
	if err := validateBaseURL(s.BaseURL); err != nil {
		return err
	}
	keys := make([]string, 0, len(s.ServiceURLs))
	for k := range s.ServiceURLs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if urlscheme.NotSecure(s.ServiceURLs[k]) {
			return configErr("insecure scheme is not allowed")
		}
	}
	switch {
	case !(s.TokenRefreshThreshold > 0 && s.TokenRefreshThreshold < 1):
		return configErr("token_refresh_threshold must be between 0 and 1")
	case s.WSReconnectMaxAttempts < 1:
		return configErr("ws_reconnect_max_attempts must be at least 1")
	case s.WSReconnectTotalTimeoutSecs < 1:
		return configErr("ws_reconnect_total_timeout_secs must be at least 1")
	case s.WSReconnectBaseDelayMs <= 0:
		return configErr("ws_reconnect_base_delay_ms must be greater than 0")
	case s.HTTPRetryBaseDelayMs <= 0:
		return configErr("http_retry_base_delay_ms must be greater than 0")
	case s.TokenRefreshBaseDelayMs <= 0:
		return configErr("token_refresh_base_delay_ms must be greater than 0")
	}
	for _, l := range allowedLogLevels {
		if strings.EqualFold(s.LogLevel, l) {
			s.LogLevel = l
			return nil
		}
	}
	return configErr("log_level must be one of: %s", strings.Join(allowedLogLevels, ", "))
}

// validateBaseURL accepts an absolute https URL only. Plain http or ws is an insecure scheme
// for every host (no loopback exception); anything else is not an absolute https URL.
func validateBaseURL(raw string) error {
	scheme, _, ok := urlscheme.Parse(raw)
	switch {
	case ok && scheme == urlscheme.HTTPS:
		return nil
	case ok && (scheme == urlscheme.HTTP || scheme == urlscheme.WS):
		return configErr("insecure scheme is not allowed")
	}
	return configErr("base_url must be an absolute https:// URL")
}
