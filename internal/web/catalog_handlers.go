package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

func (s *Server) handleQueuePage(w http.ResponseWriter, r *http.Request) {
	act, err := s.backend.GetActivity(r.Context(), r.URL.Query().Get("tab"), r.URL.Query().Get("filter"))
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	page, limit := parsePageParams(r, 50)
	var pg PageMeta
	pgLabel := "items"
	switch act.Tab {
	case "missing":
		act.Missing, pg = PaginateSlice(act.Missing, page, limit, 50)
	case "cutoff":
		pg, pgLabel = s.paginateCutoffActivity(r, &act, page, limit)
	case "mbz_sync":
		act.MBZRequests, pg = PaginateSlice(act.MBZRequests, page, limit, 50)
		pgLabel = "requests"
	default:
		act.Items, pg = PaginateSlice(act.Items, page, limit, 50)
	}
	baseURL := "/activity?tab=" + url.QueryEscape(act.Tab)
	if act.Filter != "" {
		baseURL += "&filter=" + url.QueryEscape(act.Filter)
	}
	if act.Tab == "cutoff" && act.CutoffView != "" {
		baseURL += "&view=" + url.QueryEscape(act.CutoffView)
	}
	s.renderPage(w, r, "queue", map[string]any{
		"Title":             "Activity",
		"Nav":               "queue",
		"Activity":          act,
		"Items":             act.Items,
		"Paused":            act.Paused,
		"Pagination":        pg,
		"PaginationBaseURL": baseURL,
		"PaginationLabel":   pgLabel,
	})
}

func (s *Server) paginateCutoffActivity(r *http.Request, act *app.ActivityView, page, limit int) (PageMeta, string) {
	view := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("view")))
	if view != "tracks" {
		view = "albums"
	}
	act.CutoffView = view
	if view == "tracks" {
		if pager, ok := s.backend.(interface {
			GetCutoffTracksPage(context.Context, string, int, int) ([]app.LibraryTrackRow, int, error)
		}); ok {
			if rows, total, err := pager.GetCutoffTracksPage(r.Context(), act.Filter, page, limit); err == nil {
				act.CutoffUnmet = rows
				return app.BuildPageMeta(page, limit, total), "tracks"
			}
		}
		var pg PageMeta
		act.CutoffUnmet, pg = PaginateSlice(act.CutoffUnmet, page, limit, 50)
		return pg, "tracks"
	}
	if pager, ok := s.backend.(interface {
		GetCutoffAlbumsPage(context.Context, string, int, int) ([]app.CutoffAlbumGroup, int, int, error)
	}); ok {
		if rows, totalAlbums, totalTracks, err := pager.GetCutoffAlbumsPage(r.Context(), act.Filter, page, limit); err == nil {
			act.CutoffAlbums = rows
			if act.Filter != "" && totalTracks > 0 {
				act.CutoffCount = totalTracks
			}
			return app.BuildPageMeta(page, limit, totalAlbums), "albums"
		}
	}
	var pg PageMeta
	act.CutoffAlbums, pg = PaginateSlice(act.CutoffAlbums, page, limit, 50)
	return pg, "albums"
}

func (s *Server) handleQueueRows(w http.ResponseWriter, r *http.Request) {
	act, err := s.backend.GetActivity(r.Context(), "queue", r.URL.Query().Get("filter"))
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	page, limit := parsePageParams(r, 50)
	items, _ := PaginateSlice(act.Items, page, limit, 50)
	renderPartialTemplate(w, s.rowsTmpl, "queue_rows", items)
}

func (s *Server) handleMBZRows(w http.ResponseWriter, r *http.Request) {
	rows, _ := app.LoadMBZRequestLog(r.Context(), r.URL.Query().Get("filter"))
	renderPartialTemplate(w, s.mbzRowsTmpl, "mbz_rows", rows)
}

func (s *Server) handlePauseQueue(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.SetQueuePaused(r.Context(), true); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), "Queue paused")
}

func (s *Server) handleResumeQueue(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.SetQueuePaused(r.Context(), false); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), "Queue resumed")
}

func (s *Server) handleDeleteWanted(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.backend.DeleteWanted(r.Context(), id); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Boosted") != "true" {
		setHXToastHeader(w, "Removed wanted item", false, nil)
		s.writeActivityTabsOOB(w, r)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), "")
}

func (s *Server) writeActivityTabsOOB(w http.ResponseWriter, r *http.Request) {
	tab, filter := "queue", ""
	if curURL := r.Header.Get("HX-Current-URL"); curURL != "" {
		if u, err := url.Parse(curURL); err == nil {
			if t := u.Query().Get("tab"); t != "" {
				tab = t
			}
			filter = u.Query().Get("filter")
		}
	}
	act, err := s.backend.GetActivity(r.Context(), tab, filter)
	if err != nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	escapedFilter := url.QueryEscape(act.Filter)
	activeCls := func(name string) string {
		if act.Tab == name {
			return ` class="active"`
		}
		return ""
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w,
		`<div id="activity-tabs" class="tabs" hx-swap-oob="outerHTML">`+
			`<a href="/activity?tab=queue&filter=%s"%s>Queue (%d)</a>`+
			`<a href="/activity?tab=history&filter=%s"%s>History (%d)</a>`+
			`<a href="/activity?tab=missing&filter=%s"%s>Missing (%d)</a>`+
			`<a href="/activity?tab=cutoff&filter=%s"%s>Cutoff Unmet (%d)</a>`+
			`<a href="/activity?tab=mbz_sync&filter=%s"%s>MBZ Activity (%d)</a>`+
			`</div>`,
		escapedFilter, activeCls("queue"), act.QueueCount,
		escapedFilter, activeCls("history"), act.HistoryCount,
		escapedFilter, activeCls("missing"), act.MissingCount,
		escapedFilter, activeCls("cutoff"), act.CutoffCount,
		escapedFilter, activeCls("mbz_sync"), act.MBZSyncCount,
	)
}

func (s *Server) handleClearWanted(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	n, err := s.backend.ClearWanted(r.Context(), r.FormValue("scope"))
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), fmt.Sprintf("Cleared %d item(s)", n))
}

