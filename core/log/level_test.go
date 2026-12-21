// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package log_test

import (
	"bytes"
	"strings"
	"testing"

	accelbyte "github.com/AccelByte/accelbyte-go-sdk/core/v2"
	sdklog "github.com/AccelByte/accelbyte-go-sdk/core/v2/log"
)

func TestConsoleLoggerLevelFilters(t *testing.T) {
	var buf bytes.Buffer
	l := sdklog.NewConsoleLoggerWithLevel(&buf, accelbyte.LogLevelWarn)
	lc := l.(accelbyte.LevelController)
	if lc.Level() != accelbyte.LogLevelWarn {
		t.Fatalf("Level = %v", lc.Level())
	}
	l.Trace("t")
	l.Debug("d")
	l.Info("i")
	l.Warn("w")
	l.Error("e")
	out := buf.String()
	if strings.Contains(out, "TRACE") || strings.Contains(out, "DEBUG") || strings.Contains(out, "INFO") ||
		!strings.Contains(out, "WARN") || !strings.Contains(out, "ERROR") {
		t.Fatalf("level filter wrong:\n%s", out)
	}
	buf.Reset()
	lc.SetLevel(accelbyte.LogLevelOff)
	l.Error("e")
	if buf.Len() != 0 {
		t.Fatalf("Off must silence everything: %q", buf.String())
	}
	lc.SetLevel(accelbyte.LogLevelTrace)
	l.Trace("t")
	if !strings.Contains(buf.String(), "TRACE") {
		t.Fatal("Trace level must write trace entries")
	}
}

func TestConsoleLoggerDefaultLevelWritesEverything(t *testing.T) {
	var buf bytes.Buffer
	l := sdklog.NewConsoleLoggerWithWriter(&buf)
	l.Trace("t")
	if !strings.Contains(buf.String(), "TRACE") {
		t.Fatal("default level must keep writing every entry (unchanged behaviour)")
	}
}

func TestNoOpLoggerIsOff(t *testing.T) {
	lc := sdklog.NewNoOpLogger().(accelbyte.LevelController)
	lc.SetLevel(accelbyte.LogLevelTrace)
	if lc.Level() != accelbyte.LogLevelOff {
		t.Fatal("NoOpLogger level must stay Off")
	}
}
