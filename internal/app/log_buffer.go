package app

import (
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

const defaultLogCapacity = 500

var stdLogPrefixRe = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}(?:\.\d+)?)\s+(.*)$`)

// LogBuffer is a thread-safe ring buffer that captures standard library log output
// for live inspection in the /logs UI without disrupting stderr/Docker logs.
type LogBuffer struct {
	mu      sync.RWMutex
	cap     int
	entries []LogEntry
	head    int
	count   int
}

var defaultLogBuf = func() *LogBuffer {
	lb := NewLogBuffer(defaultLogCapacity)
	domain.SetDebugSink(func(line string) {
		_, _ = lb.Write([]byte(line))
	})
	return lb
}()

// DefaultLogBuffer returns the process-wide ring buffer wired to Go's standard logger.
func DefaultLogBuffer() *LogBuffer {
	return defaultLogBuf
}

// NewLogBuffer creates a bounded in-memory log buffer.
func NewLogBuffer(capacity int) *LogBuffer {
	if capacity <= 0 {
		capacity = defaultLogCapacity
	}
	return &LogBuffer{
		cap:     capacity,
		entries: make([]LogEntry, capacity),
	}
}

// Write implements io.Writer by splitting incoming bytes into lines and appending parsed entries.
func (lb *LogBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	lines := strings.Split(strings.TrimRight(string(p), "\r\n"), "\n")
	lb.mu.Lock()
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		lb.appendLocked(parseLogLine(line))
	}
	lb.mu.Unlock()
	return len(p), nil
}

func (lb *LogBuffer) appendLocked(entry LogEntry) {
	if lb.cap <= 0 {
		return
	}
	lb.entries[lb.head] = entry
	lb.head = (lb.head + 1) % lb.cap
	if lb.count < lb.cap {
		lb.count++
	}
}

// Entries returns matching log entries ordered newest-first.
func (lb *LogBuffer) Entries(level, query string, limit int) []LogEntry {
	lvl := strings.ToUpper(strings.TrimSpace(level))
	q := strings.ToLower(strings.TrimSpace(query))

	lb.mu.RLock()
	defer lb.mu.RUnlock()

	if limit <= 0 || limit > lb.count {
		limit = lb.count
	}
	out := make([]LogEntry, 0, limit)
	for i := 0; i < lb.count; i++ {
		idx := (lb.head - 1 - i + lb.cap) % lb.cap
		e := lb.entries[idx]
		if lvl == "INFO+" {
			if e.Level == "DEBUG" {
				continue
			}
		} else if lvl != "" && lvl != "ALL" && e.Level != lvl {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Message), q) && !strings.Contains(strings.ToLower(e.Timestamp), q) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// Total returns the total number of buffered log entries.
func (lb *LogBuffer) Total() int {
	lb.mu.RLock()
	defer lb.mu.RUnlock()
	return lb.count
}

// Clear empties all buffered log entries.
func (lb *LogBuffer) Clear() {
	lb.mu.Lock()
	lb.head = 0
	lb.count = 0
	lb.mu.Unlock()
}

func parseLogLine(line string) LogEntry {
	now := time.Now()
	ts := now.UTC().Format("2006-01-02 15:04:05")
	parsedTime := now
	msg := line
	if m := stdLogPrefixRe.FindStringSubmatch(line); m != nil {
		ts = strings.ReplaceAll(m[1], "/", "-")
		msg = strings.TrimSpace(m[2])
		baseTS := strings.SplitN(m[1], ".", 2)[0]
		if t, err := time.ParseInLocation("2006/01/02 15:04:05", baseTS, time.Local); err == nil {
			parsedTime = t
		}
	}
	level := DetectLogLevel(msg)
	return LogEntry{
		Timestamp: ts,
		Level:     level,
		Message:   msg,
		Time:      parsedTime,
	}
}

// DetectLogLevel infers the log level from a formatted log line.
func DetectLogLevel(msg string) string {
	upper := strings.ToUpper(msg)
	switch {
	case strings.HasPrefix(upper, "DEBUG"),
		strings.Contains(upper, "DEBUG:"):
		return "DEBUG"
	case strings.HasPrefix(upper, "ERROR"),
		strings.Contains(upper, "ERROR:"),
		strings.Contains(upper, "FAILED"),
		strings.Contains(upper, "FATAL"),
		strings.Contains(upper, "HTTP 5"):
		return "ERROR"
	case strings.HasPrefix(upper, "WARN"),
		strings.Contains(upper, "WARN:"),
		strings.Contains(upper, "WARNING"),
		strings.Contains(upper, "RETRY"),
		strings.Contains(upper, "TIMED OUT"):
		return "WARN"
	default:
		return "INFO"
	}
}

// IsValidLogLevel reports whether lvl is a recognized log level name.
func IsValidLogLevel(lvl string) bool {
	switch lvl {
	case "ALL", "DEBUG", "INFO", "WARN", "ERROR", "INFO+":
		return true
	default:
		return false
	}
}
