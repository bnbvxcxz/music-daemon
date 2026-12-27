package app

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// DefaultLogDedupeWindow is the default suppression window for identical WARN/ERROR log lines.
const DefaultLogDedupeWindow = 60 * time.Second

const maxLogDedupeEntries = 512

type dedupeRecord struct {
	level      string
	message    string
	firstSeen  time.Time
	lastEmit   time.Time
	suppressed int
}

// DeduplicatingWriter wraps an io.Writer to rate-limit repeated identical WARN/ERROR
// log lines, emitting the first occurrence immediately and summarizing suppressed repeats
// once the suppression window elapses or Flush is called.
type DeduplicatingWriter struct {
	mu      sync.Mutex
	dst     io.Writer
	window  time.Duration
	nowFn   func() time.Time
	entries map[string]*dedupeRecord
}

// NewDeduplicatingWriter creates a DeduplicatingWriter with the given suppression window.
// If window <= 0, lines pass through without deduplication.
func NewDeduplicatingWriter(dst io.Writer, window time.Duration) *DeduplicatingWriter {
	return &DeduplicatingWriter{
		dst:     dst,
		window:  window,
		nowFn:   time.Now,
		entries: make(map[string]*dedupeRecord),
	}
}

// Write filters repeated identical WARN/ERROR lines within the configured window.
func (w *DeduplicatingWriter) Write(p []byte) (int, error) {
	if w == nil || w.dst == nil || len(p) == 0 {
		return len(p), nil
	}
	if w.window <= 0 {
		n, err := w.dst.Write(p)
		if err != nil {
			return n, fmt.Errorf("write log: %w", err)
		}
		return n, nil
	}
	lines := strings.SplitAfter(string(p), "\n")
	type parsedLine struct {
		raw        string
		entry      LogEntry
		passDirect bool
		key        string
	}
	parsed := make([]parsedLine, 0, len(lines))
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		entry := parseLogLine(trimmed)
		passDirect := (entry.Level != "WARN" && entry.Level != "ERROR") || isBoundaryLogLine(entry.Message)
		key := ""
		if !passDirect {
			key = problemGroupKey(entry.Level, entry.Message)
		}
		parsed = append(parsed, parsedLine{
			raw:        raw,
			entry:      entry,
			passDirect: passDirect,
			key:        key,
		})
	}
	var out strings.Builder
	now := w.nowFn()

	w.mu.Lock()
	for _, item := range parsed {
		if item.passDirect {
			w.writeLineLocked(&out, item.raw)
			continue
		}
		rec, ok := w.entries[item.key]
		if !ok {
			if len(w.entries) >= maxLogDedupeEntries {
				w.evictOldestLocked()
			}
			w.entries[item.key] = &dedupeRecord{
				level:     item.entry.Level,
				message:   item.entry.Message,
				firstSeen: now,
				lastEmit:  now,
			}
			w.writeLineLocked(&out, item.raw)
			continue
		}
		if now.Sub(rec.lastEmit) < w.window {
			rec.suppressed++
			continue
		}
		if rec.suppressed > 0 {
			w.writeSummaryLocked(&out, now, rec)
			rec.suppressed = 0
		}
		rec.lastEmit = now
		w.writeLineLocked(&out, item.raw)
	}
	w.mu.Unlock()

	if out.Len() == 0 {
		return len(p), nil
	}
	if _, err := io.WriteString(w.dst, out.String()); err != nil {
		return 0, fmt.Errorf("write deduplicated log: %w", err)
	}
	return len(p), nil
}

// Flush emits summary lines for any currently suppressed repeats.
func (w *DeduplicatingWriter) Flush() {
	if w == nil || w.dst == nil {
		return
	}
	now := w.nowFn()
	var out strings.Builder
	w.mu.Lock()
	for k, rec := range w.entries {
		if rec.suppressed > 0 {
			w.writeSummaryLocked(&out, now, rec)
		}
		delete(w.entries, k)
	}
	w.mu.Unlock()
	if out.Len() > 0 {
		_, _ = io.WriteString(w.dst, out.String())
	}
}

func (w *DeduplicatingWriter) writeLineLocked(out *strings.Builder, raw string) {
	out.WriteString(raw)
	if !strings.HasSuffix(raw, "\n") {
		out.WriteByte('\n')
	}
}

func (w *DeduplicatingWriter) writeSummaryLocked(out *strings.Builder, now time.Time, rec *dedupeRecord) {
	elapsed := now.Sub(rec.lastEmit).Round(time.Second)
	if elapsed < time.Second {
		elapsed = w.window
	}
	ts := now.Format("2006/01/02 15:04:05")
	msg := strings.TrimSpace(strings.TrimPrefix(rec.message, rec.level))
	msg = strings.TrimSpace(strings.TrimPrefix(msg, ":"))
	fmt.Fprintf(out, "%s %s [suppressed %d identical repeat(s) in %s]: %s\n", ts, rec.level, rec.suppressed, elapsed, msg)
}

func (w *DeduplicatingWriter) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	for k, rec := range w.entries {
		if oldestKey == "" || rec.lastEmit.Before(oldestTime) {
			oldestKey = k
			oldestTime = rec.lastEmit
		}
	}
	if oldestKey != "" {
		delete(w.entries, oldestKey)
	}
}
