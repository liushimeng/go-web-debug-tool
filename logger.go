package main

import (
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// Log level constants. Lower = more verbose.
const (
	LogDebug = 0
	LogInfo  = 1
	LogWarn  = 2
	LogError = 3
)

// Logger writes levelled lines to stderr AND an optional file.
type Logger struct {
	mu    sync.Mutex
	level int
	file  *os.File
	err   io.Writer // typically os.Stderr
}

// NewLogger constructs a Logger writing to stderr and (optionally) logFile.
// If logFile is empty or unopenable, only stderr is used (a warning is printed).
func NewLogger(level, logFile string) *Logger {
	l := &Logger{
		level: parseLevel(level),
		err:   os.Stderr,
	}
	if logFile != "" {
		f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err == nil {
			l.file = f
		} else {
			fmt.Fprintf(os.Stderr, "[logger] could not open %s: %v (stderr only)\n", logFile, err)
		}
	}
	return l
}

func parseLevel(s string) int {
	switch strings.ToLower(s) {
	case "debug":
		return LogDebug
	case "info":
		return LogInfo
	case "warn", "warning":
		return LogWarn
	case "error":
		return LogError
	default:
		return LogInfo
	}
}

func (l *Logger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
}

func (l *Logger) write(level int, tag, msg string) {
	if level < l.level {
		return
	}
	ts := time.Now().Format("2006-01-02T15:04:05.000Z07:00")
	line := fmt.Sprintf("%s [%s] %s\n", ts, tag, msg)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		_, _ = io.WriteString(l.err, line)
	}
	if l.file != nil {
		_, _ = io.WriteString(l.file, line)
	}
}

func (l *Logger) Debugf(format string, a ...any) {
	if l == nil || l.level > LogDebug {
		return
	}
	msg := fmt.Sprintf(format, a...)
	// stack at debug per spec
	msg += "\n" + string(debug.Stack())
	l.write(LogDebug, "DEBUG", msg)
}

func (l *Logger) Infof(format string, a ...any) {
	if l == nil {
		return
	}
	l.write(LogInfo, "INFO", fmt.Sprintf(format, a...))
}

func (l *Logger) Warnf(format string, a ...any) {
	if l == nil {
		return
	}
	l.write(LogWarn, "WARN", fmt.Sprintf(format, a...))
}

func (l *Logger) Errorf(format string, a ...any) {
	if l == nil {
		return
	}
	l.write(LogError, "ERROR", fmt.Sprintf(format, a...))
}