func (s *Server) handleClearInvalidFailedWanted(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	n, err := s.backend.ClearInvalidFailedWanted(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]int{"cleared": n})
		return
	}
	msg := "No invalid items to clear"
	if n > 0 {
		msg = fmt.Sprintf("Cleared %d invalid item(s)", n)
	}
	redirectWithFlash(w, r, redirectTarget(r, "/review?tab=failed"), msg)
}

func (s *Server) handleRetryFailedWanted(w http.ResponseWriter, r *http.Request) {
	sum, err := s.backend.RetryFailedWanted(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, sum)
		return
	}
	var parts []string
	if sum.Retried > 0 {
		parts = append(parts, fmt.Sprintf("Retrying %d failed item(s)", sum.Retried))
	}
	if sum.SkippedInvalid > 0 {
		parts = append(parts, fmt.Sprintf("skipped %d invalid item(s)", sum.SkippedInvalid))
	}
	if sum.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed to re-queue", sum.Failed))
	}
	msg := "No failed items to retry"
	if len(parts) > 0 {
		msg = strings.Join(parts, "; ")
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), msg)
}

func (s *Server) handleGrabAllMissing(w http.ResponseWriter, r *http.Request) {
	n, err := s.backend.GrabAllMissing(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	msg := "No missing items to queue"
	if n > 0 {
		msg = fmt.Sprintf("Queued %d missing release(s)", n)
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity?tab=missing"), msg)
}

func (s *Server) handleAddWanted(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	kind := domain.WantedKind(strings.TrimSpace(r.FormValue("kind")))
	if kind != domain.WantedKindRelease && kind != domain.WantedKindReleaseGroup && kind != domain.WantedKindRecording {
		http.Error(w, "kind must be release, release_group, or recording", http.StatusBadRequest)
		return
	}
	mbid, ok := parseMBIDParam(w, r.FormValue("mbid"))
	if !ok {
		return
	}
	artist := strings.TrimSpace(r.FormValue("artist_name"))
	title := strings.TrimSpace(r.FormValue("title"))
	mode := strings.TrimSpace(r.FormValue("mode")) // grab_now | monitor_missing | ""
	var err error
	switch {
	case kind == domain.WantedKindRelease && mode != "":
		_, err = s.backend.AddReleaseWanted(r.Context(), mbid, artist, title, mode)
	case kind == domain.WantedKindReleaseGroup:
		if strings.EqualFold(mode, "monitor_missing") {
			_, err = s.backend.AddReleaseWanted(r.Context(), mbid, artist, title, mode)
		} else {
			_, err = s.backend.AddWanted(r.Context(), domain.WantedKindReleaseGroup, mbid, artist, title)
		}
	default:
		_, err = s.backend.AddWanted(r.Context(), kind, mbid, artist, title)
	}
	if err != nil {
		if errors.Is(err, ErrAlreadyInLibrary) {
			if wantsJSON(r) {
				writeJSONError(w, http.StatusConflict, err.Error())
				return
			}
			redirectWithFlash(w, r, redirectTarget(r, "/activity"), "Already in library or imported")
			return
		}
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), "Queued for download")
}

func (s *Server) handleBulkWantedAlbums(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	type bulkAlbumItem struct {
		Kind       string `json:"kind"`
		MBID       string `json:"mbid"`
		ArtistName string `json:"artist_name"`
		Title      string `json:"title"`
		TrackID    int64  `json:"track_id"`
	}
	mode := strings.ToLower(strings.TrimSpace(r.FormValue("mode")))
	if mode != "reacquire" {
		mode = "grab_missing"
	}
	var items []bulkAlbumItem
	if raw := strings.TrimSpace(r.FormValue("items")); raw != "" {
		if err := json.Unmarshal([]byte(raw), &items); err != nil {
			http.Error(w, "invalid items payload", http.StatusBadRequest)
			return
		}
	}
	added := 0
	for _, it := range items {
		mbid := domain.NormalizeMBID(it.MBID)
		if !domain.IsValidMBID(mbid) {
			continue
		}
		kind := domain.WantedKind(strings.TrimSpace(it.Kind))
		if kind != domain.WantedKindReleaseGroup && kind != domain.WantedKindRelease {
			kind = domain.WantedKindReleaseGroup
		}
		var err error
		if mode == "reacquire" {
			_, err = s.backend.AddReleaseWanted(r.Context(), mbid, strings.TrimSpace(it.ArtistName), strings.TrimSpace(it.Title), "grab_now")
			if errors.Is(err, ErrAlreadyInLibrary) {
				err = nil
			}
		} else {
			_, err = s.backend.AddWanted(r.Context(), kind, mbid, strings.TrimSpace(it.ArtistName), strings.TrimSpace(it.Title))
			if errors.Is(err, ErrAlreadyInLibrary) {
				err = nil
			}
		}
		if err == nil {
			added++
		}
	}
	msg := fmt.Sprintf("Queued %d album(s) for download", added)
	if mode == "reacquire" {
		msg = fmt.Sprintf("Queued %d album(s) for reacquisition", added)
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), msg)
}

func (s *Server) handleAddWantedTracks(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	entries := r.Form["tracks"]
	added := 0
	for _, raw := range entries {
		parts := strings.SplitN(raw, "|", 3)
		if len(parts) < 3 {
			continue
		}
		mbid := domain.NormalizeMBID(parts[0])
		if !domain.IsValidMBID(mbid) {
			continue
		}
		if _, err := s.backend.AddWanted(r.Context(), domain.WantedKindRecording, mbid, strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])); err == nil {
			added++
		}
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), fmt.Sprintf("Queued %d track(s)", added))
}

func (s *Server) handleOverrideReleaseMBID(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	mbid, ok := parseMBIDParam(w, r.FormValue("release_mbid"))
	if !ok {
		return
	}
	if err := s.backend.OverrideReleaseMBID(r.Context(), id, mbid); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), "Release MBID updated")
}

func (s *Server) handleBlacklistRetry(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.backend.BlacklistPeerAndRetry(r.Context(), id); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), "Blacklisted peer and queued retry")
}

func (s *Server) handleRetryWanted(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.backend.RetryWanted(r.Context(), id); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), "Queued retry")
}

