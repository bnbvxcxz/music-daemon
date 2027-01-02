package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/bnbvxcxz/music-daemon/internal/app"
)

type storageViewProvider interface {
	GetStorageView(ctx context.Context, q app.StorageQuery) (app.StorageView, error)
}

type storageDirCacheInvalidator interface {
	InvalidateStorageDirCache()
}

func (s *Server) handleRefreshStorageDirs(w http.ResponseWriter, r *http.Request) {
	if inv, ok := s.backend.(storageDirCacheInvalidator); ok {
		inv.InvalidateStorageDirCache()
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health?tab=storage"), "Refreshed directory size summary")
}

func (s *Server) loadStorageTabView(ctx context.Context, sq app.StorageQuery) app.StorageView {
	if sp, ok := s.backend.(storageViewProvider); ok {
		if got, err := sp.GetStorageView(ctx, sq); err == nil {
			return got
		}
	}
	norm := app.NormalizeStorageQuery(sq, false)
	return app.StorageView{
		Mode:             norm.Mode,
		Sort:             norm.Sort,
		Filter:           norm.Filter,
		PlayCountsStatus: "unconfigured",
	}
}

func appendStorageBaseURL(baseURL string, sv app.StorageView) string {
	if sv.Mode != "" {
		baseURL += "&mode=" + url.QueryEscape(sv.Mode)
	}
	if sv.Sort != "" {
		baseURL += "&sort=" + url.QueryEscape(sv.Sort)
	}
	if sv.Filter != "" && sv.Filter != "all" {
		baseURL += "&filter=" + url.QueryEscape(sv.Filter)
	}
	return baseURL
}

func (s *Server) handleLibraryHealthPage(w http.ResponseWriter, r *http.Request) {
	tab := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tab")))
	switch tab {
	case "jobs", "corrupt", "missing_tags", "missing_covers", "missing_mbids", "storage":
	default:
		tab = "overview"
	}
	page, limit := parsePageParams(r, 50)
	view := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("view")))
	if tab == "missing_mbids" && view != "tracks" {
		view = "albums"
	}
	coverFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("cover_filter")))
	switch coverFilter {
	case "embedded_only", "cached_only", "sidecar_only":
	default:
		coverFilter = ""
	}
	showDismissed := tab == "missing_mbids" && r.URL.Query().Get("dismissed") == "1"
	backendTab := tab
	if showDismissed {
		backendTab = "missing_mbids_dismissed"
	}
	var (
		hv       LibraryHealthView
		sv       app.StorageView
		err      error
		footer   FooterStatus
		hasShell bool
		wg       sync.WaitGroup
	)
	sq := app.StorageQuery{
		Mode:   r.URL.Query().Get("mode"),
		Sort:   r.URL.Query().Get("sort"),
		Filter: r.URL.Query().Get("filter"),
	}
	ctx := r.Context()
	wg.Add(1)
	go func(ctx context.Context) {
		defer wg.Done()
		hv, err = s.backend.GetLibraryHealth(ctx, backendTab, page, limit)
	}(ctx)
	if tab == "storage" {
		wg.Add(1)
		go func(ctx context.Context) {
			defer wg.Done()
			sv = s.loadStorageTabView(ctx, sq)
		}(ctx)
	}
	if r.Header.Get("HX-Boosted") != "true" || r.Header.Get("HX-Target") != "main-content" {
		hasShell = true
		wg.Add(1)
		go func(ctx context.Context) {
			defer wg.Done()
			footer = s.applyRuntimeSaturation(s.backend.FooterStatus(ctx))
		}(ctx)
	}
	wg.Wait()
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	if tab == "missing_covers" {
		deduped := DeduplicateMissingCoverAlbums(hv.MissingCovers)
		hv.MissingCoverCounts = CountMissingCoverStates(deduped)
		hv.MissingCovers = FilterMissingCoverAlbums(deduped, coverFilter)
		hv.CoverFilter = coverFilter
		if hv.MissingCoversTotal == 0 || coverFilter != "" {
			hv.MissingCoversTotal = len(hv.MissingCovers)
		}
	}
	if tab == "missing_mbids" {
		filterMissingMBIDsByDismissed(&hv, view, showDismissed)
	}
	counts := map[string]int{
		"jobs":           max(hv.JobsTotal, len(hv.Jobs)),
		"corrupt":        max(hv.CorruptTotal, len(hv.CorruptTracks)),
		"missing_tags":   max(hv.MissingTagsTotal, len(hv.MissingTags)),
		"missing_covers": max(hv.MissingCoversTotal, len(hv.MissingCovers)),
		"missing_mbids":  max(hv.MissingMBIDsTotal, len(hv.MissingMBIDs)),
	}
	if showDismissed {
		counts["missing_mbids"] = hv.MissingMBIDsTotal
	}
	pg := paginateHealthTabView(&hv, tab, view, page, limit, counts)
	baseURL := "/maintenance/health?tab=" + url.QueryEscape(tab)
	if tab == "missing_mbids" && view != "" {
		baseURL += "&view=" + url.QueryEscape(view)
	}
	if showDismissed {
		baseURL += "&dismissed=1"
	}
	if tab == "missing_covers" && coverFilter != "" {
		baseURL += "&cover_filter=" + url.QueryEscape(coverFilter)
	}
	if tab == "storage" {
		baseURL = appendStorageBaseURL(baseURL, sv)
	}
	retURL := baseURL
	if tab != "overview" && tab != "storage" {
		retURL += fmt.Sprintf("&page=%d&limit=%d", pg.Page, pg.Limit)
	}
	pageData := buildHealthPageData(hv, tab, view, coverFilter, counts, retURL, baseURL, pg, strings.TrimSpace(r.URL.Query().Get("msg")), footer, hasShell)
	pageData["ShowDismissed"] = showDismissed
	if tab == "storage" {
		pageData["Storage"] = sv
	}
	s.renderPage(w, r, "health", pageData)
}

