package domain

import (
	"fmt"
	"log"
	"strings"
	"sync/atomic"
)

// LogLevel controls runtime verbosity across music-daemon packages.
type LogLevel int32

const (
	// LogLevelDebug enables detailed workflow tracing (DEBUG + INFO + WARN + ERROR).
	LogLevelDebug LogLevel = 0
	// LogLevelInfo emits standard operational messages (INFO + WARN + ERROR).
	LogLevelInfo LogLevel = 1
	// LogLevelWarn emits warnings and errors only.
	LogLevelWarn LogLevel = 2
	// LogLevelError emits errors only.
	LogLevelError LogLevel = 3
)

var (
	activeLogLevel atomic.Int32
	debugSinkVal   atomic.Value // stores func(string)
)

// SetDebugSink registers an optional sink that always receives DEBUG log lines
// (such as an in-memory ring buffer) even when stdout LOG_LEVEL is INFO+.
func SetDebugSink(fn func(string)) {
	if fn == nil {
		return
	}
	debugSinkVal.Store(fn)
}

func init() {
	activeLogLevel.Store(int32(LogLevelInfo))
}

// ParseLogLevel parses a string log level name, defaulting to LogLevelInfo.
func ParseLogLevel(raw string) LogLevel {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug", "trace":
		return LogLevelDebug
	case "warn", "warning":
		return LogLevelWarn
	case "error", "err":
		return LogLevelError
	default:
		return LogLevelInfo
	}
}

// String returns the lowercase canonical name for a LogLevel.
func (l LogLevel) String() string {
	switch l {
	case LogLevelDebug:
		return "debug"
	case LogLevelWarn:
		return "warn"
	case LogLevelError:
		return "error"
	default:
		return "info"
	}
}

// SetLogLevel updates the process-wide log level from a string name or constant.
func SetLogLevel(raw string) LogLevel {
	lvl := ParseLogLevel(raw)
	activeLogLevel.Store(int32(lvl))
	return lvl
}

// GetLogLevel returns the active process-wide LogLevel.
func GetLogLevel() LogLevel {
	return LogLevel(activeLogLevel.Load())
}

// IsDebugEnabled reports whether DEBUG logging is active.
func IsDebugEnabled() bool {
	return activeLogLevel.Load() <= int32(LogLevelDebug)
}

// Debugf emits a DEBUG-prefixed log line when debug logging is enabled, or
// forwards it to the registered debug sink for in-memory inspection.
// Callers must never pass API keys, passwords, cookies, or tokens.
func Debugf(format string, args ...any) {
	debugOn := IsDebugEnabled()
	sink, hasSink := debugSinkVal.Load().(func(string))
	if !debugOn && (!hasSink || sink == nil) {
		return
	}
	msg := "DEBUG " + fmt.Sprintf(format, args...)
	if debugOn {
		log.Print(msg)
		return
	}
	sink(msg)
}
