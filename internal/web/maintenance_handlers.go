package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func (s *Server) handleDuplicatesPage(w http.ResponseWriter, r *http.Request) {
	dv, err := s.backend.GetDuplicatesView(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	dv.Message = r.URL.Query().Get("msg")
	tab := strings.TrimSpace(r.URL.Query().Get("tab"))
	shown := dv.Groups
	if tab == "cross" {
		shown = dv.CrossReleaseGroups
	} else {
		tab = "same"
	}
	page, limit := parsePageParams(r, 50)
	shown, pg := PaginateSlice(shown, page, limit, 50)
	s.renderPage(w, r, "duplicates", map[string]any{
		"Title":      "Duplicate Review",
		"Nav":        "duplicates",
		"Duplicates": shown,
		"DupTab":     tab,
		"DupView":    dv,
		"Pagination": pg,
		"Message":    dv.Message,
		"Error":      r.URL.Query().Get("err"),
	})
}

func (s *Server) handleRescanDuplicates(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.TriggerDuplicatesRescan(r.Context()); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, "/duplicates", "Rescan started in background")
}

func (s *Server) handleDeleteDuplicate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	target := strings.TrimSpace(r.FormValue("path"))
	if target == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	if err := s.assertAllWritable([]string{target}); err != nil {
		handlePathGuardError(w, err, true)
		return
	}
	if err := s.backend.DeleteDuplicate(r.Context(), target); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, "/duplicates", "Deleted duplicate")
}

func (s *Server) handleBulkDeleteDuplicates(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	seen := make(map[string]struct{})
	var paths []string
	for _, raw := range r.Form["paths"] {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		redirectWithFlash(w, r, "/duplicates", "No items selected")
		return
	}
	if err := s.assertAllWritable(paths); err != nil {
		handlePathGuardError(w, err, true)
		return
	}
	deleted, err := s.backend.DeleteDuplicatesBulk(r.Context(), paths)
	if err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, "/duplicates", fmt.Sprintf("Deleted %d duplicate(s)", deleted))
}

func (s *Server) handleReviewPage(w http.ResponseWriter, r *http.Request) {
	tab := strings.TrimSpace(r.URL.Query().Get("tab"))
	if tab != "quarantine" {
		tab = "failed"
	}
	items, err := s.backend.ListWanted(r.Context(), string(domain.WantedStatusFailed))
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	qItems, _ := s.backend.ListQuarantine(r.Context())
	itemsTotal := len(items)
	quarantineTotal := len(qItems)
	page, limit := parsePageParams(r, 50)
	var pg PageMeta
	if tab == "quarantine" {
		qItems, pg = PaginateSlice(qItems, page, limit, 50)
	} else {
		items, pg = PaginateSlice(items, page, limit, 50)
	}
	s.renderPage(w, r, "review", map[string]any{
		"Title":           "Manual Review",
		"Nav":             "review",
		"Tab":             tab,
		"Items":           items,
		"Quarantine":      qItems,
		"ItemsTotal":      itemsTotal,
		"QuarantineTotal": quarantineTotal,
		"Pagination":      pg,
		"Message":         r.URL.Query().Get("msg"),
		"Error":           r.URL.Query().Get("err"),
	})
}

