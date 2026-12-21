// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package config_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/config"
)

func TestSettingsMapTraceAndFlight(t *testing.T) {
	var hdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hdr = r.Header.Clone() }))
	defer srv.Close()

	cases := []struct {
		name, cfg  string
		wantTrace  string // regexp, "" = header absent
		wantFlight string // "" = any generated UUID
	}{
		{"defaults", `{"base_url":"https://x.example"}`, `^Root=1-[0-9a-f]{8}-[0-9a-f]{24}$`, ""},
		{"overrides", `{"base_url":"https://x.example","trace_id_version":"3","flight_id":"fl-1"}`, `^Root=3-[0-9a-f]{8}-[0-9a-f]{24}$`, "fl-1"},
		{"disabled", `{"base_url":"https://x.example","trace_id_enabled":false}`, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd, home := t.TempDir(), t.TempDir()
			write(t, cwd, config.ConfigFileName, tc.cfg)
			write(t, cwd, config.OAuthFileName, oauthCfg)
			l, err := load(t, cwd, home, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			c := l.NewClient(accelbyte.WithBaseURL(srv.URL))
			if _, err := c.Dispatch(context.Background(), &accelbyte.Request{Method: "GET", Path: "/", Auth: accelbyte.AuthNone}); err != nil {
				t.Fatal(err)
			}
			trace := hdr.Get("X-Amzn-Trace-Id")
			if tc.wantTrace == "" {
				if trace != "" {
					t.Fatalf("trace sent: %q", trace)
				}
			} else if !regexp.MustCompile(tc.wantTrace).MatchString(trace) {
				t.Fatalf("trace %q !~ %s", trace, tc.wantTrace)
			}
			fl := hdr.Get("x-flight-id")
			if tc.wantFlight != "" && fl != tc.wantFlight {
				t.Fatalf("flight %q want %q", fl, tc.wantFlight)
			}
			if tc.wantFlight == "" && !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(fl) {
				t.Fatalf("flight %q not a generated uuid", fl)
			}
		})
	}
}
