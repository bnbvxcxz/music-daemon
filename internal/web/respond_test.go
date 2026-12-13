package web

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestFormatUserErrorSanitizesInternalDetails(t *testing.T) {
	if got := FormatUserError(context.DeadlineExceeded); !strings.Contains(got, "timed out") {
		t.Fatalf("unexpected deadline error msg: %q", got)
	}
	if got := FormatUserError(tagger.ErrReadOnlyPath); !strings.Contains(got, "read-only") {
		t.Fatalf("unexpected readonly error msg: %q", got)
	}
	sqlErr := errors.New(`pq: duplicate key value violates unique constraint "library_tracks_path_key"`)
	if got := FormatUserError(sqlErr); strings.Contains(got, "pq:") || strings.Contains(got, "constraint") {
		t.Fatalf("FormatUserError leaked raw SQL error: %q", got)
	}
}

func TestRenderPartialTemplateBuffersErrors(t *testing.T) {
	tmpl := template.Must(template.New("broken").Parse(`{{define "p"}}prefix-{{.Missing.Field}}{{end}}`))
	rec := httptest.NewRecorder()
	renderPartialTemplate(rec, tmpl, "p", struct{}{})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on template error, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "prefix-") {
		t.Fatalf("partial output leaked before template error: %q", rec.Body.String())
	}
}