func (s *Server) handleSettingsPage(w http.ResponseWriter, r *http.Request) {
	view, err := s.backend.GetSettings(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	if msg := r.URL.Query().Get("msg"); msg != "" {
		view.Message = msg
	}
	tab := strings.TrimSpace(r.URL.Query().Get("tab"))
	if tab == "" {
		tab = "roots"
	}
	s.renderPage(w, r, "settings", map[string]any{
		"Title":          "Settings",
		"SettingsTab":    tab,
		"Nav":            "settings",
		"Settings":       view,
		"PrimaryTypes":   domain.PrimaryReleaseTypes,
		"SecondaryTypes": domain.SecondaryReleaseTypes,
		"ThemePresets":   BuiltinThemePresets(),
	})
}

func (s *Server) handleSavePathRules(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	curView, curErr := s.backend.GetSettings(r.Context())
	rules := curView.PathRules
	if curErr != nil || r.FormValue("path_rules_submitted") == "1" || r.FormValue("monitoring_submitted") != "1" {
		var junk []string
		for _, raw := range strings.Split(r.FormValue("junk_sidecars"), ",") {
			if t := strings.TrimSpace(raw); t != "" {
				junk = append(junk, t)
			}
		}
		rules = tagger.PathRulesConfig{
			StandardTemplate:    strings.TrimSpace(r.FormValue("standard_template")),
			CompilationTemplate: strings.TrimSpace(r.FormValue("compilation_template")),
			SingleTemplate:      strings.TrimSpace(r.FormValue("single_template")),
			JunkSidecars:        junk,
			AllowUnscoped:       r.FormValue("allow_unscoped") == "1" || r.FormValue("allow_unscoped") == "on",
		}
	}
	defaultRule := curView.DefaultRule
	if curErr != nil || r.FormValue("monitoring_submitted") == "1" {
		defaultRule = parseMonitoringRuleFromForm(r)
	}
	if err := s.backend.SavePathRules(r.Context(), rules, defaultRule); err != nil {
		view, vErr := s.backend.GetSettings(r.Context())
		if vErr != nil {
			writeUserError(w, http.StatusBadRequest, err)
			return
		}
		view.PathRules = rules
		view.DefaultRule = defaultRule
		view.Error = err.Error()
		w.WriteHeader(http.StatusBadRequest)
		s.renderPage(w, r, "settings", map[string]any{
			"Title":          "Settings",
			"SettingsTab":    "roots",
			"Nav":            "settings",
			"Settings":       view,
			"PrimaryTypes":   domain.PrimaryReleaseTypes,
			"SecondaryTypes": domain.SecondaryReleaseTypes,
		})
		return
	}
	msg := "Settings saved"
	if r.FormValue("prune_disallowed") == "1" {
		if n, pErr := s.backend.PruneDisallowedWanted(r.Context()); pErr == nil && n > 0 {
			msg = fmt.Sprintf("Settings saved · Pruned %d disallowed queued item(s)", n)
		}
	}
	redirectWithFlash(w, r, "/settings?tab=roots", msg)
}

func (s *Server) handleSaveMonitoringPreset(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	var id int64
	if rawID := strings.TrimSpace(r.FormValue("preset_id")); rawID != "" {
		id, _ = strconv.ParseInt(rawID, 10, 64)
	}
	name := strings.TrimSpace(r.FormValue("preset_name"))
	if name == "" {
		redirectWithFlash(w, r, "/settings?tab=roots", "Preset name is required")
		return
	}
	rule := parseMonitoringRuleFromForm(r)
	if _, err := s.backend.SaveMonitoringPreset(r.Context(), domain.MonitoringPreset{
		ID:   id,
		Name: name,
		Rule: rule,
	}); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	msg := "Saved monitoring preset " + name
	if r.FormValue("prune_disallowed") == "1" {
		if n, pErr := s.backend.PruneDisallowedWanted(r.Context()); pErr == nil && n > 0 {
			msg = fmt.Sprintf("%s · Pruned %d disallowed queued item(s)", msg, n)
		}
	}
	redirectWithFlash(w, r, "/settings?tab=roots", msg)
}

func (s *Server) handlePruneDisallowedWanted(w http.ResponseWriter, r *http.Request) {
	n, err := s.backend.PruneDisallowedWanted(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity?tab=queue"), fmt.Sprintf("Pruned %d disallowed queued item(s)", n))
}

func (s *Server) handleResetLegacyMonitoringRules(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	albumEPOnly := r.FormValue("album_ep_only") == "1"
	n, err := s.backend.ResetLegacyCustomArtistsToDefault(r.Context(), albumEPOnly)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	pruned, _ := s.backend.PruneDisallowedWanted(r.Context())
	msg := fmt.Sprintf("Switched %d artist(s) to Default monitoring", n)
	if pruned > 0 {
		msg = fmt.Sprintf("%s · Pruned %d disallowed queued item(s)", msg, pruned)
	}
	redirectWithFlash(w, r, "/settings?tab=roots", msg)
}

func (s *Server) handleDeleteMonitoringPreset(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid preset id", http.StatusBadRequest)
		return
	}
	if err := s.backend.DeleteMonitoringPreset(r.Context(), id); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, "/settings?tab=roots", "Deleted monitoring preset")
}

func (s *Server) handlePathPreview(w http.ResponseWriter, r *http.Request) {
	tmpl := strings.TrimSpace(r.URL.Query().Get("template"))
	rendered := tagger.FormatPathTemplate("/library", tmpl, tagger.PathTemplateData{
		AlbumArtist: "Example Artist",
		Artist:      "Guest Artist",
		Album:       "Example Album",
		Title:       "Opening Theme",
		DiscNumber:  2,
		TrackNumber: 4,
		MultiDisc:   true,
		Year:        2024,
		ReleaseType: "Album",
	}, ".flac")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<code>" + html.EscapeString(rendered) + "</code>"))
}

func writeOrganizePreviewHTMX(w http.ResponseWriter, plan tagger.OrganizePlan, err error) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	if err != nil {
		b.WriteString(`<div class="flash-toast flash-toast-err" role="alert"><span class="badge badge-err">` + html.EscapeString(FormatUserError(err)) + `</span><button type="button" class="flash-toast-close" aria-label="Dismiss">×</button></div>`)
		_, _ = w.Write([]byte(b.String()))
		return
	}
	cols := tagger.PlanOrganizeCollisions(plan)
	statusCounts := make(map[string]int)
	for _, act := range plan.Actions {
		statusCounts[act.Status]++
	}
	b.WriteString(`<div class="card" style="margin-top:0.75rem;">`)
	b.WriteString(`<div class="actions" style="justify-content:space-between;margin-bottom:0.5rem;">`)
	b.WriteString(`<h4 style="margin:0;">Organize Preview (` + fmt.Sprintf("%d", len(plan.Actions)) + ` evaluated)</h4>`)
	b.WriteString(`<div class="actions">`)
	for st, cnt := range statusCounts {
		b.WriteString(`<span class="badge">` + html.EscapeString(st) + `: ` + fmt.Sprintf("%d", cnt) + `</span>`)
	}
	b.WriteString(`<span class="badge badge-ok">Dry-run complete</span></div></div>`)
	if len(cols) > 0 {
		b.WriteString(`<div class="flash-toast flash-toast-err" role="alert"><span class="badge badge-err">` + fmt.Sprintf("Detected %d destination collision(s); Execute Organize will abort until templates/tags are unique.", len(cols)) + `</span><button type="button" class="flash-toast-close" aria-label="Dismiss">×</button></div>`)
	}
	b.WriteString(`<div class="table-wrap"><table><thead><tr><th>Status</th><th>Source</th><th>Destination</th><th>Reason</th></tr></thead><tbody>`)
	writeOrganizePreviewRows(&b, plan.Actions)
	b.WriteString(`</tbody></table></div></div>`)
	_, _ = w.Write([]byte(b.String()))
}