func (s *Server) handleGrabYtdlp(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.backend.GrabViaYtdlp(r.Context(), id); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity"), "Queued yt-dlp download")
}

func (s *Server) handleArtistsCalendarPage(w http.ResponseWriter, r *http.Request) {
	cal, err := s.backend.GetReleaseCalendar(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	var ap artistsPrefs
	readJSONCookie(r, cookieArtistsPrefs, &ap)
	rtype := strings.TrimSpace(r.URL.Query().Get("type"))
	if !r.URL.Query().Has("type") && ap.CalType != "" {
		rtype = ap.CalType
	} else if r.URL.Query().Has("type") {
		ap.CalType = rtype
		setJSONCookie(w, cookieArtistsPrefs, ap, prefsCookieMaxAge)
	}
	if rtype != "" {
		filtered := make([]ReleaseCalendarItem, 0, len(cal))
		for _, item := range cal {
			if strings.EqualFold(item.PrimaryType, rtype) {
				filtered = append(filtered, item)
			}
		}
		cal = filtered
	}
	s.renderPage(w, r, "artists", map[string]any{
		"Title":       "Release Calendar",
		"Nav":         "artists",
		"Tab":         "calendar",
		"ReleaseType": rtype,
		"Calendar":    cal,
	})
}

func normalizeSearchScope(raw string) string {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case "local":
		return "local"
	case "remote":
		return "remote"
	default:
		return "unified"
	}
}

type searchMBIDResolver interface {
	ResolveSearchMBIDRemote(ctx context.Context, raw string) (SearchView, bool)
}

func isDirectMBIDQuery(q string) bool {
	if _, ok := domain.ParseTypedMBID(q); ok {
		return true
	}
	return domain.IsValidMBID(q)
}

func (s *Server) handleSearchPage(w http.ResponseWriter, r *http.Request) {
	ctx := httpclient.WithInteractivePriority(r.Context())
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	scope := normalizeSearchScope(r.URL.Query().Get("scope"))
	view, err := s.backend.GetSearch(ctx, q)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	mbidQuery := scope != "local" && q != "" && view.ExactTargetURL == "" && isDirectMBIDQuery(q)
	if mbidQuery {
		if _, ok := s.backend.(searchMBIDResolver); ok && view.Status != "ready" && view.Status != "not_found" && view.Status != "error" {
			view.Status = "loading"
		}
	}
	if view.ExactTargetURL != "" {
		if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Boosted") != "true" {
			w.Header().Set("HX-Redirect", view.ExactTargetURL)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, view.ExactTargetURL, http.StatusSeeOther)
		return
	}
	if scope != "local" && q != "" && view.Status == "idle" && !mbidQuery {
		_ = s.backend.RefreshSearch(ctx, q)
		view, _ = s.backend.GetSearch(ctx, q)
	}
	view.Scope = scope
	roOK, _ := s.rootsWritable(ctx)
	view.RootsReadOnlyMode = !roOK
	MergeUnifiedSearch(&view)
	paginateSearchView(&view, r)
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-History-Restore-Request") != "true" {
		w.Header().Set("HX-Push-Url", r.URL.RequestURI())
	}
	s.renderPage(w, r, "search", map[string]any{
		"Title":       "Search",
		"Nav":         "search",
		"Query":       q,
		"SearchScope": scope,
		"Search":      view,
	})
}

func (s *Server) handleSearchResults(w http.ResponseWriter, r *http.Request) {
	ctx := httpclient.WithInteractivePriority(r.Context())
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	scope := normalizeSearchScope(r.URL.Query().Get("scope"))
	view, err := s.backend.GetSearch(ctx, q)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	if redirectURL := s.resolveSearchMBIDForPoll(ctx, r, q, scope, &view); redirectURL != "" {
		w.Header().Set("HX-Redirect", redirectURL)
		w.WriteHeader(http.StatusOK)
		return
	}
	if scope != "local" && q != "" && view.Status == "idle" {
		_ = s.backend.RefreshSearch(ctx, q)
		view, _ = s.backend.GetSearch(ctx, q)
	}
	view.Scope = scope
	roOK, _ := s.rootsWritable(ctx)
	view.RootsReadOnlyMode = !roOK
	MergeUnifiedSearch(&view)
	paginateSearchView(&view, r)
	t := s.templates["search"]
	if t == nil {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	renderPartialTemplate(w, t, "search_results", view)
}

func (s *Server) resolveSearchMBIDForPoll(ctx context.Context, r *http.Request, q, scope string, view *SearchView) string {
	if scope == "local" || q == "" || view.ExactTargetURL != "" || !isDirectMBIDQuery(q) {
		return ""
	}
	res, ok := s.backend.(searchMBIDResolver)
	if !ok {
		return ""
	}
	rv, found := res.ResolveSearchMBIDRemote(ctx, q)
	if !found {
		if len(view.LocalArtists) == 0 && len(view.LocalAlbums) == 0 && len(view.LocalTracks) == 0 {
			view.Status = "not_found"
			view.Error = "MBID not found on MusicBrainz"
		}
		return ""
	}
	*view = rv
	if view.ExactTargetURL != "" && r.Header.Get("HX-Request") == "true" {
		return view.ExactTargetURL
	}
	return ""
}

func paginateSearchView(view *SearchView, r *http.Request) {
	if view == nil || r == nil {
		return
	}
	parseNum := func(key string) int {
		v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get(key)))
		if err != nil || v < 1 {
			return 1
		}
		return v
	}
	view.UnifiedArtists, view.ArtistPagination = PaginateSlice(view.UnifiedArtists, parseNum("artpage"), 48, 48)
	view.UnifiedAlbums, view.AlbumPagination = PaginateSlice(view.UnifiedAlbums, parseNum("apage"), 48, 48)
	view.UnifiedTracks, view.TrackPagination = PaginateSlice(view.UnifiedTracks, parseNum("tpage"), 50, 50)
}

func (s *Server) handleSearchRefresh(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	q := strings.TrimSpace(r.FormValue("q"))
	scope := strings.TrimSpace(r.FormValue("scope"))
	if scope == "" {
		scope = "unified"
	}
	ctx := httpclient.WithInteractivePriority(r.Context())
	if err := s.backend.RefreshSearch(ctx, q); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	http.Redirect(w, r, "/search?scope="+url.QueryEscape(scope)+"&q="+url.QueryEscape(q), http.StatusSeeOther)
}

