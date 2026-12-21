// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package ws

import "testing"

func TestRedactURLDropsQuery(t *testing.T) {
	full := "wss://lobby.example/ws?token=secret&ns=game"
	got := redactURL("failed to dial "+full+": refused", full)
	want := "failed to dial wss://lobby.example/ws?<redacted>: refused"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if redactURL("no url here", "") != "no url here" {
		t.Fatal("empty URL must leave the text unchanged")
	}
}