func writeOrganizePreviewRows(b *strings.Builder, actions []tagger.OrganizeAction) {
	if len(actions) == 0 {
		b.WriteString(`<tr><td colspan="4" class="muted">No files evaluated.</td></tr>`)
		return
	}
	const previewCap = 200
	shown := actions
	if len(shown) > previewCap {
		shown = shown[:previewCap]
	}
	for _, act := range shown {
		b.WriteString(`<tr><td><span class="badge">` + html.EscapeString(act.Status) + `</span></td>`)
		b.WriteString(`<td><code>` + html.EscapeString(act.Src) + `</code></td>`)
		b.WriteString(`<td><code>` + html.EscapeString(act.Dst) + `</code></td>`)
		b.WriteString(`<td class="muted">` + html.EscapeString(act.Reason) + `</td></tr>`)
	}
	if len(actions) > previewCap {
		b.WriteString(`<tr><td colspan="4" class="muted">Showing first ` + fmt.Sprintf("%d of %d", previewCap, len(actions)) + ` actions.</td></tr>`)
	}
}

func (s *Server) handleOrganizePreview(w http.ResponseWriter, r *http.Request) {
	plan, err := s.backend.PreviewOrganize(r.Context())
	if r.Header.Get("HX-Request") == "true" {
		writeOrganizePreviewHTMX(w, plan, err)
		return
	}
	view, vErr := s.backend.GetSettings(r.Context())
	if vErr != nil {
		writeUserError(w, http.StatusInternalServerError, vErr)
		return
	}
	if err != nil {
		view.Error = FormatUserError(err)
		w.WriteHeader(http.StatusBadRequest)
		s.renderPage(w, r, "settings", map[string]any{
			"Title":          "Settings",
			"SettingsTab":    "roots",
			"Nav":            "settings",
			"Settings":       view,
			"PrimaryTypes":   domain.PrimaryReleaseTypes,
			"SecondaryTypes": domain.SecondaryReleaseTypes,
		})
		return
	}
	view.OrganizePlan = &plan
	view.Message = fmt.Sprintf("Dry-run complete: %d action(s) evaluated", len(plan.Actions))
	if cols := tagger.PlanOrganizeCollisions(plan); len(cols) > 0 {
		view.Error = fmt.Sprintf("Detected %d destination collision(s); Execute Organize will abort until templates/tags are unique.", len(cols))
	}
	s.renderPage(w, r, "settings", map[string]any{
		"Title":          "Settings",
		"SettingsTab":    "roots",
		"Nav":            "settings",
		"Settings":       view,
		"PrimaryTypes":   domain.PrimaryReleaseTypes,
		"SecondaryTypes": domain.SecondaryReleaseTypes,
		"ThemePresets":   BuiltinThemePresets(),
	})
}

func (s *Server) handleOrganizeExecute(w http.ResponseWriter, r *http.Request) {
	if asyncOrg, ok := s.backend.(interface{ TriggerOrganizeAsync(context.Context) error }); ok {
		if err := asyncOrg.TriggerOrganizeAsync(r.Context()); err != nil {
			handlePathGuardError(w, err, false)
			return
		}
		redirectWithFlash(w, r, "/settings", "Library organization started in background")
		return
	}
	moved, err := s.backend.ExecuteOrganize(r.Context())
	if err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, "/settings", fmt.Sprintf("Organized %d file(s)", moved))
}

