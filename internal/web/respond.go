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
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

const uploadChunkDeadline = 3 * time.Minute

// clearWriteDeadline disables the server's default WriteTimeout on long-lived
// streaming, download, and SSE responses so active transfers are not killed mid-stream.
func clearWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
}

// extendUploadDeadlines extends read/write deadlines for large chunked uploads.
func extendUploadDeadlines(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(uploadChunkDeadline)
	if err := rc.SetReadDeadline(deadline); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			domain.Debugf("upload: SetReadDeadline unsupported: %v", err)
		} else {
			log.Printf("WARN upload: SetReadDeadline failed: %v", err)
		}
	}
	if err := rc.SetWriteDeadline(deadline); err != nil {
		if errors.Is(err, http.ErrNotSupported) {
			domain.Debugf("upload: SetWriteDeadline unsupported: %v", err)
		} else {
			log.Printf("WARN upload: SetWriteDeadline failed: %v", err)
		}
	}
}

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
	if human := app.HumanMBError(err); human != "" {
		return human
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
	redirectWithQueryParam(w, r, target, "msg", msg)
}

// redirectWithError appends errMsg as an err query parameter to target and redirects (or sets HX-Redirect for HTMX).
func redirectWithError(w http.ResponseWriter, r *http.Request, target, errMsg string) {
	redirectWithQueryParam(w, r, target, "err", errMsg)
}

func redirectWithQueryParam(w http.ResponseWriter, r *http.Request, target, key, val string) {
	dest := target
	if val != "" {
		// Preserve existing query param order while removing stale msg/err params.
		base, rawQuery, hasQuery := strings.Cut(target, "?")
		var kept []string
		if hasQuery && rawQuery != "" {
			for _, part := range strings.Split(rawQuery, "&") {
				if part == "" {
					continue
				}
				k, _, _ := strings.Cut(part, "=")
				if k == "msg" || k == "err" {
					continue
				}
				kept = append(kept, part)
			}
		}
		kept = append(kept, key+"="+url.QueryEscape(val))
		dest = base + "?" + strings.Join(kept, "&")
	}
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Boosted") != "true" {
		w.Header().Set("HX-Redirect", dest)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}
