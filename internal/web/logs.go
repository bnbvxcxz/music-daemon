package web

import (
	"bytes"
	"encoding/json"
	"fmt"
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
	if tab != "problems" {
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
		Tab:          tab,
		Level:        level,
		Query:        query,
		Total:        lb.Total(),
		Entries:      entries,
		Problems:     problems,
		DebugEnabled: domain.IsDebugEnabled(),
		Paused:       prefs.Paused,
	}
}

func (s *Server) handleLogsPage(w http.ResponseWriter, r *http.Request) {
	view := s.logsViewFromRequest(w, r)
	s.renderPage(w, r, "logs", map[string]any{
		"Title": "Logs",
		"Nav":   "logs",
		"Logs":  view,
	})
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
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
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
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case entry, open := <-ch:
			if !open {
				return
			}
			if !logEntryMatchesFilter(entry, level, query) {
				continue
			}
			if !entry.Time.IsZero() {
				entry.Timestamp = entry.Time.In(loc).Format("2006-01-02 15:04:05")
			}
			raw, err := json.Marshal(entry)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", entry.ID, raw); err != nil {
				return
			}
			flusher.Flush()
		}
	}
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
	http.Redirect(w, r, "/logs", http.StatusSeeOther)
}

func (s *Server) handleLogsProblemsAck(w http.ResponseWriter, r *http.Request) {
	lb := s.logBuf
	if lb == nil {
		lb = DefaultLogBuffer()
	}
	lb.AckProblems()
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
	redirectWithFlash(w, r, "/logs", "Log level set to "+mode)
}