func (s *Server) handleExportBackup(w http.ResponseWriter, r *http.Request) {
	snap, err := s.backend.ExportBackup(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="music-daemon-backup.json"`)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleImportBackup(w http.ResponseWriter, r *http.Request) {
	var body []byte
	var err error
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			http.Error(w, "invalid multipart backup", http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("backup_file")
		if err != nil {
			http.Error(w, "backup_file is required", http.StatusBadRequest)
			return
		}
		defer f.Close()
		body, err = io.ReadAll(io.LimitReader(f, 16<<20))
		if err != nil {
			http.Error(w, "failed reading backup file", http.StatusBadRequest)
			return
		}
	} else {
		body, err = io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if err != nil {
			http.Error(w, "failed reading backup payload", http.StatusBadRequest)
			return
		}
	}
	if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
		gz, gErr := gzip.NewReader(bytes.NewReader(body))
		if gErr != nil {
			http.Error(w, "invalid gzip backup: "+gErr.Error(), http.StatusBadRequest)
			return
		}
		decompressed, rErr := io.ReadAll(io.LimitReader(gz, 16<<20))
		_ = gz.Close()
		if rErr != nil {
			http.Error(w, "failed reading gzip backup: "+rErr.Error(), http.StatusBadRequest)
			return
		}
		body = decompressed
	}
	var snap BackupSnapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		http.Error(w, "invalid JSON backup: "+err.Error(), http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("dry_run") == "1" || r.FormValue("dry_run") == "1" {
		prev := &BackupPreview{
			Artists:     len(snap.Artists),
			Wanted:      len(snap.Wanted),
			HasSettings: snap.PathRules.StandardTemplate != "" || snap.DefaultRule.Scope != "",
			HasDirs:     false,
			ExportedAt:  snap.ExportedAt,
		}
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, prev)
			return
		}
		view, err := s.backend.GetSettings(r.Context())
		if err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
		view.RestorePreview = prev
		view.Message = "Backup restore dry-run preview (no changes applied)"
		s.renderPage(w, r, "settings", map[string]any{
			"Title":       "Settings",
			"Nav":         "settings",
			"Settings":    view,
			"SettingsTab": "backup",
		})
		return
	}
	if err := s.backend.ImportBackup(r.Context(), snap); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "restored", "artists": len(snap.Artists)})
		return
	}
	redirectWithFlash(w, r, "/settings", "Backup restored")
}

type statsPager interface {
	GetStatsPaged(ctx context.Context, smartView string, page, limit int) (StatsView, int, error)
}

func buildPageMeta(total, page, limit int) PageMeta {
	totalPages := 1
	if total > 0 && limit > 0 {
		totalPages = (total + limit - 1) / limit
	}
	if page > totalPages {
		page = totalPages
	}
	return PageMeta{
		Page:       page,
		Limit:      limit,
		Total:      total,
		TotalPages: totalPages,
		HasPrev:    page > 1,
		HasNext:    page < totalPages,
		PrevPage:   page - 1,
		NextPage:   page + 1,
	}
}

func (s *Server) loadStatsPageData(r *http.Request, smart string, page, limit int) (StatsView, PageMeta, error) {
	if smart != "" {
		if pager, ok := s.backend.(statsPager); ok {
			view, total, err := pager.GetStatsPaged(r.Context(), smart, page, limit)
			if err != nil {
				return view, PageMeta{}, err
			}
			return view, buildPageMeta(total, page, limit), nil
		}
	}
	view, err := s.backend.GetStats(r.Context(), smart)
	if err != nil {
		return view, PageMeta{}, err
	}
	var pg PageMeta
	view.Tracks, pg = PaginateSlice(view.Tracks, page, limit, 50)
	return view, pg, nil
}

func (s *Server) handleStatsPage(w http.ResponseWriter, r *http.Request) {
	smart := strings.TrimSpace(r.URL.Query().Get("smart"))
	if smart == "" {
		smart = strings.TrimSpace(r.URL.Query().Get("view"))
	}
	page, limit := parsePageParams(r, 50)
	view, pg, err := s.loadStatsPageData(r, smart, page, limit)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	s.renderPage(w, r, "stats", map[string]any{
		"Title":      "Library Stats",
		"Nav":        "stats",
		"Stats":      view,
		"Pagination": pg,
	})
}

func (s *Server) handleExportM3U(w http.ResponseWriter, r *http.Request) {
	smart := strings.TrimSpace(r.URL.Query().Get("smart"))
	if smart == "" {
		smart = strings.TrimSpace(r.URL.Query().Get("view"))
	}
	if r.URL.Query().Get("track_ids") != "" || r.URL.Query().Get("album_ids") != "" {
		parseCSV := func(raw string) []int64 {
			var out []int64
			for _, part := range strings.Split(raw, ",") {
				if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
					out = append(out, id)
				}
			}
			return out
		}
		m3u, err := s.backend.ExportMultiM3U(r.Context(), parseCSV(r.URL.Query().Get("track_ids")), parseCSV(r.URL.Query().Get("album_ids")))
		if err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="selection.m3u"`)
		_, _ = w.Write([]byte(m3u))
		return
	}
	if rel := strings.TrimSpace(r.URL.Query().Get("release_mbid")); rel != "" {
		smart = "release:" + rel
	} else if tid := strings.TrimSpace(r.URL.Query().Get("track_id")); tid != "" {
		smart = "local:" + tid
	}
	if streamer, ok := s.backend.(interface {
		StreamPlaylistM3U(context.Context, string, io.Writer) error
	}); ok {
		w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="library.m3u"`)
		_ = streamer.StreamPlaylistM3U(r.Context(), smart, w)
		return
	}
	m3u, err := s.backend.ExportPlaylistM3U(r.Context(), smart)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="library.m3u"`)
	_, _ = w.Write([]byte(m3u))
}

func (s *Server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	if streamer, ok := s.backend.(interface {
		StreamInventoryCSV(context.Context, io.Writer) error
	}); ok {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="library.csv"`)
		_ = streamer.StreamInventoryCSV(r.Context(), w)
		return
	}
	csvData, err := s.backend.ExportInventoryCSV(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="library.csv"`)
	_, _ = w.Write([]byte(csvData))
}

