// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package ws_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	"github.com/AccelByte/accelbyte-go-sdk/core/v2/ws"
	"nhooyr.io/websocket"
)

func TestDialRejectsInsecureRemoteScheme(t *testing.T) {
	plainWS := "ws" + "://" + "lobby.example.com/ws"
	conn := ws.NewDefaultWebSocketConnection()
	err := conn.Connect(context.Background(), plainWS, http.Header{})
	var e *accelbyte.Error
	if err == nil {
		t.Fatal("plain ws to a remote host must be refused before dialing")
	}
	if !errors.As(err, &e) || e.Kind != accelbyte.ErrorKindConfigError || e.Message != "ConfigError: insecure scheme is not allowed" {
		t.Fatalf("err = %v", err)
	}
}

func TestDialRejectsPlainSchemeOnEveryHost(t *testing.T) {
	for _, host := range []string{"lobby.example.com/ws", "localhost:5555/watchdog", "127.0.0.1:8080", "[::1]:8080"} {
		for _, scheme := range []string{"ws", "http"} {
			u := scheme + "://" + host
			err := ws.NewDefaultWebSocketConnection().Connect(context.Background(), u, http.Header{})
			var e *accelbyte.Error
			if !errors.As(err, &e) || e.Kind != accelbyte.ErrorKindConfigError || e.Message != "ConfigError: insecure scheme is not allowed" {
				t.Fatalf("Connect(%q) err = %v, want the insecure scheme ConfigError", u, err)
			}
		}
	}
}

func TestAllowPlainSchemeOptInDials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		<-r.Context().Done()
	}))
	defer srv.Close()
	plainWS := "ws" + strings.TrimPrefix(srv.URL, "http") // plain ws URL of the local test server

	conn := ws.NewDefaultWebSocketConnection(ws.WithAllowPlainScheme())
	if err := conn.Connect(context.Background(), plainWS, http.Header{}); err != nil {
		t.Fatalf("opt-in connection must dial a plain ws URL: %v", err)
	}
	_ = conn.Close(context.Background())
}
