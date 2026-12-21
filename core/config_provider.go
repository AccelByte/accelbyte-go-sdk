// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package accelbyte

import (
	"strings"
	"sync"
)

// Environment names an environment slot (Settings-Spec "Multi-Environment").
type Environment string

const (
	EnvironmentDefault       Environment = "default"
	EnvironmentDevelopment   Environment = "development"
	EnvironmentCertification Environment = "certification"
	EnvironmentProduction    Environment = "production"
	EnvironmentSandbox       Environment = "sandbox"
	EnvironmentIntegration   Environment = "integration"
	EnvironmentQA            Environment = "qa"
)

// Valid reports whether e is one of the seven known slots.
func (e Environment) Valid() bool {
	switch e {
	case EnvironmentDefault, EnvironmentDevelopment, EnvironmentCertification,
		EnvironmentProduction, EnvironmentSandbox, EnvironmentIntegration, EnvironmentQA:
		return true
	}
	return false
}

// ParseEnvironment maps a slot name (case-insensitive) to an Environment. ok is false for
// an unknown name; an empty name is EnvironmentDefault.
func ParseEnvironment(s string) (env Environment, ok bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return EnvironmentDefault, true
	}
	e := Environment(s)
	return e, e.Valid()
}

// EnvironmentSettings are the identity fields one environment slot may override.
// Empty fields fall through to the default (base) values of Config.
type EnvironmentSettings struct {
	BaseURL            string
	ClientID           string
	ClientSecret       string
	Namespace          string
	PublisherNamespace string
	RedirectURI        string
	GameClientVersion  string
}

// over returns base with every non-empty field of o applied on top.
func (o EnvironmentSettings) over(base EnvironmentSettings) EnvironmentSettings {
	pick := func(v, fallback string) string {
		if v != "" {
			return v
		}
		return fallback
	}
	return EnvironmentSettings{
		BaseURL:            pick(o.BaseURL, base.BaseURL),
		ClientID:           pick(o.ClientID, base.ClientID),
		ClientSecret:       pick(o.ClientSecret, base.ClientSecret),
		Namespace:          pick(o.Namespace, base.Namespace),
		PublisherNamespace: pick(o.PublisherNamespace, base.PublisherNamespace),
		RedirectURI:        pick(o.RedirectURI, base.RedirectURI),
		GameClientVersion:  pick(o.GameClientVersion, base.GameClientVersion),
	}
}

// configView is the default ConfigProvider: the Config field values are the default slot,
// Config.Environments hold per-slot overrides merged on top of it.
type configView struct {
	c *Config

	mu        sync.RWMutex
	env       Environment
	listeners []configListener
}

type configListener struct {
	id string
	fn ConfigListener
}

func newConfigView(c *Config) *configView {
	env := c.Environment
	if env == "" {
		env = EnvironmentDefault
	}
	return &configView{c: c, env: env}
}

// effective returns the settings of the active slot merged onto the default slot.
func (v *configView) effective() EnvironmentSettings {
	v.mu.RLock()
	env := v.env
	v.mu.RUnlock()
	cfg := v.c
	base := EnvironmentSettings{
		BaseURL: cfg.BaseURL, ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret,
		Namespace: cfg.Namespace, PublisherNamespace: cfg.PublisherNamespace,
		RedirectURI: cfg.RedirectURI, GameClientVersion: cfg.GameClientVersion,
	}
	if def, ok := cfg.Environments[EnvironmentDefault]; ok {
		base = def.over(base)
	}
	if env != EnvironmentDefault {
		if slot, ok := cfg.Environments[env]; ok {
			base = slot.over(base)
		}
	}
	return base
}

func (v *configView) BaseURL() string      { return v.effective().BaseURL }
func (v *configView) ClientID() string     { return v.effective().ClientID }
func (v *configView) ClientSecret() string { return v.effective().ClientSecret }
func (v *configView) Namespace() string    { return v.effective().Namespace }
func (v *configView) PublisherNamespace() string {
	e := v.effective()
	if e.PublisherNamespace == "" {
		return e.Namespace
	}
	return e.PublisherNamespace
}
func (v *configView) RedirectURI() string       { return v.effective().RedirectURI }
func (v *configView) GameClientVersion() string { return v.effective().GameClientVersion }
func (v *configView) SDKVersion() string {
	if v.c.SDKVersion != "" {
		return v.c.SDKVersion
	}
	return strings.TrimSpace(Version)
}

// ServiceURLs implements ServiceURLProvider: a copy of Config.ServiceURLs.
func (v *configView) ServiceURLs() map[string]string {
	if len(v.c.ServiceURLs) == 0 {
		return nil
	}
	out := make(map[string]string, len(v.c.ServiceURLs))
	for k, val := range v.c.ServiceURLs {
		out[k] = val
	}
	return out
}

func (v *configView) GetEnvironment() Environment {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.env
}

func (v *configView) SetEnvironment(env Environment) {
	if env == "" {
		env = EnvironmentDefault
	}
	v.mu.Lock()
	v.env = env
	ls := append([]configListener(nil), v.listeners...)
	v.mu.Unlock()
	for _, l := range ls {
		func() {
			defer func() { _ = recover() }() // a listener must not break the switch
			l.fn(v)
		}()
	}
}

func (v *configView) AddConfigListener(id string, fn ConfigListener) {
	if fn == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range v.listeners {
		if v.listeners[i].id == id {
			v.listeners[i].fn = fn
			return
		}
	}
	v.listeners = append(v.listeners, configListener{id: id, fn: fn})
}

func (v *configView) RemoveConfigListener(id string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range v.listeners {
		if v.listeners[i].id == id {
			v.listeners = append(v.listeners[:i], v.listeners[i+1:]...)
			return
		}
	}
}