func (s *Server) loadAuditPageData(r *http.Request) (AuditView, PageMeta, error) {
	actionFilter := strings.TrimSpace(r.URL.Query().Get("action"))
	actorFilter := strings.TrimSpace(r.URL.Query().Get("actor"))
	page, limit := parsePageParams(r, 50)
	var cursorID int64
	if rawC := strings.TrimSpace(r.URL.Query().Get("cursor")); rawC != "" {
		if parsed, cErr := strconv.ParseInt(rawC, 10, 64); cErr == nil && parsed > 0 {
			cursorID = parsed
		}
	}
	entries, actors, total, nextCursor, err := s.backend.ListAuditPage(r.Context(), actionFilter, actorFilter, limit, cursorID)
	if err != nil {
		return AuditView{}, PageMeta{}, err
	}
	if total == 0 && len(entries) == 0 && actorFilter == "" && cursorID == 0 {
		if fallback, fErr := s.backend.ListAudit(r.Context(), actionFilter); fErr == nil && len(fallback) > 0 {
			entries, pg := PaginateSlice(fallback, page, limit, 50)
			return AuditView{
				Entries:      entries,
				Actors:       actors,
				ActionFilter: actionFilter,
				ActorFilter:  actorFilter,
				Message:      r.URL.Query().Get("msg"),
				Error:        r.URL.Query().Get("err"),
			}, pg, nil
		}
	}
	totalPages := max(1, (total+limit-1)/limit)
	if page > totalPages {
		page = totalPages
	}
	pg := PageMeta{
		Page:       page,
		Limit:      limit,
		Total:      total,
		TotalPages: totalPages,
		HasPrev:    page > 1,
		HasNext:    nextCursor > 0 || page < totalPages,
		PrevPage:   max(1, page-1),
		NextPage:   min(totalPages, page+1),
	}
	if nextCursor > 0 {
		pg.NextCursor = strconv.FormatInt(nextCursor, 10)
	}
	return AuditView{
		Entries:      entries,
		Actors:       actors,
		ActionFilter: actionFilter,
		ActorFilter:  actorFilter,
		Message:      r.URL.Query().Get("msg"),
		Error:        r.URL.Query().Get("err"),
	}, pg, nil
}

func (s *Server) handleAuditPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	q.Set("tab", "audit")
	dest := "/logs?" + q.Encode()
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) handleRevertActorAudit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid form")
		return
	}
	actor := strings.TrimSpace(r.FormValue("actor"))
	if actor == "" {
		redirectWithFlash(w, r, "/audit", "Actor is required")
		return
	}
	summary, err := s.backend.RevertAuditByActor(r.Context(), actor)
	if err != nil {
		handlePathGuardError(w, err, wantsJSON(r))
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, summary)
		return
	}
	msg := fmt.Sprintf("Actor %q: reverted %d action(s)", summary.Actor, summary.Reverted)
	if summary.Skipped > 0 {
		msg += fmt.Sprintf(", skipped %d conflict(s)", summary.Skipped)
	}
	target := "/audit?actor=" + url.QueryEscape(summary.Actor)
	if summary.Skipped > 0 && len(summary.Errors) > 0 {
		http.Redirect(w, r, target+"&msg="+url.QueryEscape(msg)+"&err="+url.QueryEscape(strings.Join(summary.Errors, "; ")), http.StatusSeeOther)
		return
	}
	redirectWithFlash(w, r, target, msg)
}

func (s *Server) handleUndoAudit(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.backend.UndoAudit(r.Context(), id); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, "/audit", "Action reverted")
}

func (s *Server) handleSaveExtendedSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	idleMin, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("idle_grace_minutes")))
	scanMin, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("scan_minutes")))
	discoHr, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("discography_hours")))
	missHr, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("missing_hours")))
	cleanHr, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("cleanup_hours")))
	sleepCfg := worker.SleepConfig{
		Enabled:          r.FormValue("sleep_enabled") == "1" || r.FormValue("sleep_enabled") == "on",
		WindowStart:      strings.TrimSpace(r.FormValue("window_start")),
		WindowEnd:        strings.TrimSpace(r.FormValue("window_end")),
		IdleGraceMinutes: idleMin,
		WebhookURL:       strings.TrimSpace(r.FormValue("webhook_url")),
		ScanMinutes:      scanMin,
		DiscoHours:       discoHr,
		MissingHours:     missHr,
		CleanupHours:     cleanHr,
	}
	maxGenres, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("max_genres")))
	aliases := map[string]string{}
	for _, line := range strings.Split(r.FormValue("genre_aliases"), ",") {
		if k, v, ok := strings.Cut(line, "="); ok {
			if kt, vt := strings.TrimSpace(strings.ToLower(k)), strings.TrimSpace(v); kt != "" && vt != "" {
				aliases[kt] = vt
			}
		}
	}
	var junkKeys []string
	for _, jk := range strings.Split(r.FormValue("junk_tag_keys"), ",") {
		if kt := strings.TrimSpace(jk); kt != "" {
			junkKeys = append(junkKeys, kt)
		}
	}
	hygieneCfg := worker.HygieneConfig{
		GenreAliases:          aliases,
		MaxGenres:             maxGenres,
		StripJunkTags:         r.FormValue("strip_junk_tags") == "1" || r.FormValue("strip_junk_tags") == "on",
		JunkTagKeys:           junkKeys,
		EnableReplayGain:      r.FormValue("enable_replaygain") == "1" || r.FormValue("enable_replaygain") == "on",
		FetchCoverArt:         r.FormValue("fetch_cover_art") == "1" || r.FormValue("fetch_cover_art") == "on",
		EmbedCoverArt:         r.FormValue("embed_cover_art") == "1" || r.FormValue("embed_cover_art") == "on",
		CleanupSlskdDownloads: r.FormValue("cleanup_slskd_downloads") == "1" || r.FormValue("cleanup_slskd_downloads") == "on",
		OnDiskTranscode:       worker.NormalizeOnDiskTranscodeMode(r.FormValue("on_disk_transcode")),
		LyricsMode:            strings.TrimSpace(r.FormValue("lyrics_mode")),
	}
	var countries, media []string
	for _, c := range strings.Split(r.FormValue("preferred_countries"), ",") {
		if ct := strings.TrimSpace(c); ct != "" {
			countries = append(countries, ct)
		}
	}
	for _, m := range strings.Split(r.FormValue("preferred_media"), ",") {
		if mt := strings.TrimSpace(m); mt != "" {
			media = append(media, mt)
		}
	}
	prefs := worker.ReleasePreferences{
		PreferredCountries:  countries,
		PreferredMedia:      media,
		PreferPseudoRelease: r.FormValue("prefer_pseudo_release") == "1" || r.FormValue("prefer_pseudo_release") == "on",
		PerReleaseDedupe:    r.FormValue("per_release_dedupe") == "1" || r.FormValue("per_release_dedupe") == "on",
		CrossReleaseCopy:    r.FormValue("cross_release_copy") == "1" || r.FormValue("cross_release_copy") == "on",
	}
	if err := s.backend.SaveExtendedSettings(r.Context(), sleepCfg, hygieneCfg, prefs); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, "/settings?tab=schedule", "Extended settings saved")
}

