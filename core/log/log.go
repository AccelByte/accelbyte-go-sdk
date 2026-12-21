// Copyright (c) 2026 AccelByte Inc.
// Licensed under the MIT License. See the LICENSE.md file in the repository root for details.

package log

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AccelByte/accelbyte-go-sdk/core/v2"
)

// NoOpLogger discards all log entries. Useful in tests.
type NoOpLogger struct{}

func NewNoOpLogger() accelbyte.Logger { return &NoOpLogger{} }

func (n *NoOpLogger) Info(_ string, _ ...accelbyte.LogField)  {}
func (n *NoOpLogger) Debug(_ string, _ ...accelbyte.LogField) {}
func (n *NoOpLogger) Warn(_ string, _ ...accelbyte.LogField)  {}
func (n *NoOpLogger) Error(_ string, _ ...accelbyte.LogField) {}
func (n *NoOpLogger) Trace(_ string, _ ...accelbyte.LogField) {}

// ConsoleLogger writes structured log lines to an io.Writer (default: os.Stderr).
type ConsoleLogger struct {
	w     io.Writer
	level atomic.Int32 // accelbyte.LogLevel; entries below it are dropped
}

func NewConsoleLogger() accelbyte.Logger                      { return &ConsoleLogger{w: os.Stderr} }
func NewConsoleLoggerWithWriter(w io.Writer) accelbyte.Logger { return &ConsoleLogger{w: w} }

func (c *ConsoleLogger) write(lvl accelbyte.LogLevel, msg string, fields []accelbyte.LogField) {
	if lvl < accelbyte.LogLevel(c.level.Load()) {
		return // below the threshold: no formatting, no I/O
	}
	level := lvl.String()
	ts := time.Now().UTC().Format(time.RFC3339)
	var b strings.Builder
	fmt.Fprintf(&b, "%s [%s] %s", ts, level, msg)
	for _, f := range fields {
		val := f.Value
		if f.Sensitive {
			val = "***"
		}
		fmt.Fprintf(&b, " %s=%v", f.Key, val)
	}
	fmt.Fprintln(c.w, b.String())
}

func (c *ConsoleLogger) Info(msg string, fields ...accelbyte.LogField) {
	c.write(accelbyte.LogLevelInfo, msg, fields)
}
func (c *ConsoleLogger) Debug(msg string, fields ...accelbyte.LogField) {
	c.write(accelbyte.LogLevelDebug, msg, fields)
}
func (c *ConsoleLogger) Warn(msg string, fields ...accelbyte.LogField) {
	c.write(accelbyte.LogLevelWarn, msg, fields)
}
func (c *ConsoleLogger) Error(msg string, fields ...accelbyte.LogField) {
	c.write(accelbyte.LogLevelError, msg, fields)
}
func (c *ConsoleLogger) Trace(msg string, fields ...accelbyte.LogField) {
	c.write(accelbyte.LogLevelTrace, msg, fields)
}

// NewConsoleLoggerWithLevel is NewConsoleLogger with an initial severity threshold.
func NewConsoleLoggerWithLevel(w io.Writer, level accelbyte.LogLevel) accelbyte.Logger {
	c := &ConsoleLogger{w: w}
	c.level.Store(int32(level))
	return c
}

// SetLevel sets the severity threshold; entries below it are discarded.
// The default is LogLevelTrace (everything is written), preserving earlier behaviour.
func (c *ConsoleLogger) SetLevel(level accelbyte.LogLevel) { c.level.Store(int32(level)) }

// Level returns the current severity threshold.
func (c *ConsoleLogger) Level() accelbyte.LogLevel { return accelbyte.LogLevel(c.level.Load()) }

// SetLevel is a no-op: NoOpLogger writes nothing at any level.
func (n *NoOpLogger) SetLevel(_ accelbyte.LogLevel) {}

// Level is always LogLevelOff for NoOpLogger.
func (n *NoOpLogger) Level() accelbyte.LogLevel { return accelbyte.LogLevelOff }

var (
	_ accelbyte.LevelController = (*ConsoleLogger)(nil)
	_ accelbyte.LevelController = (*NoOpLogger)(nil)
)
