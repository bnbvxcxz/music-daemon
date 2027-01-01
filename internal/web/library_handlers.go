package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/app"
)

func saveLibraryPrefsCookie(w http.ResponseWriter, qp url.Values, prefs libraryPrefs, tab, artistMode, sortBy, dir, genre, albumView string, groupRG bool) {
	if tab != "" {
		prefs.Tab = tab
	}
	if sortBy != "" {
		prefs.Sort = sortBy
	}
	if dir != "" {
		prefs.Dir = dir
	}
	if qp.Has("genre") {
		prefs.Genre = genre
	} else if qp.Has("tab") {
		prefs.Genre = ""
	}
	if artistMode != "" {
		prefs.ArtistMode = artistMode
	}
	if albumView != "" {
		prefs.AlbumView = albumView
	}
	rg := groupRG
	prefs.GroupByRG = &rg
	setJSONCookie(w, cookieLibraryPrefs, prefs, prefsCookieMaxAge)
}

func (s *Server) handleLibraryPage(w http.ResponseWriter, r *http.Request) {
	var prefs libraryPrefs
	readJSONCookie(r, cookieLibraryPrefs, &prefs)
	qp := r.URL.Query()

	groupRG := false
	if qp.Get("group_rg_submitted") == "1" {
		groupRG = qp.Get("group_rg") == "1"
		http.SetCookie(w, &http.Cookie{
			Name:     "md_group_rg",
			Value:    map[bool]string{true: "1", false: "0"}[groupRG],
			Path:     "/",
			MaxAge:   prefsCookieMaxAge,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
	} else if qp.Has("group_rg") {
		groupRG = qp.Get("group_rg") == "1"
	} else if prefs.GroupByRG != nil {
		groupRG = *prefs.GroupByRG
	} else if c, err := r.Cookie("md_group_rg"); err == nil && c.Value == "1" {
		groupRG = true
	}

	tab := qp.Get("tab")
	if tab == "merge_candidates" {
		http.Redirect(w, r, "/review?tab=cleanup", http.StatusSeeOther)
		return
	}
	if !qp.Has("tab") && prefs.Tab != "" {
		tab = prefs.Tab
	}
	if tab == "merge_candidates" {
		tab = "overview"
	}
	artistMode := qp.Get("artist_mode")
	if !qp.Has("artist_mode") && prefs.ArtistMode != "" {
		artistMode = prefs.ArtistMode
	}
	sortBy := qp.Get("sort")
	if !qp.Has("sort") && (!qp.Has("tab") || qp.Get("tab") == prefs.Tab) && prefs.Sort != "" {
		sortBy = prefs.Sort
	}
	dir := qp.Get("dir")
	if !qp.Has("dir") && (!qp.Has("tab") || qp.Get("tab") == prefs.Tab) && prefs.Dir != "" {
		dir = prefs.Dir
	}
	genre := qp.Get("genre")
	if !qp.Has("genre") && !qp.Has("tab") && prefs.Genre != "" {
		genre = prefs.Genre
	}
	albumView := qp.Get("view")
	if !qp.Has("view") && prefs.AlbumView != "" {
		albumView = prefs.AlbumView
	}

	if qp.Has("tab") || qp.Has("sort") || qp.Has("dir") || qp.Has("genre") || qp.Has("artist_mode") || qp.Has("view") || qp.Has("group_rg") || qp.Get("group_rg_submitted") == "1" {
		saveLibraryPrefsCookie(w, qp, prefs, tab, artistMode, sortBy, dir, genre, albumView, groupRG)
	}

	page, limit := parsePageParams(r, 48)
	q := LibraryQuery{
		Tab:           tab,
		FolderPath:    strings.TrimSpace(qp.Get("folder")),
		ArtistMode:    artistMode,
		Sort:          sortBy,
		Dir:           dir,
		Genre:         genre,
		Query:         qp.Get("q"),
		GroupByRG:     groupRG,
		View:          albumView,
		Starred:       qp.Get("starred") == "1",
		StarredCutoff: qp.Get("starred_cutoff") == "1",
		Dismissed:     qp.Get("dismissed") == "1",
		Page:          page,
		Limit:         limit,
		Cursor:        strings.TrimSpace(qp.Get("cursor")),
	}
	view, err := s.backend.GetLibrary(r.Context(), q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.invalidateRootsCache()
	view.Message = qp.Get("msg")
	view.Error = qp.Get("err")
	var statsView StatsView
	if view.Query.Tab == "overview" || view.Query.Tab == "" {
		statsView, _, _ = s.loadStatsPageData(r, "", 1, 50)
	}
	s.renderPage(w, r, "library", map[string]any{
		"Title":   "Library",
		"Nav":     "library",
		"Library": view,
		"Stats":   statsView,
	})
}

func resolveScanRedirectTarget(r *http.Request) string {
	target := strings.TrimSpace(r.FormValue("redirect"))
	if isSafeRedirect(target) {
		return target
	}
	ref := r.Referer()
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil || !isSafeRedirect(u.Path) {
		return ""
	}
	if u.RawQuery != "" {
		return u.Path + "?" + u.RawQuery
	}
	return u.Path
}

type fullLibraryScanner interface {
	TriggerFullLibraryScan(ctx context.Context) error
}

func (s *Server) handleLibraryScan(w http.ResponseWriter, r *http.Request) {
	full := r.URL.Query().Get("full") == "1" || r.FormValue("full") == "1"
	var err error
	if full {
		if fs, ok := s.backend.(fullLibraryScanner); ok {
			err = fs.TriggerFullLibraryScan(r.Context())
		} else {
			err = s.backend.TriggerLibraryScan(r.Context())
		}
	} else {
		err = s.backend.TriggerLibraryScan(r.Context())
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.invalidateRootsCache()
	if r.URL.Query().Get("inline") == "1" {
		setHXToast(w, "Library scan started", false)
		s.handleFooterStatus(w, r)
		return
	}
	target := resolveScanRedirectTarget(r)
	if target == "" {
		target = "/library"
	}
	redirectWithFlash(w, r, target, "Library scan started")
}

func (s *Server) handleSaveDownloaders(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	cur, err := s.backend.GetSettings(r.Context())
	var cfg DownloaderConfig
	if err == nil {
		cfg = NormalizeDownloaderConfig(cur.Downloaders)
	} else {
		cfg = DefaultDownloaderConfig()
	}
	sec := strings.TrimSpace(r.FormValue("section"))
	if sec == "" || sec == "slskd" {
		cfg.SlskdURL = strings.TrimSpace(r.FormValue("slskd_url"))
		if key := strings.TrimSpace(r.FormValue("slskd_api_key")); key != "" {
			cfg.SlskdAPIKey = key
		}
		cfg.SlskdDownloadRoot = strings.TrimSpace(r.FormValue("slskd_download_root"))
		cfg.SlskdLocalDownloadRoot = strings.TrimSpace(r.FormValue("slskd_local_download_root"))
	}
	if sec == "" || sec == "ytdlp" {
		cfg.YtdlpBin = strings.TrimSpace(r.FormValue("ytdlp_bin"))
		cfg.YtdlpCookies = strings.TrimSpace(r.FormValue("ytdlp_cookies"))
	}
	if sec == "" || sec == "subsonic" {
		cfg.SubsonicURL = strings.TrimSpace(r.FormValue("subsonic_url"))
		cfg.SubsonicUser = strings.TrimSpace(r.FormValue("subsonic_user"))
		if pass := strings.TrimSpace(r.FormValue("subsonic_pass")); pass != "" {
			cfg.SubsonicPass = pass
		}
	}
	if sec == "" || sec == "acoustid" {
		if key := strings.TrimSpace(r.FormValue("acoustid_api_key")); key != "" {
			cfg.AcoustIDAPIKey = key
		}
	}
	if sec == "" || sec == "listenbrainz" {
		cfg.ListenBrainzURL = strings.TrimSpace(r.FormValue("listenbrainz_url"))
	}
	if r.FormValue("has_source_controls") == "1" {
		cfg.EnabledSources = map[string]bool{
			"slskd":    r.FormValue("src_slskd") == "1",
			"ytdlp":    r.FormValue("src_ytdlp") == "1",
			"subsonic": r.FormValue("src_subsonic") == "1",
			"acoustid": r.FormValue("src_acoustid") == "1",
		}
		var prio []string
		for _, p := range strings.Split(r.FormValue("downloader_priority"), ",") {
			if t := strings.TrimSpace(strings.ToLower(p)); t != "" {
				prio = append(prio, t)
			}
		}
		if len(prio) > 0 {
			cfg.Priority = prio
		}
	}
	cfg = NormalizeDownloaderConfig(cfg)
	if err := s.backend.SaveDownloaderConfig(r.Context(), cfg); err != nil {
		if errors.Is(err, app.ErrInvalidYtdlpBinary) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.invalidateRootsCache()
	redirectWithFlash(w, r, "/settings?tab=downloaders", "Downloader settings saved")
}

func (s *Server) handleSaveDirectories(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	var ro []string
	for _, raw := range strings.Split(r.FormValue("read_only_roots"), ",") {
		if t := strings.TrimSpace(raw); t != "" {
			ro = append(ro, t)
		}
	}
	cfg := DirectoryConfig{
		MusicRoot:     strings.TrimSpace(r.FormValue("music_root")),
		StagingRoot:   strings.TrimSpace(r.FormValue("staging_root")),
		ReadOnlyRoots: ro,
	}
	if err := s.backend.SaveDirectoryConfig(r.Context(), cfg); err != nil {
		if errors.Is(err, ErrInvalidDirectoryConfig) {
			view, vErr := s.backend.GetSettings(r.Context())
			if vErr != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			view.Directories = cfg
			view.Error = err.Error()
			w.WriteHeader(http.StatusBadRequest)
			s.renderSettingsPage(w, r, "roots", view)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.invalidateRootsCache()
	redirectWithFlash(w, r, "/settings?tab=roots", "Library roots saved")
}

func (s *Server) handleTriggerSubsonicScan(w http.ResponseWriter, r *http.Request) {
	st, err := s.backend.TriggerSubsonicScan(r.Context())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		setHXToastHeader(w, "Navidrome Scan Error: "+err.Error(), true, nil)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = fmt.Fprintf(w, `<div id="conn-test-result" class="actions" style="margin-top:0.65rem;"><span class="badge badge-err">Navidrome Scan Error: %s</span></div>`, html.EscapeString(err.Error()))
		return
	}
	state := "started"
	if st.Scanning {
		state = "scanning"
	}
	_, _ = fmt.Fprintf(w, `<div id="conn-test-result" class="actions" style="margin-top:0.65rem;"><span class="badge badge-ok">Navidrome Scan %s (%d tracks / %d folders)</span></div>`, state, st.Count, st.FolderCount)
}

func parsePageParams(r *http.Request, defaultLimit int) (int, int) {
	page, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("page")))
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	return ClampPageLimit(page, limit, defaultLimit, 200)
}

func (s *Server) handleSyncSubsonicStarred(w http.ResponseWriter, r *http.Request) {
	count, err := s.backend.SyncSubsonicStarred(r.Context())
	isHTMX := r.Header.Get("HX-Request") == "true"
	if err != nil {
		errMsg := "Starred sync failed: " + err.Error()
		if isHTMX {
			setHXToastHeader(w, errMsg, true, nil)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/library?tab=tracks&err="+url.QueryEscape(errMsg), http.StatusSeeOther)
		return
	}
	okMsg := fmt.Sprintf("Synced %d starred tracks", count)
	if isHTMX {
		var extra map[string]any
		if count > 0 {
			extra = map[string]any{"refreshLibraryTracks": true}
		}
		setHXToastHeader(w, okMsg, false, extra)
		w.WriteHeader(http.StatusOK)
		return
	}
	redirectWithFlash(w, r, "/library?tab=tracks&starred=1", okMsg)
}

func (s *Server) handleAddImportList(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if err := s.backend.AddImportList(r.Context(), r.FormValue("name"), r.FormValue("kind"), r.FormValue("source")); err != nil {
		redirectWithFlash(w, r, "/settings?tab=downloaders", "Import list error: "+err.Error())
		return
	}
	redirectWithFlash(w, r, "/settings?tab=downloaders", "Import list added")
}

func (s *Server) handleDeleteImportList(w http.ResponseWriter, r *http.Request) {
	id, okID := parsePathID(w, r, "id")
	if !okID {
		return
	}
	if err := s.backend.DeleteImportList(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.invalidateRootsCache()
	redirectWithFlash(w, r, "/settings?tab=downloaders", "Import list removed")
}

func (s *Server) handleSyncImportList(w http.ResponseWriter, r *http.Request) {
	id, okID := parsePathID(w, r, "id")
	if !okID {
		return
	}
	queued, err := s.backend.SyncImportListNow(r.Context(), id)
	if err != nil {
		redirectWithFlash(w, r, "/settings?tab=downloaders", "Sync failed: "+err.Error())
		return
	}
	redirectWithFlash(w, r, "/settings?tab=downloaders", fmt.Sprintf("Synced import list (queued %d tracks)", queued))
}