func buildHealthPageData(hv LibraryHealthView, tab, view, coverFilter string, counts map[string]int, retURL, baseURL string, pg PageMeta, msg string, footer FooterStatus, hasShell bool) map[string]any {
	pageData := map[string]any{
		"Title":             "Library Health",
		"Nav":               "health",
		"Health":            hv,
		"HealthTab":         tab,
		"HealthView":        view,
		"CoverFilter":       coverFilter,
		"HealthCounts":      counts,
		"HealthReturnURL":   retURL,
		"PaginationBaseURL": baseURL,
		"Pagination":        pg,
		"Message":           msg,
	}
	if hasShell {
		pageData["Footer"] = footer
	}
	return pageData
}

func paginateHealthTabView(hv *LibraryHealthView, tab, view string, page, limit int, counts map[string]int) PageMeta {
	paginateHealth := func(sliceLen, total int) PageMeta {
		if sliceLen > limit {
			return BuildPageMeta(page, limit, sliceLen)
		}
		return BuildPageMeta(page, limit, total)
	}
	var pg PageMeta
	switch tab {
	case "jobs":
		if len(hv.Jobs) > limit {
			hv.Jobs, pg = PaginateSlice(hv.Jobs, page, limit, 50)
		} else {
			pg = paginateHealth(len(hv.Jobs), counts["jobs"])
		}
	case "corrupt":
		if len(hv.CorruptTracks) > limit {
			hv.CorruptTracks, pg = PaginateSlice(hv.CorruptTracks, page, limit, 50)
		} else {
			pg = paginateHealth(len(hv.CorruptTracks), counts["corrupt"])
		}
	case "missing_tags":
		if len(hv.MissingTags) > limit {
			hv.MissingTags, pg = PaginateSlice(hv.MissingTags, page, limit, 50)
		} else {
			pg = paginateHealth(len(hv.MissingTags), counts["missing_tags"])
		}
	case "missing_covers":
		if len(hv.MissingCovers) > limit {
			hv.MissingCovers, pg = PaginateSlice(hv.MissingCovers, page, limit, 50)
		} else {
			pg = paginateHealth(len(hv.MissingCovers), counts["missing_covers"])
		}
	case "missing_mbids":
		if view == "tracks" {
			if len(hv.MissingMBIDs) > limit {
				hv.MissingMBIDs, pg = PaginateSlice(hv.MissingMBIDs, page, limit, 50)
			} else {
				pg = paginateHealth(len(hv.MissingMBIDs), counts["missing_mbids"])
			}
		} else {
			hv.MissingMBIDAlbums, pg = PaginateSlice(hv.MissingMBIDAlbums, page, limit, 50)
		}
	}
	return pg
}

func (s *Server) handleDeleteAllCorruptTracks(w http.ResponseWriter, r *http.Request) {
	deleted, skippedRO, err := s.backend.DeleteAllCorruptTracks(r.Context())
	if err != nil && deleted == 0 {
		handlePathGuardError(w, err, false)
		return
	}
	msg := fmt.Sprintf("Deleted %d corrupt track(s)", deleted)
	if skippedRO > 0 {
		msg += fmt.Sprintf(" (%d read-only skipped)", skippedRO)
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health?tab=corrupt"), msg)
}

func (s *Server) handleRetryCorruptTrack(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	fixed, err := s.backend.RetryCorruptTrack(r.Context(), id)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	msg := fmt.Sprintf("Track #%d still fails duration probe", id)
	if fixed {
		msg = fmt.Sprintf("Track #%d passed re-probe and was cleared", id)
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health?tab=corrupt"), msg)
}

func (s *Server) handleRetryAllCorruptTracks(w http.ResponseWriter, r *http.Request) {
	checked, fixed, err := s.backend.RetryAllCorruptTracks(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health?tab=corrupt"), fmt.Sprintf("Re-probed %d track(s): %d cleared", checked, fixed))
}

func (s *Server) handleRetryHealthJob(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.backend.RetryHealthJob(r.Context(), id); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health"), fmt.Sprintf("Requeued job #%d", id))
}

func (s *Server) handleRetryAllHealthJobs(w http.ResponseWriter, r *http.Request) {
	n, err := s.backend.RetryAllHealthJobs(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health?tab=jobs"), fmt.Sprintf("Requeued %d failed/stale job(s)", n))
}

func (s *Server) handleDismissHealthJob(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.backend.DismissHealthJob(r.Context(), id); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health"), fmt.Sprintf("Dismissed job #%d", id))
}

func (s *Server) handleClearHealthJobs(w http.ResponseWriter, r *http.Request) {
	n, err := s.backend.ClearHealthJobs(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health"), fmt.Sprintf("Cleared %d failed/stale job(s)", n))
}

func filterMissingMBIDsByDismissed(hv *LibraryHealthView, view string, showDismissed bool) {
	hv.MissingMBIDView = view
	filtered := make([]LibraryTrackRow, 0, len(hv.MissingMBIDs))
	for _, tr := range hv.MissingMBIDs {
		if tr.IgnoreMBMatching == showDismissed {
			filtered = append(filtered, tr)
		}
	}
	hv.MissingMBIDs = filtered
	if showDismissed || (len(hv.MissingMBIDAlbums) == 0 && len(hv.MissingMBIDs) > 0) {
		hv.MissingMBIDAlbums = GroupMissingMBIDTracksByAlbum(hv.MissingMBIDs)
	}
}
