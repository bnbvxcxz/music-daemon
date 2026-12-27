package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

// LogBuffer aliases app.LogBuffer.
type LogBuffer = app.LogBuffer

// DefaultLogBuffer aliases app.DefaultLogBuffer.
var DefaultLogBuffer = app.DefaultLogBuffer

// NewLogBuffer aliases app.NewLogBuffer.
var NewLogBuffer = app.NewLogBuffer

func (s *Server) logsViewFromRequest(w http.ResponseWriter, r *http.Request) LogsView {
	lb := s.logBuf
	if lb == nil {
		lb = DefaultLogBuffer()
	}
	var prefs logsPrefs
	readJSONCookie(r, cookieLogsPrefs, &prefs)

	qParams := r.URL.Query()
	tab := strings.ToLower(strings.TrimSpace(qParams.Get("tab")))
	if tab != "problems" && tab != "audit" {
		tab = "all"
	}
	reset := qParams.Get("reset") == "1"
	level := strings.ToUpper(strings.TrimSpace(qParams.Get("level")))
	query := strings.TrimSpace(qParams.Get("q"))
	if reset {
		level = "INFO+"
		query = ""
	} else {
		if !qParams.Has("level") {
			level = strings.ToUpper(strings.TrimSpace(prefs.Level))
		}
		if !qParams.Has("q") {
			query = strings.TrimSpace(prefs.Query)
		}
	}
	if !IsValidLogLevel(level) {
		level = "INFO+"
	}
	if w != nil && (reset || qParams.Has("level") || qParams.Has("q")) {
		prefs.Level = level
		prefs.Query = query
		setJSONCookie(w, cookieLogsPrefs, prefs, prefsCookieMaxAge)
	}

	loc := locationFromContext(r.Context())
	entries := lb.Entries(level, query, 250)
	for i := range entries {
		if !entries[i].Time.IsZero() {
			entries[i].Timestamp = entries[i].Time.In(loc).Format("2006-01-02 15:04:05")
		}
	}
	problems := lb.Problems(100)
	for i := range problems {
		if !problems[i].LastTime.IsZero() {
			problems[i].LastSeen = problems[i].LastTime.In(loc).Format("2006-01-02 15:04:05")
		}
	}
	return LogsView{
		Tab:           tab,
		Level:         level,
		Query:         query,
		Total:         lb.Total(),
		Entries:       entries,
		Problems:      problems,
		ProblemsTotal: len(problems),
		DebugEnabled:  domain.IsDebugEnabled(),
		Paused:        prefs.Paused,
	}
}

func (s *Server) handleLogsPage(w http.ResponseWriter, r *http.Request) {
	view := s.logsViewFromRequest(w, r)
	data := map[string]any{
		"Title": "Logs",
		"Nav":   "logs",
		"Logs":  view,
	}
	page, limit := parsePageParams(r, 100)
	switch view.Tab {
	case "audit":
		auditView, pg, err := s.loadAuditPageData(r)
		if err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
		data["Title"] = "Logs — Audit"
		data["Audit"] = auditView
		data["Pagination"] = pg
	case "problems":
		paged, pg := PaginateSlice(view.Problems, page, limit, 100)
		view.Problems = paged
		data["Logs"] = view
		data["Pagination"] = pg
	default:
		paged, pg := PaginateSlice(view.Entries, page, limit, 100)
		view.Entries = paged
		data["Logs"] = view
		data["Pagination"] = pg
	}
	s.renderPage(w, r, "logs", data)
}