func resolveArtistsViewMode(w http.ResponseWriter, r *http.Request, ap *artistsPrefs) string {
	viewMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("view")))
	switch {
	case viewMode == "grid" || viewMode == "list":
		ap.View = viewMode
		setJSONCookie(w, cookieArtistsPrefs, ap, prefsCookieMaxAge)
		return viewMode
	case ap.View == "grid" || ap.View == "list":
		return ap.View
	default:
		return resolveViewMode(w, r)
	}
}

func (s *Server) handleArtistsPage(w http.ResponseWriter, r *http.Request) {
	var ap artistsPrefs
	readJSONCookie(r, cookieArtistsPrefs, &ap)
	viewMode := resolveArtistsViewMode(w, r, &ap)
	artists, err := s.backend.ListArtists(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q != "" {
		ql := strings.ToLower(q)
		filtered := artists[:0]
		for _, a := range artists {
			if strings.Contains(strings.ToLower(a.Name), ql) || strings.Contains(strings.ToLower(a.MBID), ql) {
				filtered = append(filtered, a)
			}
		}
		artists = filtered
	}
	page, limit := parsePageParams(r, 48)
	paged, pg := PaginateSlice(artists, page, limit, 48)
	importNotice := ""
	if imp, err1 := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("imported"))); err1 == nil {
		que, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("queued")))
		skip, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("skipped")))
		if imp > 0 || que > 0 || skip > 0 {
			importNotice = fmt.Sprintf("Artist list processed: %d added immediately, %d queued for MusicBrainz lookup, %d skipped.", imp, que, skip)
		}
	}
	presets, _ := s.backend.ListMonitoringPresets(r.Context())
	s.renderPage(w, r, "artists", map[string]any{
		"Title":             "Artists",
		"Nav":               "artists",
		"View":              viewMode,
		"Artists":           paged,
		"Pagination":        pg,
		"Query":             q,
		"ImportNotice":      importNotice,
		"MonitoringPresets": presets,
		"PrimaryTypes":      domain.PrimaryReleaseTypes,
		"SecondaryTypes":    domain.SecondaryReleaseTypes,
	})
}

func (s *Server) handleAddArtist(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	mbid, ok := parseMBIDParam(w, r.FormValue("mbid"))
	if !ok {
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	asgn := domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	if r.FormValue("rule_mode") != "" || r.FormValue("scope") != "" || r.FormValue("quality_profile") != "" || len(r.Form["primary_types"]) > 0 || len(r.Form["secondary_types"]) > 0 {
		asgn = parseArtistRuleAssignmentFromForm(r)
	}
	if err := s.backend.AddArtist(r.Context(), mbid, name, asgn); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/artists/mbz/"+mbid), "")
}

func (s *Server) handleImportArtistList(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
		if err := r.ParseMultipartForm(2 << 20); err != nil {
			http.Error(w, "invalid upload form", http.StatusBadRequest)
			return
		}
	} else if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	var chunks [][]byte
	if f, _, err := r.FormFile("artist_file"); err == nil {
		data, readErr := io.ReadAll(io.LimitReader(f, 2<<20))
		_ = f.Close()
		if readErr == nil && len(data) > 0 {
			chunks = append(chunks, data)
		}
	}
	if lines := strings.TrimSpace(r.FormValue("artist_lines")); lines != "" {
		chunks = append(chunks, []byte(lines))
	}
	var entries []ArtistListEntry
	for _, chunk := range chunks {
		entries = append(entries, ParseArtistListInput(chunk)...)
	}
	entries = DedupeArtistEntries(entries)
	if len(entries) == 0 {
		http.Error(w, "no artist entries found in file or text", http.StatusBadRequest)
		return
	}
	rule := parseMonitoringRuleFromForm(r)
	if rule.Scope == "" {
		rule = DefaultMonitoringRule()
	}
	res, err := s.backend.ImportArtistList(r.Context(), entries, rule)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/artists?imported=%d&queued=%d&skipped=%d", res.Added, res.QueuedResolve, res.Skipped), http.StatusSeeOther)
}

func (s *Server) handleExportArtistList(w http.ResponseWriter, r *http.Request) {
	artists, err := s.backend.ListArtists(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	format := strings.TrimSpace(r.URL.Query().Get("format"))
	includeDetails := r.URL.Query().Get("details") == "1"
	payload, contentType, filename, err := ExportArtistList(artists, format, includeDetails)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	_, _ = w.Write(payload)
}

func (s *Server) handleBulkMonitoring(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	var mbids []string
	for _, raw := range r.Form["mbids"] {
		norm := domain.NormalizeMBID(raw)
		if domain.IsValidMBID(norm) {
			mbids = append(mbids, norm)
		}
	}
	if len(mbids) > 0 {
		asgn := parseArtistRuleAssignmentFromForm(r)
		if err := s.backend.BulkUpdateArtistRuleAssignments(r.Context(), mbids, asgn); err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
	}
	http.Redirect(w, r, "/artists", http.StatusSeeOther)
}

func canonicalArtistURL(mbid, name string) string {
	norm := domain.NormalizeMBID(mbid)
	if domain.IsValidMBID(norm) {
		return "/artists/mbz/" + norm
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "/library?tab=artists"
	}
	return "/artists/local?name=" + url.QueryEscape(name)
}

func canonicalReleaseURL(releaseMBID string, firstTrackID int64) string {
	norm := domain.NormalizeMBID(releaseMBID)
	if domain.IsValidMBID(norm) {
		return "/releases/mbz/" + norm
	}
	if firstTrackID > 0 {
		return fmt.Sprintf("/albums/local/%d", firstTrackID)
	}
	return "/library?tab=albums"
}

func (s *Server) handleArtistDetailPage(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	detail, err := s.backend.GetArtistDetail(r.Context(), mbid)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	detail.IsLocalOnly = false
	if detail.Artist.MBID == "" {
		detail.Artist.MBID = mbid
	}
	s.renderArtistDetail(w, r, detail, "")
}

func (s *Server) handleLocalArtistDetailPage(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		http.Redirect(w, r, "/library?tab=artists", http.StatusSeeOther)
		return
	}
	s.renderLocalArtistByName(w, r, name)
}

