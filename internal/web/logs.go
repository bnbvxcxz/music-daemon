package web

import (
	"bytes"
	"net/http"
	"strings"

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
	reset := qParams.Get("reset") == "1"
	level := strings.ToUpper(strings.TrimSpace(qParams.Get("level")))
	query := strings.TrimSpace(qParams.Get("q"))
	if reset {
		level = "ALL"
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
		level = "ALL"
	}
	if w != nil && (reset || qParams.Has("level") || qParams.Has("q")) {
		prefs.Level = level
		prefs.Query = query
		setJSONCookie(w, cookieLogsPrefs, prefs, prefsCookieMaxAge)
	}

	entries := lb.Entries(level, query, 250)
	loc := locationFromContext(r.Context())
	for i := range entries {
		if !entries[i].Time.IsZero() {
			entries[i].Timestamp = entries[i].Time.In(loc).Format("2006-01-02 15:04:05")
		}
	}
	return LogsView{
		Level:        level,
		Query:        query,
		Total:        lb.Total(),
		Entries:      entries,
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

func (s *Server) handleLogsClear(w http.ResponseWriter, r *http.Request) {
	lb := s.logBuf
	if lb == nil {
		lb = DefaultLogBuffer()
	}
	lb.Clear()
	http.Redirect(w, r, "/logs", http.StatusSeeOther)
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