func (s *Server) handleTriggerReplayGainPass(w http.ResponseWriter, r *http.Request) {
	n, err := s.backend.TriggerReplayGainPass(r.Context())
	if err != nil {
		redirectWithFlash(w, r, "/settings?tab=schedule", "ReplayGain pass failed: "+err.Error())
		return
	}
	redirectWithFlash(w, r, "/settings?tab=schedule", fmt.Sprintf("ReplayGain pass complete (%d album(s) updated)", n))
}

func (s *Server) handleToggleSleep(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	manual := r.FormValue("manual_sleep") == "1" || r.FormValue("manual_sleep") == "true"
	if err := s.backend.ToggleSleepMode(r.Context(), manual); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, "/settings?tab=schedule", "Sleep mode updated")
}

func (s *Server) handleSaveDailyBackup(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	retain, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("retain_count")))
	if retain <= 0 {
		retain = 7
	}
	cfg := worker.DailyBackupConfig{
		Enabled:     r.FormValue("daily_backup_enabled") == "1",
		RetainCount: min(retain, 90),
	}
	if saver, ok := s.backend.(interface {
		SaveDailyBackupConfig(context.Context, worker.DailyBackupConfig) error
	}); ok {
		if err := saver.SaveDailyBackupConfig(r.Context(), cfg); err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
	}
	redirectWithFlash(w, r, "/settings?tab=backup", "Daily backup settings saved")
}

func (s *Server) handleRefreshSlskdShares(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	if r.URL.Query().Get("inline") == "1" {
		_ = s.backend.RefreshSlskdShares(r.Context())
		s.handleFooterStatus(w, r)
		return
	}
	redir := redirectTarget(r, "/health")
	if err := s.backend.RefreshSlskdShares(r.Context()); err != nil {
		redirectWithFlash(w, r, redir, "slskd share refresh failed: "+FormatUserError(err))
		return
	}
	redirectWithFlash(w, r, redir, "slskd shares refreshed")
}

func (s *Server) handleTestConnection(w http.ResponseWriter, r *http.Request) {
	checks := s.backend.TestConnections(r.Context())
	svc := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("service")))
	if svc != "" {
		if svc == "subsonic" {
			svc = "opensubsonic"
		}
		var filtered []HealthCheckItem
		for _, c := range checks {
			if strings.EqualFold(c.Name, "service:"+svc) || strings.EqualFold(c.Name, svc) {
				filtered = append(filtered, c)
			}
		}
		checks = filtered
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	if svc != "" {
		if len(checks) == 0 {
			b.WriteString(`<span class="badge badge-ok">Reachable</span>`)
		} else {
			for _, h := range checks {
				cls := "badge-err"
				if h.OK {
					cls = "badge-ok"
				}
				b.WriteString(`<span class="badge ` + cls + `">` + html.EscapeString(h.Detail) + `</span> `)
			}
		}
		_, _ = w.Write([]byte(b.String()))
		return
	}
	b.WriteString(`<div id="conn-test-result" class="actions">`)
	if len(checks) == 0 {
		b.WriteString(`<span class="badge badge-ok">System reachable</span>`)
	} else {
		for _, h := range checks {
			cls := "badge-err"
			if h.OK {
				cls = "badge-ok"
			}
			b.WriteString(`<span class="badge ` + cls + `">` + html.EscapeString(h.Name) + `: ` + html.EscapeString(h.Detail) + `</span> `)
		}
	}
	b.WriteString(`</div>`)
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) handleQueueUpgrades(w http.ResponseWriter, r *http.Request) {
	n, err := s.backend.QueueQualityUpgrades(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/stats?smart=below_cutoff"), fmt.Sprintf("Queued %d upgrade(s)", n))
}

func (s *Server) handleQuarantinePage(w http.ResponseWriter, r *http.Request) {
	target := "/review?tab=quarantine"
	if msg := strings.TrimSpace(r.URL.Query().Get("msg")); msg != "" {
		target += "&msg=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) handlePurgeQuarantine(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	p := strings.TrimSpace(r.FormValue("path"))
	if p == "" {
		http.Error(w, "path is required", http.StatusBadRequest)
		return
	}
	if err := s.backend.PurgeQuarantine(r.Context(), p); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, "/quarantine", "Purged quarantined file")
}

func (s *Server) handleRetryQuarantine(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	p := strings.TrimSpace(r.FormValue("path"))
	if err := s.backend.RetryQuarantine(r.Context(), p); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, "/quarantine", "Rescan queued")
}