func (s *Server) renderLocalArtistByName(w http.ResponseWriter, r *http.Request, name string) {
	detail, err := s.backend.GetLocalArtistDetail(r.Context(), name, false)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	resolvedMBID := domain.FirstNonEmpty(detail.Artist.MBID, detail.RemoteArtistMBID)
	if domain.IsValidMBID(resolvedMBID) {
		target := canonicalArtistURL(resolvedMBID, name)
		if tab := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tab"))); tab == "library" || tab == "discography" {
			target += "?tab=" + url.QueryEscape(tab)
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	detail.IsLocalOnly = true
	s.renderArtistDetail(w, r, detail, name)
}

func (s *Server) renderArtistDetail(w http.ResponseWriter, r *http.Request, detail ArtistDetailView, fallbackName string) {
	var ap artistsPrefs
	readJSONCookie(r, cookieArtistsPrefs, &ap)
	viewMode := resolveArtistsViewMode(w, r, &ap)
	filter := "all"
	if !detail.IsLocalOnly {
		filter = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("filter")))
		if r.URL.Query().Has("filter") {
			if filter != "owned" && filter != "monitored" {
				filter = "all"
			}
			ap.Filter = filter
			setJSONCookie(w, cookieArtistsPrefs, ap, prefsCookieMaxAge)
		} else if ap.Filter == "owned" || ap.Filter == "monitored" || ap.Filter == "all" {
			filter = ap.Filter
		}
		filter = normalizeArtistFilter(filter)
		filterArtistDetailCards(&detail, filter)
	}
	hasLocal := len(detail.LocalAlbums) > 0 || detail.TrackCount > 0 || len(detail.LocalAlbumsMain) > 0 || len(detail.LocalEPs) > 0 || len(detail.LocalSingles) > 0 || len(detail.LocalCompilations) > 0 || len(detail.LocalLive) > 0 || len(detail.LocalRemixes) > 0 || len(detail.LocalSoundtracks) > 0 || len(detail.LocalAppearsOn) > 0
	tab := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tab")))
	if detail.IsLocalOnly {
		tab = "library"
	} else if tab != "library" && tab != "discography" {
		qFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("filter")))
		switch qFilter {
		case "owned", "monitored":
			tab = "discography"
		default:
			if hasLocal {
				tab = "library"
			} else {
				tab = "discography"
			}
		}
	}
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-History-Restore-Request") != "true" {
		w.Header().Set("HX-Push-Url", r.URL.RequestURI())
	}
	title := domain.FirstNonEmpty(detail.Artist.Name, detail.Profile.Name, fallbackName, "Artist Profile")
	nav := ""
	if r.URL.Query().Get("from") == "monitored" {
		nav = "artists"
	}
	presets, _ := s.backend.ListMonitoringPresets(r.Context())
	s.renderPage(w, r, "artist_detail", map[string]any{
		"Title":             title,
		"Nav":               nav,
		"View":              viewMode,
		"Tab":               tab,
		"HasLocal":          hasLocal,
		"Detail":            detail,
		"Filter":            filter,
		"Message":           r.URL.Query().Get("msg"),
		"Error":             r.URL.Query().Get("err"),
		"MonitoringPresets": presets,
		"PrimaryTypes":      domain.PrimaryReleaseTypes,
		"SecondaryTypes":    domain.SecondaryReleaseTypes,
	})
}

func (s *Server) handleUploadArtistCover(w http.ResponseWriter, r *http.Request) {
	mbid := domain.NormalizeMBID(r.PathValue("mbid"))
	data, ext, _, err := readCoverSubmission(r)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	name := strings.TrimSpace(r.FormValue("artist_name"))
	if err := s.backend.SaveArtistCover(r.Context(), mbid, name, data, ext); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	fallback := canonicalArtistURL(mbid, name)
	redirectWithFlash(w, r, redirectTarget(r, fallback), "Artist photo updated")
}

func (s *Server) handleArtistLookup(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		http.Redirect(w, r, "/search", http.StatusSeeOther)
		return
	}
	ctx := httpclient.WithInteractivePriority(r.Context())
	if artists, err := s.backend.ListArtists(ctx); err == nil {
		for _, a := range artists {
			if strings.EqualFold(strings.TrimSpace(a.Name), q) && domain.IsValidMBID(a.MBID) {
				http.Redirect(w, r, "/artists/mbz/"+a.MBID, http.StatusSeeOther)
				return
			}
		}
	}
	if view, err := s.backend.GetSearch(ctx, q); err == nil {
		for _, a := range view.Result.Artists {
			if strings.EqualFold(strings.TrimSpace(a.Name), q) && domain.IsValidMBID(a.MBID) {
				http.Redirect(w, r, "/artists/mbz/"+a.MBID, http.StatusSeeOther)
				return
			}
		}
		MergeUnifiedSearch(&view)
		for _, ua := range view.UnifiedArtists {
			if strings.EqualFold(strings.TrimSpace(ua.Name), q) && domain.IsValidMBID(ua.MBID) {
				http.Redirect(w, r, "/artists/mbz/"+ua.MBID, http.StatusSeeOther)
				return
			}
		}
		if view.Status == "ready" && len(view.Result.Artists) == 1 && domain.IsValidMBID(view.Result.Artists[0].MBID) {
			http.Redirect(w, r, "/artists/mbz/"+view.Result.Artists[0].MBID, http.StatusSeeOther)
			return
		}
		if view.Status == "idle" {
			_ = s.backend.RefreshSearch(ctx, q)
		}
	}
	http.Redirect(w, r, "/search?scope=remote&q="+url.QueryEscape(q), http.StatusSeeOther)
}

