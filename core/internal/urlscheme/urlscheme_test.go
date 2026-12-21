// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package urlscheme

import "testing"

func TestInsecure(t *testing.T) {
	plain := func(host string) string { return "http" + "://" + host }
	plainWS := func(host string) string { return "ws" + "://" + host }
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"https remote", "https://iam.example.com", false},
		{"wss remote", "wss://lobby.example.com/ws", false},
		{"plain http remote", plain("iam.example.com"), true},
		{"plain ws remote", plainWS("lobby.example.com/ws"), true},
		{"plain http localhost", plain("localhost:8000"), true},
		{"plain http 127.0.0.1", plain("127.0.0.1:8080/s"), true},
		{"plain http ipv6 loopback", plain("[::1]:8080"), true},
		{"plain ws localhost", plainWS("localhost:5555/watchdog"), true},
		{"plain http localhost prefix host", plain("localhost.evil.io"), true},
		{"unparseable", "://bad", false},
		{"no host", "wss://", false},
		{"other scheme", "ftp://files.example.com", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Insecure(c.raw); got != c.want {
				t.Fatalf("Insecure(%q) = %v, want %v", c.raw, got, c.want)
			}
		})
	}
}

func TestParseLowercasesScheme(t *testing.T) {
	scheme, host, ok := Parse("HTTPS://Iam.Example.com:443/x")
	if !ok || scheme != HTTPS || host != "Iam.Example.com" {
		t.Fatalf("Parse = %q %q %v", scheme, host, ok)
	}
}