func (s *Server) handleSaveUpgradePolicy(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	minAge, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("min_age_days")))
	cooldown, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("cooldown_hours")))
	maxRun, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("max_per_run")))
	pol := UpgradePolicy{
		Enabled:            r.FormValue("upgrade_enabled") == "1",
		MinAgeDays:         minAge,
		CooldownHours:      cooldown,
		MaxPerRun:          maxRun,
		SkipReadOnly:       r.FormValue("skip_read_only") == "1",
		RequireReleaseMBID: r.FormValue("require_release_mbid") == "1",
	}
	if err := s.backend.SaveUpgradePolicy(r.Context(), pol); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, "/settings?tab=upgrades", "Upgrade policy saved")
}

func (s *Server) handleForceImportQuarantine(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	path := strings.TrimSpace(r.FormValue("path"))
	mbid := strings.TrimSpace(r.FormValue("release_mbid"))
	if err := s.backend.ForceImportQuarantine(r.Context(), path, mbid); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	msg := "Force-imported file and queued rescan"
	if mbid != "" {
		msg = "Attached to release and queued rescan"
	}
	redirectWithFlash(w, r, "/quarantine", msg)
}

func (s *Server) handleFingerprintQuarantine(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid form")
		return
	}
	p := strings.TrimSpace(r.FormValue("path"))
	if p == "" {
		writeJSONError(w, http.StatusBadRequest, "path required")
		return
	}
	matches, err := s.backend.FingerprintQuarantine(r.Context(), p)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "matches": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"matches": matches})
}

func (s *Server) handleLibraryHealthPage(w http.ResponseWriter, r *http.Request) {
	tab := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("tab")))
	switch tab {
	case "jobs", "corrupt", "missing_tags", "missing_covers", "missing_mbids":
	default:
		tab = "overview"
	}
	page, limit := parsePageParams(r, 50)
	view := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("view")))
	if tab == "missing_mbids" && view != "tracks" {
		view = "albums"
	}
	coverFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("cover_filter")))
	if coverFilter != "embedded_only" {
		coverFilter = ""
	}
	var (
		hv       LibraryHealthView
		err      error
		footer   FooterStatus
		hasShell bool
		wg       sync.WaitGroup
	)
	ctx := r.Context()
	wg.Add(1)
	go func(ctx context.Context) {
		defer wg.Done()
		hv, err = s.backend.GetLibraryHealthTab(ctx, tab, page, limit)
	}(ctx)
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
		hv.MissingCovers = FilterMissingCoverAlbums(DeduplicateMissingCoverAlbums(hv.MissingCovers), coverFilter)
		hv.CoverFilter = coverFilter
		if hv.MissingCoversTotal == 0 || strings.EqualFold(strings.TrimSpace(coverFilter), "embedded_only") {
			hv.MissingCoversTotal = len(hv.MissingCovers)
		}
	}
	if tab == "missing_mbids" {
		hv.MissingMBIDView = view
		if len(hv.MissingMBIDAlbums) == 0 && len(hv.MissingMBIDs) > 0 {
			hv.MissingMBIDAlbums = GroupMissingMBIDTracksByAlbum(hv.MissingMBIDs)
		}
	}
	counts := map[string]int{
		"jobs":           max(hv.JobsTotal, len(hv.Jobs)),
		"corrupt":        max(hv.CorruptTotal, len(hv.CorruptTracks)),
		"missing_tags":   max(hv.MissingTagsTotal, len(hv.MissingTags)),
		"missing_covers": max(hv.MissingCoversTotal, len(hv.MissingCovers)),
		"missing_mbids":  max(hv.MissingMBIDsTotal, len(hv.MissingMBIDs)),
	}
	pg := paginateHealthTabView(&hv, tab, view, page, limit, counts)
	baseURL := "/maintenance/health?tab=" + url.QueryEscape(tab)
	if tab == "missing_mbids" && view != "" {
		baseURL += "&view=" + url.QueryEscape(view)
	}
	if tab == "missing_covers" && coverFilter != "" {
		baseURL += "&cover_filter=" + url.QueryEscape(coverFilter)
	}
	retURL := baseURL
	if tab != "overview" {
		retURL += fmt.Sprintf("&page=%d&limit=%d", pg.Page, pg.Limit)
	}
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
		"Message":           strings.TrimSpace(r.URL.Query().Get("msg")),
	}
	if hasShell {
		pageData["Footer"] = footer
	}
	s.renderPage(w, r, "health", pageData)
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
		writeUserError(w, http.StatusInternalServerError, err)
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