func (s *Server) handleDeleteArtist(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	if r.FormValue("confirm_delete") != "1" || r.FormValue("confirm_step") != "2" {
		if wantsJSON(r) {
			writeJSONError(w, http.StatusBadRequest, "Artist deletion requires step-2 confirmation")
			return
		}
		http.Error(w, "Artist deletion requires two-step confirmation", http.StatusBadRequest)
		return
	}
	if err := s.backend.DeleteArtist(r.Context(), mbid); err != nil {
		if isIdempotentNotFoundErr(err) {
			redirectWithFlash(w, r, redirectTarget(r, "/artists"), "Artist already removed")
			return
		}
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/artists"), "Deleted artist and local albums")
}

func normalizeArtistFilter(filter string) string {
	switch strings.ToLower(strings.TrimSpace(filter)) {
	case "owned", "monitored":
		return strings.ToLower(strings.TrimSpace(filter))
	default:
		return "all"
	}
}

func filterArtistDetailCards(detail *ArtistDetailView, filter string) {
	if detail == nil || (filter != "owned" && filter != "monitored") {
		return
	}
	filterCards := func(cards []DiscographyCard) []DiscographyCard {
		var out []DiscographyCard
		for _, c := range cards {
			isOwned := c.OwnedTracks > 0 || c.StatusLabel == "Owned" || strings.HasPrefix(c.StatusLabel, "Partial")
			if filter == "owned" && isOwned {
				out = append(out, c)
			} else if filter == "monitored" && c.ReleaseGroup.Monitored {
				out = append(out, c)
			}
		}
		return out
	}
	detail.Albums = filterCards(detail.Albums)
	detail.SinglesEPs = filterCards(detail.SinglesEPs)
	detail.Compilations = filterCards(detail.Compilations)
	detail.LiveBootlegs = filterCards(detail.LiveBootlegs)
	detail.AppearsOn = filterCards(detail.AppearsOn)
}

// DiscographySection groups an artist's MusicBrainz release-group cards under a typed heading.
type DiscographySection struct {
	Title string
	Items []DiscographyCard
}

func buildDiscographySections(d ArtistDetailView) []DiscographySection {
	var albums, eps, singles, compilations, live, remixes, soundtracks, appearsOn []DiscographyCard
	place := func(c DiscographyCard) {
		cat := app.ClassifyRGCategory(c.ReleaseGroup.PrimaryType, c.ReleaseGroup.SecondaryTypes)
		if c.TypeBadge == "" {
			c.TypeBadge = app.ReleaseGroupTypeBadge(c.ReleaseGroup.PrimaryType, c.ReleaseGroup.SecondaryTypes, cat)
		}
		switch cat {
		case "ep":
			eps = append(eps, c)
		case "single":
			singles = append(singles, c)
		case "compilation":
			compilations = append(compilations, c)
		case "live":
			live = append(live, c)
		case "remix":
			remixes = append(remixes, c)
		case "soundtrack":
			soundtracks = append(soundtracks, c)
		case "appears_on":
			appearsOn = append(appearsOn, c)
		default:
			albums = append(albums, c)
		}
	}
	for _, c := range d.Albums {
		place(c)
	}
	for _, c := range d.SinglesEPs {
		place(c)
	}
	for _, c := range d.Compilations {
		place(c)
	}
	for _, c := range d.LiveBootlegs {
		place(c)
	}
	for _, c := range d.AppearsOn {
		c.TypeBadge = app.ReleaseGroupTypeBadge(c.ReleaseGroup.PrimaryType, c.ReleaseGroup.SecondaryTypes, "appears_on")
		appearsOn = append(appearsOn, c)
	}

	raw := []DiscographySection{
		{Title: "Albums", Items: albums},
		{Title: "EPs", Items: eps},
		{Title: "Singles", Items: singles},
		{Title: "Compilations", Items: compilations},
		{Title: "Live", Items: live},
		{Title: "Remixes", Items: remixes},
		{Title: "Soundtracks", Items: soundtracks},
		{Title: "Appears On", Items: appearsOn},
	}
	out := make([]DiscographySection, 0, len(raw))
	for _, s := range raw {
		if len(s.Items) > 0 {
			out = append(out, s)
		}
	}
	return out
}

// EditionGroup represents a distinct content edition grouped by (disc_count, track_count).
type EditionGroup struct {
	Representative domain.Release
	Pressings      []domain.Release
	DiscCount      int
	TrackCount     int
	Year           string
	Owned          bool
	IsCurrent      bool
	IsPrimary      bool
	TrackDiff      int
}

func editionTrackCount(rel domain.Release) int {
	if rel.TrackCount > 0 {
		return rel.TrackCount
	}
	return len(rel.Tracks)
}

func editionDiscCount(rel domain.Release) int {
	if rel.DiscCount > 0 {
		return rel.DiscCount
	}
	return 1
}

func editionYear(rel domain.Release) string {
	d := strings.TrimSpace(rel.ReleaseDate)
	if len(d) >= 4 {
		return d[:4]
	}
	return ""
}

func buildEditionGroups(editions []domain.Release, inLib map[string]bool, primaryMBID, currentMBID string, currentTracks int) []EditionGroup {
	if len(editions) == 0 {
		return nil
	}
	if currentTracks <= 0 {
		for _, ed := range editions {
			if ed.MBID == currentMBID {
				currentTracks = editionTrackCount(ed)
				break
			}
		}
	}
	type groupKey struct{ discs, tracks int }
	byKey := make(map[groupKey]int)
	var groups []EditionGroup
	for _, ed := range editions {
		k := groupKey{discs: editionDiscCount(ed), tracks: editionTrackCount(ed)}
		idx, ok := byKey[k]
		if !ok {
			idx = len(groups)
			byKey[k] = idx
			groups = append(groups, EditionGroup{
				Representative: ed,
				DiscCount:      k.discs,
				TrackCount:     k.tracks,
				Year:           editionYear(ed),
			})
		}
		g := &groups[idx]
		g.Pressings = append(g.Pressings, ed)
		if inLib[ed.MBID] {
			g.Owned = true
		}
		switch {
		case ed.MBID == currentMBID:
			g.IsCurrent = true
			g.Representative = ed
		case !g.IsCurrent && inLib[ed.MBID] && !inLib[g.Representative.MBID]:
			g.Representative = ed
		case !g.IsCurrent && !inLib[g.Representative.MBID] && ed.MBID == primaryMBID:
			g.Representative = ed
		}
		if ed.MBID == primaryMBID {
			g.IsPrimary = true
		}
		if y := editionYear(ed); y != "" && (g.Year == "" || y < g.Year) {
			g.Year = y
		}
	}
	for i := range groups {
		if currentTracks > 0 && groups[i].TrackCount > currentTracks {
			groups[i].TrackDiff = groups[i].TrackCount - currentTracks
		}
	}
	return groups
}

func (s *Server) handleArtistDetailDiscography(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	detail, err := s.backend.GetArtistDetail(r.Context(), mbid)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	filter := normalizeArtistFilter(r.URL.Query().Get("filter"))
	filterArtistDetailCards(&detail, filter)
	roOK, _ := s.rootsWritable(r.Context())
	t := s.templates["artist_detail"]
	if t == nil {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	var ap artistsPrefs
	readJSONCookie(r, cookieArtistsPrefs, &ap)
	renderPartialTemplate(w, t, "artist_discography", map[string]any{
		"Detail":            detail,
		"View":              resolveArtistsViewMode(w, r, &ap),
		"Filter":            filter,
		"RootsReadOnlyMode": !roOK,
	})
}

type artistMismatchedAutoMatcher interface {
	AutoMatchArtistMismatchedAlbums(ctx context.Context, artistMBID string) (app.ArtistAutoMatchSummary, error)
}

func (s *Server) handleAutoMatchArtistMismatched(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	matcherSvc, ok := s.backend.(artistMismatchedAutoMatcher)
	if !ok {
		redirectWithFlash(w, r, redirectTarget(r, canonicalArtistURL(mbid, "")), "Auto-match is unavailable")
		return
	}
	sum, err := matcherSvc.AutoMatchArtistMismatchedAlbums(httpclient.WithInteractivePriority(r.Context()), mbid)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	var msg string
	switch {
	case sum.Matched > 0 && sum.Failed == 0 && sum.Skipped == 0:
		msg = fmt.Sprintf("Auto-matched %d album(s)", sum.Matched)
	case sum.Matched > 0:
		msg = fmt.Sprintf("Auto-matched %d album(s); %d skipped, %d failed", sum.Matched, sum.Skipped, sum.Failed)
	case sum.Failed > 0:
		msg = fmt.Sprintf("Auto-match completed with %d failed and %d skipped", sum.Failed, sum.Skipped)
	default:
		msg = fmt.Sprintf("No mismatched albums had a confident release-group match (%d skipped)", sum.Skipped)
	}
	redirectWithFlash(w, r, redirectTarget(r, canonicalArtistURL(mbid, "")), msg)
}

func (s *Server) handleArtistRefresh(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := s.backend.RefreshArtistDetail(httpclient.WithInteractivePriority(r.Context()), mbid); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, canonicalArtistURL(mbid, "")), "Refreshed artist from MusicBrainz")
}

