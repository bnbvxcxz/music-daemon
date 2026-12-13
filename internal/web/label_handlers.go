package web

import (
	"net/http"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func (s *Server) handleLabelDetailPage(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	view, err := s.backend.GetLabelDetail(r.Context(), mbid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	rtype := strings.TrimSpace(r.URL.Query().Get("type"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	view = app.FilterAndSortLabelView(view, rtype, sortBy)
	s.renderPage(w, r, "label_detail", map[string]any{
		"Title":       domain.FirstNonEmpty(view.Name, "Label"),
		"Nav":         "artists",
		"Label":       view,
		"ReleaseType": rtype,
		"Sort":        sortBy,
	})
}

func (s *Server) handleLabelResults(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	view, err := s.backend.GetLabelDetail(r.Context(), mbid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	rtype := strings.TrimSpace(r.URL.Query().Get("type"))
	sortBy := strings.TrimSpace(r.URL.Query().Get("sort"))
	view = app.FilterAndSortLabelView(view, rtype, sortBy)
	t := s.templates["label_detail"]
	if t == nil {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = t.ExecuteTemplate(w, "label_results", map[string]any{
		"Label":       view,
		"ReleaseType": rtype,
		"Sort":        sortBy,
	})
}

func (s *Server) handleRefreshLabel(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	_ = s.backend.RefreshLabelDetail(r.Context(), mbid)
	http.Redirect(w, r, "/labels/"+mbid, http.StatusSeeOther)
}