func (s *Server) handleLogsRows(w http.ResponseWriter, r *http.Request) {
	view := s.logsViewFromRequest(nil, r)
	var buf bytes.Buffer
	if err := s.logRowsTmpl.ExecuteTemplate(&buf, "log_rows", view.Entries); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleLogsStream(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	lb := s.logBuf
	if lb == nil {
		lb = DefaultLogBuffer()
	}
	level := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("level")))
	if !IsValidLogLevel(level) {
		level = "INFO+"
	}
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	loc := locationFromContext(r.Context())

	ch, cancel, allowed := lb.SubscribeLimited()
	if !allowed {
		http.Error(w, "too many active log stream subscribers", http.StatusTooManyRequests)
		return
	}
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	if _, err := w.Write([]byte(": connected\n\n")); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	flushBatch := time.NewTicker(100 * time.Millisecond)
	defer flushBatch.Stop()

	var pending []byte
	flushPending := func() bool {
		if len(pending) == 0 {
			return true
		}
		if _, err := w.Write(pending); err != nil {
			return false
		}
		pending = pending[:0]
		return rc.Flush() == nil
	}

	streamDone := s.streamDone()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-streamDone:
			return
		case <-heartbeat.C:
			if !flushPending() {
				return
			}
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		case <-flushBatch.C:
			if !flushPending() {
				return
			}
		case entry, open := <-ch:
			if !open {
				_ = flushPending()
				return
			}
			if line, ok := formatSSELogLine(entry, level, query, loc); ok {
				pending = append(pending, line...)
				if len(pending) >= 16<<10 && !flushPending() {
					return
				}
			}
		}
	}
}

func formatSSELogLine(entry app.LogEntry, level, query string, loc *time.Location) ([]byte, bool) {
	if !logEntryMatchesFilter(entry, level, query) {
		return nil, false
	}
	if !entry.Time.IsZero() {
		entry.Timestamp = entry.Time.In(loc).Format("2006-01-02 15:04:05")
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return nil, false
	}
	return fmt.Appendf(nil, "id: %d\ndata: %s\n\n", entry.ID, raw), true
}

func logEntryMatchesFilter(e app.LogEntry, level, query string) bool {
	switch level {
	case "INFO+":
		if e.Level == "DEBUG" {
			return false
		}
	case "", "ALL":
	default:
		if e.Level != level {
			return false
		}
	}
	if query != "" && !strings.Contains(strings.ToLower(e.Message), query) && !strings.Contains(strings.ToLower(e.Timestamp), query) {
		return false
	}
	return true
}

func (s *Server) handleLogsClear(w http.ResponseWriter, r *http.Request) {
	lb := s.logBuf
	if lb == nil {
		lb = DefaultLogBuffer()
	}
	lb.Clear()
	log.Printf("logs cleared (actor=%s)", domain.FirstNonEmpty(domain.ActorFromContext(r.Context()), s.clientIP(r)))
	http.Redirect(w, r, "/logs", http.StatusSeeOther)
}

func (s *Server) handleLogsProblemsAck(w http.ResponseWriter, r *http.Request) {
	lb := s.logBuf
	if lb == nil {
		lb = DefaultLogBuffer()
	}
	lb.AckProblems()
	log.Printf("logs problems acknowledged (actor=%s)", domain.FirstNonEmpty(domain.ActorFromContext(r.Context()), s.clientIP(r)))
	redirectWithFlash(w, r, "/logs?tab=problems", "Problems list cleared")
}

func (s *Server) handleToggleDebugLogs(w http.ResponseWriter, r *http.Request) {
	if domain.IsDebugEnabled() {
		domain.SetLogLevel("info")
	} else {
		domain.SetLogLevel("debug")
	}
	mode := "info"
	if domain.IsDebugEnabled() {
		mode = "debug"
	}
	log.Printf("log level set to %s (actor=%s)", mode, domain.FirstNonEmpty(domain.ActorFromContext(r.Context()), s.clientIP(r)))
	redirectWithFlash(w, r, "/logs", "Log level set to "+mode)
}

func (s *Server) handleLogsExport(w http.ResponseWriter, r *http.Request) {
	lb := s.logBuf
	if lb == nil {
		lb = DefaultLogBuffer()
	}
	level := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("level")))
	if !IsValidLogLevel(level) {
		level = "ALL"
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	loc := locationFromContext(r.Context())
	entries := lb.Entries(level, query, 0)
	var buf bytes.Buffer
	for _, e := range entries {
		ts := e.Timestamp
		if !e.Time.IsZero() {
			ts = e.Time.In(loc).Format("2006-01-02 15:04:05")
		}
		fmt.Fprintf(&buf, "%s | %s | %s\n", ts, e.Level, app.StripLeadingSeverityPrefix(e.Message))
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="music-daemon.log"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(buf.Bytes())
}