func (s *Server) handleArtistMonitoring(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	asgn := parseArtistRuleAssignmentFromForm(r)
	if err := s.backend.UpdateArtistRuleAssignment(r.Context(), mbid, asgn); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, canonicalArtistURL(mbid, "")), "Saved monitoring rules")
}

func (s *Server) handleToggleArtist(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := s.backend.ToggleArtist(r.Context(), mbid); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, canonicalArtistURL(mbid, "")), "Updated artist monitoring")
}

func (s *Server) handleCheckArtist(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := s.backend.TriggerArtistCheck(r.Context(), mbid); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, canonicalArtistURL(mbid, "")), "Queued artist check")
}

func (s *Server) populateReleasePageState(ctx context.Context, detail *ReleaseDetailView) {
	if detail == nil {
		return
	}
	owned := 0
	missing := 0
	var totalMS int
	recMBIDs := make([]string, 0, len(detail.Tracks))
	for _, tr := range detail.Tracks {
		if tr.Owned {
			owned++
		} else {
			missing++
			if norm := domain.NormalizeMBID(tr.RecordingMBID); norm != "" {
				recMBIDs = append(recMBIDs, norm)
			}
		}
		if tr.DurationMS > 0 {
			totalMS += tr.DurationMS
		}
	}
	detail.OwnedTrackCount = owned
	detail.MissingTrackCount = missing
	detail.TotalDurationMS = totalMS
	if detail.Queued {
		return
	}
	if qLookup, ok := s.backend.(interface {
		LookupQueuedRelease(context.Context, string, string, []string) (bool, string, map[string]bool)
	}); ok {
		relQueued, relStatus, qTracks := qLookup.LookupQueuedRelease(ctx, detail.Release.MBID, detail.ReleaseGroupMBID, recMBIDs)
		detail.Queued = relQueued
		detail.QueuedStatus = relStatus
		detail.QueuedTracks = qTracks
	}
}

func (s *Server) handleReleaseGroupDetailPage(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	selected := domain.NormalizeMBID(r.URL.Query().Get("release"))
	detail, err := s.backend.GetReleaseGroupDetail(r.Context(), mbid, selected)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	s.populateReleasePageState(r.Context(), &detail)
	title := detail.Release.Title
	if title == "" {
		title = "Album Detail"
	}
	s.renderPage(w, r, "release_detail", map[string]any{
		"Title":   title,
		"Nav":     "library",
		"Detail":  detail,
		"Message": r.URL.Query().Get("msg"),
		"Error":   r.URL.Query().Get("err"),
	})
}

func (s *Server) handleReleaseDetailPage(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	detail, err := s.backend.GetReleaseDetail(r.Context(), mbid)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	s.populateReleasePageState(r.Context(), &detail)
	title := detail.Release.Title
	if title == "" {
		title = "Release Detail"
	}
	s.renderPage(w, r, "release_detail", map[string]any{
		"Title":   title,
		"Nav":     "library",
		"Detail":  detail,
		"Message": r.URL.Query().Get("msg"),
		"Error":   r.URL.Query().Get("err"),
	})
}

func (s *Server) handleRefreshRelease(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := s.backend.RefreshReleaseDetail(r.Context(), mbid); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+mbid), "Metadata sync queued")
}

