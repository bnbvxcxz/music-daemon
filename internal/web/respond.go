// Package web provides standardized JSON, HTMX, and redirect response helpers.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func isIdempotentNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "no rows")
}

// FormatUserError converts internal Go/SQL/HTTP errors into concise, safe messages for UI display.
func FormatUserError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Request timed out — please try again."
	}
	if errors.Is(err, context.Canceled) {
		return "Request canceled."
	}
	if errors.Is(err, tagger.ErrReadOnlyPath) || errors.Is(err, tagger.ErrOutsideWritableRoot) {
		return "Target path is read-only or outside configured writable roots."
	}
	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "pq:"),
		strings.Contains(lower, "sql:"),
		strings.Contains(lower, "sqlstate"),
		strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "dial tcp"),
		strings.Contains(lower, "no such host"),
		strings.Contains(lower, "i/o timeout"):
		return "A database or upstream service error occurred. Check Logs for details."
	case strings.Contains(lower, "no rows in result set"), strings.Contains(lower, "record not found"):
		return "Requested item was not found."
	case len(raw) > 160:
		return raw[:157] + "..."
	default:
		return raw
	}
}

func writeUserError(w http.ResponseWriter, status int, err error) {
	if status >= http.StatusInternalServerError && err != nil {
		log.Printf("ERROR http %d: %v", status, err)
	}
	http.Error(w, FormatUserError(err), status)
}

// writeJSON serializes v as JSON with the given HTTP status code.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeJSONError writes a standardized JSON error payload.
func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// wantsJSON reports whether the client explicitly requested JSON.
func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json") ||
		strings.HasPrefix(r.Header.Get("Content-Type"), "application/json")
}

// redirectTarget returns r's safe "redirect" form value if present, or fallback.
func redirectTarget(r *http.Request, fallback string) string {
	if ret := strings.TrimSpace(r.FormValue("redirect")); isSafeRedirect(ret) {
		return ret
	}
	return fallback
}

// setHXToast sets an HX-Trigger header for unified client-side toast notifications.
func setHXToast(w http.ResponseWriter, msg string, isErr bool) {
	if msg == "" {
		return
	}
	payload := map[string]any{
		"showToast": map[string]any{
			"message": msg,
			"error":   isErr,
		},
	}
	if b, err := json.Marshal(payload); err == nil {
		w.Header().Set("HX-Trigger", string(b))
	}
}

// redirectWithFlash appends msg as a query parameter to target and redirects (or sets HX-Redirect for HTMX).
func redirectWithFlash(w http.ResponseWriter, r *http.Request, target, msg string) {
	dest := target
	if msg != "" {
		sep := "?"
		if strings.Contains(dest, "?") {
			sep = "&"
		}
		dest += sep + "msg=" + url.QueryEscape(msg)
	}
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Boosted") != "true" {
		w.Header().Set("HX-Redirect", dest)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// respondActionError writes a toast+status for HTMX requests or a user-friendly HTTP error.
func respondActionError(w http.ResponseWriter, r *http.Request, status int, err error) {
	if wantsJSON(r) {
		writeJSONError(w, status, FormatUserError(err))
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		setHXToast(w, FormatUserError(err), true)
	}
	writeUserError(w, status, err)
}

// respondActionSuccess redirects with flash or returns JSON for API requests.
func respondActionSuccess(w http.ResponseWriter, r *http.Request, fallbackRedirect, msg string) {
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "message": msg})
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, fallbackRedirect), msg)
}
