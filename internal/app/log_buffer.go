package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

const defaultLogCapacity = 5000

var stdLogPrefixRe = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2}\s+\d{2}:\d{2}:\d{2}(?:\.\d+)?)\s+(.*)$`)

// LogBuffer is a thread-safe ring buffer that captures standard library log output
// for live inspection in the /logs UI without disrupting stderr/Docker logs.
type LogBuffer struct {
	mu             sync.RWMutex
	cap            int
	entries        []LogEntry
	head           int
	count          int
	nextSeq        int64
	ackProblemsSeq int64
	subs           map[int]chan LogEntry
	nextSubID      int
}

var defaultLogBuf = NewLogBuffer(defaultLogCapacity)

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

// Write implements io.Writer by splitting incoming bytes into lines, filtering by active
// LOG_LEVEL, and appending parsed entries.
func (lb *LogBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	lines := strings.Split(strings.TrimRight(string(p), "\r\n"), "\n")
	parsed := make([]LogEntry, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		entry := parseLogLine(line)
		if !domain.AllowsLevel(entry.Level) {
			continue
		}
		parsed = append(parsed, entry)
	}
	if len(parsed) == 0 {
		return len(p), nil
	}
	lb.mu.Lock()
	for _, entry := range parsed {
		lb.appendLocked(entry)
	}
	lb.mu.Unlock()
	return len(p), nil
}

type levelFilteredWriter struct {
	dst      io.Writer
	useFixed bool
	minLevel domain.LogLevel
}

// NewLevelFilteredWriter wraps dst so log lines below domain.GetLogLevel() (such as DEBUG
// lines when LOG_LEVEL=info) are suppressed without rewriting every log.Printf call site.
func NewLevelFilteredWriter(dst io.Writer) io.Writer {
	return levelFilteredWriter{dst: dst}
}

// NewLevelFilteredWriterFor wraps dst with an explicit minimum log level.
func NewLevelFilteredWriterFor(dst io.Writer, minLevel domain.LogLevel) io.Writer {
	return levelFilteredWriter{dst: dst, useFixed: true, minLevel: minLevel}
}

func (w levelFilteredWriter) allows(entryLevel string) bool {
	if w.useFixed {
		return domain.ParseLogLevel(entryLevel) >= w.minLevel
	}
	return domain.AllowsLevel(entryLevel)
}

func (w levelFilteredWriter) Write(p []byte) (int, error) {
	if w.dst == nil || len(p) == 0 {
		return len(p), nil
	}
	lines := strings.SplitAfter(string(p), "\n")
	var keep strings.Builder
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if w.allows(parseLogLine(trimmed).Level) {
			keep.WriteString(raw)
			if !strings.HasSuffix(raw, "\n") {
				keep.WriteByte('\n')
			}
		}
	}
	if keep.Len() == 0 {
		return len(p), nil
	}
	if _, err := io.WriteString(w.dst, keep.String()); err != nil {
		return 0, fmt.Errorf("write filtered log: %w", err)
	}
	return len(p), nil
}

// RotatingFileWriter writes log lines to <dir>/music-daemon.log and rotates up to maxFiles backups of maxBytes each.
type RotatingFileWriter struct {
	mu       sync.Mutex
	dir      string
	baseName string
	maxBytes int64
	maxFiles int
	file     *os.File
	size     int64
}

// NewRotatingFileWriter creates a size-capped rotating log writer in dir.
func NewRotatingFileWriter(dir string, maxBytes int64, maxFiles int) (*RotatingFileWriter, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("log dir is empty")
	}
	if maxBytes <= 0 {
		maxBytes = 5 << 20
	}
	if maxFiles <= 0 {
		maxFiles = 2
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create log dir: %w", err)
	}
	w := &RotatingFileWriter{
		dir:      dir,
		baseName: "music-daemon.log",
		maxBytes: maxBytes,
		maxFiles: maxFiles,
	}
	if err := w.openCurrent(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *RotatingFileWriter) openCurrent() error {
	p := filepath.Join(w.dir, w.baseName)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	info, _ := f.Stat()
	var sz int64
	if info != nil {
		sz = info.Size()
	}
	w.file = f
	w.size = sz
	return nil
}

func (w *RotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	for i := w.maxFiles; i >= 1; i-- {
		dst := filepath.Join(w.dir, fmt.Sprintf("%s.%d", w.baseName, i))
		if i == w.maxFiles {
			_ = os.Remove(dst)
		}
		var src string
		if i == 1 {
			src = filepath.Join(w.dir, w.baseName)
		} else {
			src = filepath.Join(w.dir, fmt.Sprintf("%s.%d", w.baseName, i-1))
		}
		if rErr := os.Rename(src, dst); rErr != nil && !os.IsNotExist(rErr) {
			fmt.Fprintf(os.Stderr, "WARN log rotate rename %s -> %s: %v\n", src, dst, rErr)
		}
	}
	return w.openCurrent()
}

// Write appends p to the active log file, rotating when maxBytes is reached.
func (w *RotatingFileWriter) Write(p []byte) (int, error) {
	if w == nil || len(p) == 0 {
		return len(p), nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		if err := w.openCurrent(); err != nil {
			return 0, err
		}
	}
	if w.size+int64(len(p)) > w.maxBytes && w.size > 0 {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	if w.file == nil {
		return 0, fmt.Errorf("log file is not open")
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	if err != nil {
		return n, fmt.Errorf("write rotating log: %w", err)
	}
	return n, nil
}

// Close closes the underlying log file.
func (w *RotatingFileWriter) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	if err != nil {
		return fmt.Errorf("close rotating log: %w", err)
	}
	return nil
}

func (lb *LogBuffer) appendLocked(entry LogEntry) {
	if lb.cap <= 0 {
		return
	}
	lb.nextSeq++
	entry.ID = lb.nextSeq
	lb.entries[lb.head] = entry
	lb.head = (lb.head + 1) % lb.cap
	if lb.count < lb.cap {
		lb.count++
	}
	for id, ch := range lb.subs {
		select {
		case ch <- entry:
		default:
			// Drop slow/stalled consumer non-blockingly so it cannot back up the broadcaster.
			delete(lb.subs, id)
			close(ch)
		}
	}
}

const maxLogSubscribers = 32

// Subscribe registers a live log entry channel for SSE streaming.
func (lb *LogBuffer) Subscribe() (<-chan LogEntry, func()) {
	ch, cancel, _ := lb.SubscribeLimited()
	return ch, cancel
}

// SubscribeLimited registers a live log entry channel for SSE streaming,
// returning false when the concurrent subscriber cap is reached.
func (lb *LogBuffer) SubscribeLimited() (<-chan LogEntry, func(), bool) {
	lb.mu.Lock()
	if lb.subs == nil {
		lb.subs = make(map[int]chan LogEntry)
	}
	if len(lb.subs) >= maxLogSubscribers {
		lb.mu.Unlock()
		return nil, func() {}, false
	}
	ch := make(chan LogEntry, 64)
	lb.nextSubID++
	id := lb.nextSubID
	lb.subs[id] = ch
	lb.mu.Unlock()
	cancel := func() {
		lb.mu.Lock()
		if c, ok := lb.subs[id]; ok {
			delete(lb.subs, id)
			close(c)
		}
		lb.mu.Unlock()
	}
	return ch, cancel, true
}

// AckProblems marks all current warnings/errors as acknowledged ("Start fresh").
func (lb *LogBuffer) AckProblems() {
	lb.mu.Lock()
	lb.ackProblemsSeq = lb.nextSeq
	lb.mu.Unlock()
}

var (
	problemUUIDRe = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	problemNumRe  = regexp.MustCompile(`\b\d+\b`)
)

func problemGroupKey(level, msg string) string {
	norm := problemUUIDRe.ReplaceAllString(msg, "<uuid>")
	norm = problemNumRe.ReplaceAllString(norm, "<n>")
	if len(norm) > 120 {
		norm = norm[:120]
	}
	return level + ":" + norm
}

// Problems returns deduplicated/grouped WARN and ERROR entries since the last AckProblems call.
func (lb *LogBuffer) Problems(limit int) []ProblemGroup {
	lb.mu.RLock()
	defer lb.mu.RUnlock()

	groups := make(map[string]*ProblemGroup)
	for i := 0; i < lb.count; i++ {
		idx := (lb.head - 1 - i + lb.cap) % lb.cap
		e := lb.entries[idx]
		if e.ID <= lb.ackProblemsSeq {
			continue
		}
		if e.Level != "WARN" && e.Level != "ERROR" {
			continue
		}
		key := problemGroupKey(e.Level, e.Message)
		g, ok := groups[key]
		if !ok {
			groups[key] = &ProblemGroup{
				Key:      key,
				Level:    e.Level,
				Message:  e.Message,
				Sample:   e.Message,
				Count:    1,
				LastSeen: e.Timestamp,
				LastTime: e.Time,
			}
		} else {
			g.Count++
			if e.Time.After(g.LastTime) {
				g.LastTime = e.Time
				g.LastSeen = e.Timestamp
				g.Sample = e.Message
			}
		}
	}
	out := make([]ProblemGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastTime.Equal(out[j].LastTime) {
			return out[i].LastTime.After(out[j].LastTime)
		}
		return out[i].Count > out[j].Count
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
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
		Boundary:  isBoundaryLogLine(msg),
		Time:      parsedTime,
	}
}

// StripLeadingSeverityPrefix removes a redundant leading ERROR/WARN/DEBUG/INFO prefix
// when the caller already formats the log level in a dedicated column.
func StripLeadingSeverityPrefix(msg string) string {
	trimmed := strings.TrimSpace(msg)
	for _, prefix := range []string{"ERROR", "WARN", "DEBUG", "INFO"} {
		if len(trimmed) > len(prefix) && strings.EqualFold(trimmed[:len(prefix)], prefix) {
			rest := trimmed[len(prefix):]
			if rest[0] == ' ' || rest[0] == ':' {
				return strings.TrimSpace(strings.TrimPrefix(rest, ":"))
			}
		}
	}
	return trimmed
}

func isBoundaryLogLine(msg string) bool {
	return strings.Contains(msg, "[STARTUP]") ||
		strings.Contains(msg, "[SHUTDOWN]") ||
		strings.Contains(msg, "[PANIC]") ||
		strings.Contains(msg, "[CRASH]")
}

// DetectLogLevel infers the log level from a formatted log line.
func DetectLogLevel(msg string) string {
	upper := strings.ToUpper(msg)
	switch {
	case strings.HasPrefix(upper, "DEBUG"):
		return "DEBUG"
	case strings.HasPrefix(upper, "ERROR"):
		return "ERROR"
	case strings.HasPrefix(upper, "WARN"):
		return "WARN"
	case strings.HasPrefix(upper, "INFO"):
		return "INFO"
	case strings.Contains(upper, "DEBUG:"):
		return "DEBUG"
	case strings.Contains(upper, "ERROR:"),
		strings.Contains(upper, "FAILED"),
		strings.Contains(upper, "FATAL"),
		strings.Contains(upper, "HTTP 5"):
		return "ERROR"
	case strings.Contains(upper, "WARN:"),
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