func (s *Server) handleLegacyArtistRedirect(w http.ResponseWriter, r *http.Request) {
	raw := strings.TrimSpace(r.PathValue("mbid"))
	if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
		if resolver, ok := s.backend.(interface {
			GetLocalArtistNameByTrackID(context.Context, int64) (string, string)
		}); ok {
			name, mbid := resolver.GetLocalArtistNameByTrackID(r.Context(), id)
			if domain.IsValidMBID(mbid) {
				http.Redirect(w, r, "/artists/mbz/"+mbid, http.StatusSeeOther)
				return
			}
			if name != "" {
				s.renderLocalArtistByName(w, r, name)
				return
			}
		}
		http.Redirect(w, r, "/library?tab=artists", http.StatusSeeOther)
		return
	}
	mbid, ok := parseMBIDParam(w, raw)
	if !ok {
		return
	}
	target := "/artists/mbz/" + mbid
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

func (s *Server) handleMatchLocalArtist(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	currentName := strings.TrimSpace(r.FormValue("current_name"))
	if r.FormValue("remove_match") == "1" {
		if u, ok := s.backend.(interface {
			UnmatchLocalArtist(context.Context, string) error
		}); ok {
			if err := u.UnmatchLocalArtist(r.Context(), currentName); err != nil {
				redirectWithError(w, r, redirectTarget(r, canonicalArtistURL("", currentName)), FormatUserError(err))
				return
			}
		}
		redirectWithFlash(w, r, redirectTarget(r, canonicalArtistURL("", currentName)), "Removed artist MusicBrainz match")
		return
	}
	mbid := domain.NormalizeMBID(r.FormValue("artist_mbid"))
	canonicalName := strings.TrimSpace(r.FormValue("canonical_name"))
	if !domain.IsValidMBID(mbid) {
		redirectWithError(w, r, redirectTarget(r, canonicalArtistURL("", currentName)), "Valid MusicBrainz Artist MBID required")
		return
	}
	if m, ok := s.backend.(interface {
		MatchLocalArtist(context.Context, string, string, string) error
	}); ok {
		if err := m.MatchLocalArtist(r.Context(), currentName, mbid, canonicalName); err != nil {
			redirectWithError(w, r, redirectTarget(r, canonicalArtistURL("", currentName)), FormatUserError(err))
			return
		}
	}
	redirectWithFlash(w, r, canonicalArtistURL(mbid, currentName), "Matched artist to MusicBrainz")
}

func (s *Server) handleMergeArtists(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	sources := r.Form["source_artists"]
	targetName := strings.TrimSpace(r.FormValue("target_name"))
	targetMBID := domain.NormalizeMBID(r.FormValue("target_mbid"))
	fallback := canonicalArtistURL(targetMBID, targetName)
	if m, ok := s.backend.(interface {
		MergeArtists(context.Context, []string, string, string) (int, int, error)
	}); ok {
		updated, skippedRO, err := m.MergeArtists(r.Context(), sources, targetName, targetMBID)
		if err != nil {
			redirectWithError(w, r, redirectTarget(r, fallback), FormatUserError(err))
			return
		}
		msg := fmt.Sprintf("Merged %d track(s) under %s", updated, targetName)
		if skippedRO > 0 {
			msg += fmt.Sprintf(" (%d read-only linked in DB only)", skippedRO)
		}
		redirectWithFlash(w, r, redirectTarget(r, fallback), msg)
		return
	}
	http.Redirect(w, r, fallback, http.StatusSeeOther)
}

func (s *Server) handleLegacyReleaseRedirect(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	target := "/releases/mbz/" + mbid
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

func (s *Server) handleLocalAlbumDetailPage(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	ref, err := s.backend.ResolveAlbumRef(r.Context(), id)
	if err != nil {
		ref = domain.NewTrackAlbumRef(id)
	}
	if domain.IsValidMBID(ref.ReleaseMBID) {
		target := canonicalReleaseURL(ref.ReleaseMBID, id)
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	detail, err := s.backend.GetLocalAlbumDetail(r.Context(), ref)
	if err != nil {
		writeUserError(w, http.StatusNotFound, err)
		return
	}
	if domain.IsValidMBID(detail.Release.MBID) {
		target := canonicalReleaseURL(detail.Release.MBID, id)
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	title := detail.Release.Title
	if title == "" {
		title = "Album Detail"
	}
	s.renderPage(w, r, "release_detail", map[string]any{
		"Title":   title,
		"Nav":     "library",
		"Detail":  detail,
		"Message": r.URL.Query().Get("msg"),
		"Error":   r.URL.Query().Get("err"),
	})
}

type albumTrackItemJSON struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Artist string `json:"artist"`
}

func writeAlbumTracksJSON(w http.ResponseWriter, detail app.ReleaseDetailView) {
	tracks := make([]albumTrackItemJSON, 0, len(detail.Tracks))
	for _, tr := range detail.Tracks {
		if !tr.Owned || tr.ID <= 0 {
			continue
		}
		tracks = append(tracks, albumTrackItemJSON{
			ID:     tr.ID,
			Title:  tr.Title,
			Artist: domain.FirstNonEmpty(tr.ArtistCredit, detail.Release.ArtistCredit),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tracks": tracks})
}

func (s *Server) handleAPIReleaseTracks(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	detail, err := s.backend.GetReleaseDetail(r.Context(), mbid)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeAlbumTracksJSON(w, detail)
}

func (s *Server) handleAPILocalAlbumTracks(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	ref, err := s.backend.ResolveAlbumRef(r.Context(), id)
	if err != nil {
		ref = domain.NewTrackAlbumRef(id)
	}
	detail, err := s.backend.GetLocalAlbumDetail(r.Context(), ref)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeAlbumTracksJSON(w, detail)
}

func (s *Server) handleHomePage(w http.ResponseWriter, r *http.Request) {
	hv, err := s.backend.GetHome(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	s.renderPage(w, r, "home", map[string]any{
		"Title":   "Home",
		"Nav":     "home",
		"Home":    hv,
		"Message": r.URL.Query().Get("msg"),
		"Error":   r.URL.Query().Get("err"),
	})
}

func renderPartialTemplate(w http.ResponseWriter, tmpl *template.Template, name string, data any) {
	if tmpl == nil {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("ERROR partial template %s: %v", name, err)
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}