func (s *Server) handleTestWebhook(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	rawURL := strings.TrimSpace(r.FormValue("webhook_url"))
	if rawURL == "" {
		if sv, err := s.backend.GetSettings(r.Context()); err == nil {
			rawURL = strings.TrimSpace(sv.SleepConfig.WebhookURL)
		}
	}
	client := s.webhookClient
	if client == nil {
		if _, err := httpclient.ValidateExternalURL(rawURL); err != nil {
			http.Error(w, "valid external http(s) webhook_url is required: "+err.Error(), http.StatusBadRequest)
			return
		}
		client = httpclient.NewSafeClient(5 * time.Second)
	}
	payload := []byte(`{"event":"test_webhook","service":"music-daemon"}`)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, rawURL, bytes.NewReader(payload))
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		redirectWithFlash(w, r, "/settings?tab=schedule", "Webhook test failed: "+FormatUserError(err))
		return
	}
	_ = resp.Body.Close()
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     resp.StatusCode >= 200 && resp.StatusCode < 300,
			"status": resp.StatusCode,
		})
		return
	}
	redirectWithFlash(w, r, "/settings?tab=schedule", fmt.Sprintf("Webhook responded with HTTP %d", resp.StatusCode))
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.prometheusMetrics {
		http.NotFound(w, r)
		return
	}
	hv, err := s.backend.GetHome(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_library_tracks_total Total indexed tracks\n# TYPE music_daemon_library_tracks_total gauge\nmusic_daemon_library_tracks_total %d\n", hv.Stats.Tracks)
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_library_albums_total Total indexed release groups\n# TYPE music_daemon_library_albums_total gauge\nmusic_daemon_library_albums_total %d\n", hv.Stats.ReleaseGroups)
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_library_artists_total Total artists\n# TYPE music_daemon_library_artists_total gauge\nmusic_daemon_library_artists_total %d\n", hv.Stats.Artists)
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_library_bytes_total Total indexed audio bytes\n# TYPE music_daemon_library_bytes_total gauge\nmusic_daemon_library_bytes_total %d\n", hv.Stats.TotalBytes)
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_quarantine_items_total Items in quarantine\n# TYPE music_daemon_quarantine_items_total gauge\nmusic_daemon_quarantine_items_total %d\n", hv.QuarantineCnt)
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_wanted_failed_total Failed wanted items\n# TYPE music_daemon_wanted_failed_total gauge\nmusic_daemon_wanted_failed_total %d\n", hv.FailedWanted)
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_jobs_failed_total Failed background jobs\n# TYPE music_daemon_jobs_failed_total gauge\nmusic_daemon_jobs_failed_total %d\n", hv.FailedJobs)
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_storage_free_bytes Free bytes on music storage\n# TYPE music_daemon_storage_free_bytes gauge\nmusic_daemon_storage_free_bytes %d\n", hv.Footer.FreeBytes)
	_, _ = fmt.Fprintf(w, "# HELP music_daemon_storage_total_bytes Total bytes on music storage\n# TYPE music_daemon_storage_total_bytes gauge\nmusic_daemon_storage_total_bytes %d\n", hv.Footer.TotalBytes)
}

func (s *Server) handleSaveCoverSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	cfg := coverart.DefaultConfig()
	cfg.EnabledProviders = map[string]bool{
		"caa":    r.FormValue("prov_caa") == "1",
		"itunes": r.FormValue("prov_itunes") == "1",
		"fanart": r.FormValue("prov_fanart") == "1",
		"deezer": r.FormValue("prov_deezer") == "1",
		"local":  r.FormValue("prov_local") == "1",
	}
	var prio []string
	for _, p := range strings.Split(r.FormValue("priority"), ",") {
		if t := strings.TrimSpace(strings.ToLower(p)); t != "" {
			prio = append(prio, t)
		}
	}
	if len(prio) > 0 {
		cfg.Priority = prio
	}
	cfg.FanartTVAPIKey = strings.TrimSpace(r.FormValue("fanart_tv_api_key"))
	cfg.DeezerARL = strings.TrimSpace(r.FormValue("deezer_arl"))
	if mr, err := strconv.Atoi(strings.TrimSpace(r.FormValue("min_resolution"))); err == nil && mr > 0 {
		cfg.MinResolution = mr
	}
	if err := s.backend.SaveCoverArtConfig(r.Context(), cfg); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, "/settings?tab=downloaders", "Cover art settings saved")
}

func (s *Server) handleSaveLyricsSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid form")
		return
	}
	cfg := lyrics.DefaultConfig()
	cfg.EnabledProviders = map[string]bool{
		lyrics.ProviderLRCLIB:    r.FormValue("prov_lrclib") == "1",
		lyrics.ProviderNetEase:   r.FormValue("prov_netease") == "1",
		lyrics.ProviderLyricsOVH: r.FormValue("prov_lyricsovh") == "1",
	}
	var prio []string
	for _, p := range strings.Split(r.FormValue("priority"), ",") {
		if t := strings.TrimSpace(strings.ToLower(p)); t != "" {
			prio = append(prio, t)
		}
	}
	if len(prio) > 0 {
		cfg.Priority = prio
	}
	if err := s.backend.SaveLyricsConfig(r.Context(), cfg); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	redirectWithFlash(w, r, "/settings?tab=schedule", "Lyrics provider settings saved")
}
