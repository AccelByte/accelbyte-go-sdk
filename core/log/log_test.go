// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package log_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdklog "github.com/AccelByte/accelbyte-go-sdk/core/v2/log"
)

func TestNoOpLoggerDoesNotPanic(t *testing.T) {
	l := sdklog.NewNoOpLogger()
	l.Info("msg")
	l.Debug("msg", accelbyte.LogField{Key: "k", Value: "v"})
	l.Warn("msg")
	l.Error("msg")
	l.Trace("msg")
}

func TestConsoleLoggerWritesLevel(t *testing.T) {
	var buf bytes.Buffer
	l := sdklog.NewConsoleLoggerWithWriter(&buf)
	l.Info("hello world", accelbyte.LogField{Key: "key", Value: "val"})
	out := buf.String()
	if !strings.Contains(out, "INFO") {
		t.Fatalf("expected INFO in output, got: %s", out)
	}
	if !strings.Contains(out, "hello world") {
		t.Fatalf("expected message in output, got: %s", out)
	}
}

func TestConsoleLoggerSensitiveMasked(t *testing.T) {
	var buf bytes.Buffer
	l := sdklog.NewConsoleLoggerWithWriter(&buf)
	l.Info("login", accelbyte.LogField{Key: "password", Value: "secret123", Sensitive: true})
	out := buf.String()
	if strings.Contains(out, "secret123") {
		t.Fatalf("sensitive value must not appear in log output, got: %s", out)
	}
}
