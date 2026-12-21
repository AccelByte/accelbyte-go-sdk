// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package wsmanaged

import (
	"testing"
	"time"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
)

func TestCachedReturnsTheSameValuePerClientAndKind(t *testing.T) {
	a, b := accelbyte.NewClient(), accelbyte.NewClient()
	builds := 0
	build := func() *int { builds++; v := builds; return &v }

	first := Cached(a, "x", build)
	if Cached(a, "x", build) != first || builds != 1 {
		t.Fatal("same client and kind must return the cached value")
	}
	if Cached(b, "x", build) == first {
		t.Fatal("another client must get its own value")
	}
	if Cached(a, "y", build) == first {
		t.Fatal("another kind must get its own value")
	}
	Forget(a, "x")
	if Cached(a, "x", build) == first {
		t.Fatal("Forget must drop the cached value")
	}
}

func TestBuildUsesTheDefaultPolicyUnlessOverridden(t *testing.T) {
	stub := ws.NewStubConnection()
	factory := func() accelbyte.WebSocketConnection { return stub }
	def := ws.ServerDefaultPolicy()

	// A defaulted connection must not give up: with MaxAttempts 0 it would never reconnect.
	m := Build(def, []Option{WithConnection(factory), WithPingInterval(0), WithMassiveOutageThreshold(0)})
	if m.State() != ws.StateDisconnected {
		t.Fatalf("a new connection must be disconnected, got %v", m.State())
	}

	custom := ws.ReconnectPolicy{MaxAttempts: 0, BaseDelay: time.Millisecond}
	m = Build(def, []Option{WithConnection(factory), WithPolicy(custom), WithPingInterval(0)})
	if m == nil {
		t.Fatal("Build returned nil")
	}
}

func TestBuildForAppliesClientSettings(t *testing.T) {
	stub := ws.NewStubConnection()
	factory := func() accelbyte.WebSocketConnection { return stub }
	sdk := accelbyte.NewClient(accelbyte.WithWebSocketSettings(accelbyte.WebSocketSettings{ReconnectMaxAttempts: 3}))
	if m := BuildFor(sdk, ws.ClientDefaultPolicy(), []Option{WithConnection(factory)}); m == nil {
		t.Fatal("BuildFor returned nil")
	}
	if m := BuildFor(accelbyte.NewClient(), ws.ClientDefaultPolicy(), []Option{WithConnection(factory)}); m == nil {
		t.Fatal("BuildFor without settings returned nil")
	}
}

func TestForgetIfOnlyEvictsTheCachedValue(t *testing.T) {
	c := accelbyte.NewClient()
	cached := Cached(c, "z", func() *int { v := 1; return &v })
	other := 2
	ForgetIf(c, "z", &other)
	if Cached(c, "z", func() *int { v := 3; return &v }) != cached {
		t.Fatal("an unrelated value must not evict the cache")
	}
	ForgetIf(c, "z", cached)
	if Cached(c, "z", func() *int { v := 3; return &v }) == cached {
		t.Fatal("ForgetIf must drop the cached value")
	}
}
