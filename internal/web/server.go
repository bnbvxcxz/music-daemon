package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"golang.org/x/time/rate"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

// Server represents Server data.
type Server struct {
	backend             Backend
	guard               *tagger.PathGuard
	templates           map[string]*template.Template
	rowsTmpl            *template.Template
	logRowsTmpl         *template.Template
	importSessionsTmpl  *template.Template
	logBuf              *LogBuffer
	authTmpls           map[string]*template.Template
	setupPrompt         bool
	trustedProxyCIDRs   []*net.IPNet
	prometheusMetrics   bool
	webhookClient       *http.Client
	assetVersion        string
	staticAssets        map[string]staticAssetEntry
	startedAt           time.Time
	rootsMu             sync.Mutex
	rootsSig            string
	rootsWritableOK     bool
	rootsWritableReason string
	rootsReadableOK     bool
	rootsCheckedAt      time.Time
	slowMu              sync.Mutex
	slowReqs            []slowRequestRecord
	inFlight            atomic.Int64
	activeStreams       atomic.Int64
	rateMu              sync.Mutex
	rateBuckets         map[string]*rateBucket
}

type rateBucket struct {
	lim      *rate.Limiter
	lastSeen time.Time
}

type staticAssetEntry struct {
	data        []byte
	etag        string
	contentType string
}

const (
	slowHTTPThreshold = 150 * time.Millisecond
	rootsCacheTTL     = 30 * time.Second
	maxPooledBufCap   = 256 << 10
)

var (
	gzipWriterPool = sync.Pool{
		New: func() any {
			return gzip.NewWriter(io.Discard)
		},
	}
	renderBufPool = sync.Pool{
		New: func() any {
			return new(bytes.Buffer)
		},
	}
)

type slowRequestRecord struct {
	at     time.Time
	method string
	path   string
	dur    time.Duration
}

// EnableSetupPrompt implements EnableSetupPrompt.
func (s *Server) EnableSetupPrompt() {
	s.setupPrompt = true
}

type auditDiffRow struct {
	Field string
	Old   string
	New   string
}

func parseAuditDiffRows(detail string) []auditDiffRow {
	var out []auditDiffRow
	for _, seg := range strings.Split(detail, ";") {
		s := strings.TrimSpace(seg)
		arrow := "->"
		if strings.Contains(s, "→") {
			arrow = "→"
		}
		if !strings.Contains(s, arrow) {
			continue
		}
		field := "Change"
		rest := s
		if idx := strings.IndexAny(s, ":="); idx > 0 && idx < strings.Index(s, arrow) {
			field = strings.TrimSpace(s[:idx])
			rest = strings.TrimSpace(s[idx+1:])
		}
		parts := strings.SplitN(rest, arrow, 2)
		if len(parts) == 2 {
			out = append(out, auditDiffRow{
				Field: field,
				Old:   strings.Trim(strings.TrimSpace(parts[0]), `"`),
				New:   strings.Trim(strings.TrimSpace(parts[1]), `"`),
			})
		}
	}
	return out
}

func thumbURLForCover(u string) string {
	u = strings.TrimSpace(u)
	if !strings.HasPrefix(u, "/covers/") || strings.Contains(u, "size=") {
		return u
	}
	if strings.Contains(u, "?") {
		return u + "&size=thumb"
	}
	return u + "?size=thumb"
}

func isSingleArtistAlbum(relArtist string, tracks []TrackRow) bool {
	ra := strings.TrimSpace(relArtist)
	if matcher.IsVariousArtists(ra) {
		return false
	}
	for _, tr := range tracks {
		ta := strings.TrimSpace(tr.ArtistCredit)
		if ta == "" {
			continue
		}
		if ra == "" {
			ra = ta
			continue
		}
		if !strings.EqualFold(ta, ra) && !matcher.ArtistNamesEquivalent(ta, ra) {
			return false
		}
	}
	return ra != ""
}

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"formatGenreAliases": func(m map[string]string) string {
			if len(m) == 0 {
				return ""
			}
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, k+"="+m[k])
			}
			return strings.Join(parts, ", ")
		},
		"join":      strings.Join,
		"hasPrefix": strings.HasPrefix,
		"sub":       func(a, b int) int { return a - b },
		"thumbURL":  thumbURLForCover,
		"eqFold": func(a, b string) bool {
			return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
		},
		"isSingleArtistAlbum": isSingleArtistAlbum,
		"containsFold": func(items []string, target string) bool {
			for _, item := range items {
				if strings.EqualFold(strings.TrimSpace(item), strings.TrimSpace(target)) {
					return true
				}
			}
			return false
		},
		"addOne": func(i int) int { return i + 1 },
		"releaseYear": func(d string) string {
			d = strings.TrimSpace(d)
			if len(d) >= 4 {
				return d[:4]
			}
			return d
		},
		"dict": func(kv ...any) map[string]any {
			m := make(map[string]any, len(kv)/2)
			for i := 0; i+1 < len(kv); i += 2 {
				if k, ok := kv[i].(string); ok {
					m[k] = kv[i+1]
				}
			}
			return m
		},
		"hasItem":        domain.ContainsFold,
		"parseAuditDiff": parseAuditDiffRows,
		"formatDuration": func(ms int) string {
			if ms <= 0 {
				return "--:--"
			}
			sec := ms / 1000
			return fmt.Sprintf("%d:%02d", sec/60, sec%60)
		},
		"formatBytes": func(v any) string {
			var b uint64
			switch n := v.(type) {
			case uint64:
				b = n
			case int64:
				if n > 0 {
					b = uint64(n)
				}
			case int:
				if n > 0 {
					b = uint64(n)
				}
			}
			const unit = 1024
			if b < unit {
				return fmt.Sprintf("%d B", b)
			}
			div, exp := uint64(unit), 0
			for n := b / unit; n >= unit; n /= unit {
				div *= unit
				exp++
			}
			return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
		},
	}
}

// NewServer performs NewServer.
func NewServer(backend Backend, guard *tagger.PathGuard) (*Server, error) {
	pages := map[string]string{
		"home":           "templates/home.html",
		"library":        "templates/library.html",
		"queue":          "templates/queue.html",
		"search":         "templates/search.html",
		"artists":        "templates/artists.html",
		"artist_detail":  "templates/artist_detail.html",
		"label_detail":   "templates/label_detail.html",
		"release_detail": "templates/release_detail.html",
		"duplicates":     "templates/duplicates.html",
		"review":         "templates/review.html",
		"settings":       "templates/settings.html",
		"stats":          "templates/stats.html",
		"audit":          "templates/audit.html",
		"logs":           "templates/logs.html",
		"health":         "templates/health.html",
		"import":         "templates/import.html",
		"import_session": "templates/import_session.html",
	}
	funcs := templateFuncs()
	parsed := make(map[string]*template.Template, len(pages))
	for name, file := range pages {
		files := []string{"templates/layout.html", "templates/_partials.html", file}
		switch name {
		case "queue":
			files = append(files, "templates/queue_rows.html")
		case "logs":
			files = append(files, "templates/log_rows.html")
		case "import":
			files = append(files, "templates/import_sessions_rows.html")
		case "settings":
			files = append(files, "templates/settings_roots.html", "templates/settings_downloaders.html", "templates/settings_upgrades.html", "templates/settings_schedule.html", "templates/settings_appearance.html", "templates/settings_backup.html")
		}
		t, err := template.New("layout").Funcs(funcs).ParseFS(templateFS, files...)
		if err != nil {
			return nil, fmt.Errorf("parse template %s: %w", name, err)
		}
		parsed[name] = t
	}
	rowsTmpl, err := template.New("queue_rows").Funcs(funcs).ParseFS(templateFS, "templates/queue_rows.html")
	if err != nil {
		return nil, fmt.Errorf("parse queue_rows template: %w", err)
	}
	logRowsTmpl, err := template.New("log_rows").Funcs(funcs).ParseFS(templateFS, "templates/log_rows.html")
	if err != nil {
		return nil, fmt.Errorf("parse log_rows template: %w", err)
	}
	importSessionsTmpl, err := template.New("import_sessions_rows").Funcs(funcs).ParseFS(templateFS, "templates/import_sessions_rows.html")
	if err != nil {
		return nil, fmt.Errorf("parse import_sessions_rows template: %w", err)
	}
	authTmpls := make(map[string]*template.Template, 1)
	t, err := template.New("setup_layout").Funcs(funcs).ParseFS(templateFS, "templates/setup.html")
	if err != nil {
		return nil, fmt.Errorf("parse setup template: %w", err)
	}
	authTmpls["setup"] = t
	assets, assetVer := loadStaticAssets()
	return &Server{
		backend:            backend,
		guard:              guard,
		templates:          parsed,
		rowsTmpl:           rowsTmpl,
		logRowsTmpl:        logRowsTmpl,
		importSessionsTmpl: importSessionsTmpl,
		logBuf:             DefaultLogBuffer(),
		authTmpls:          authTmpls,
		assetVersion:       assetVer,
		staticAssets:       assets,
		startedAt:          time.Now(),
	}, nil
}

func loadStaticAssets() (map[string]staticAssetEntry, string) {
	assets := make(map[string]staticAssetEntry)
	h := sha256.New()
	entries, err := staticFS.ReadDir("static")
	if err != nil {
		return assets, "1"
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		data, rErr := staticFS.ReadFile("static/" + name)
		if rErr != nil {
			continue
		}
		_, _ = io.WriteString(h, name)
		_, _ = h.Write(data)
		var ct string
		switch path.Ext(name) {
		case ".js":
			ct = "application/javascript; charset=utf-8"
		case ".css":
			ct = "text/css; charset=utf-8"
		}
		assets[name] = staticAssetEntry{
			data:        data,
			etag:        staticAssetETag(data),
			contentType: ct,
		}
	}
	return assets, hex.EncodeToString(h.Sum(nil))[:12]
}

// Handler implements Handler.
func (s *Server) Handler() http.Handler {
	return s.wrapHandler(s.routesMux())
}

// Shutdown gracefully stops any background tasks owned by the server's backend.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil || s.backend == nil {
		return nil
	}
	if sd, ok := s.backend.(interface{ Shutdown(context.Context) error }); ok {
		return sd.Shutdown(ctx)
	}
	return nil
}

func (s *Server) routesMux() *http.ServeMux {
	mux := http.NewServeMux()
	s.registerCoreRoutes(mux)
	s.registerCatalogRoutes(mux)
	s.registerSettingsRoutes(mux)
	return mux
}

func (s *Server) registerCoreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if seqProvider, ok := s.backend.(interface{ LibrarySeq() uint64 }); ok {
			w.Header().Set("X-Library-Seq", strconv.FormatUint(seqProvider.LibrarySeq(), 10))
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /status/footer", s.handleFooterStatus)
	mux.HandleFunc("GET /static/{file}", s.handleStaticAsset)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("POST /setup", s.handleSetupSubmit)

	// Library
	mux.HandleFunc("GET /library", s.handleLibraryPage)
	mux.HandleFunc("POST /library/scan", s.requireScannable(s.handleLibraryScan))
	mux.HandleFunc("GET /library/merge/preview", s.handleMergePreview)
	mux.HandleFunc("POST /library/merge", s.handleMergeAlbums)
	mux.HandleFunc("POST /library/tracks/split", s.handleSplitTracks)
	mux.HandleFunc("POST /library/albums/batch", s.handleBatchAlbums)
	mux.HandleFunc("POST /library/tracks/batch", s.handleBatchTracks)
	mux.HandleFunc("POST /library/sync-starred", s.handleSyncSubsonicStarred)

	// Queue & Activity
	mux.HandleFunc("GET /{$}", s.handleHomePage)
	mux.HandleFunc("GET /activity", s.handleQueuePage)
	mux.HandleFunc("GET /queue", s.handleQueuePage)
	mux.HandleFunc("GET /queue/rows", s.handleQueueRows)
	mux.HandleFunc("POST /queue/pause", s.handlePauseQueue)
	mux.HandleFunc("POST /queue/resume", s.handleResumeQueue)
	mux.HandleFunc("POST /queue/{id}/delete", s.handleDeleteWanted)
	mux.HandleFunc("POST /queue/clear", s.handleClearWanted)
	mux.HandleFunc("POST /queue/retry-failed", s.handleRetryFailedWanted)
	mux.HandleFunc("POST /activity/missing/grab-all", s.handleGrabAllMissing)
	mux.HandleFunc("POST /activity/prune-disallowed", s.handlePruneDisallowedWanted)
	mux.HandleFunc("POST /wanted", s.requireWritable(s.handleAddWanted))
	mux.HandleFunc("POST /wanted/tracks", s.requireWritable(s.handleAddWantedTracks))
	mux.HandleFunc("POST /wanted/{id}/release-mbid", s.requireWritable(s.handleOverrideReleaseMBID))
	mux.HandleFunc("POST /wanted/{id}/blacklist-retry", s.requireWritable(s.handleBlacklistRetry))
	mux.HandleFunc("POST /wanted/{id}/ytdlp", s.requireWritable(s.handleGrabYtdlp))

	// Search
	mux.HandleFunc("GET /search", s.handleSearchPage)
	mux.HandleFunc("GET /search/results", s.handleSearchResults)
	mux.HandleFunc("POST /search/refresh", s.handleSearchRefresh)
}

func (s *Server) registerCatalogRoutes(mux *http.ServeMux) {
	s.registerArtistRoutes(mux)

	// Labels
	mux.HandleFunc("GET /labels/{mbid}", s.handleLabelDetailPage)
	mux.HandleFunc("GET /labels/{mbid}/results", s.handleLabelResults)
	mux.HandleFunc("POST /labels/{mbid}/refresh", s.handleRefreshLabel)

	// Releases, Release Groups, Tag/Cover Editors & Matching
	mux.HandleFunc("GET /release-groups/mbz/{mbid}", s.handleReleaseGroupDetailPage)
	mux.HandleFunc("GET /releases/mbz/{mbid}", s.handleReleaseDetailPage)
	mux.HandleFunc("POST /releases/mbz/{mbid}/refresh", s.handleRefreshRelease)
	mux.HandleFunc("GET /releases/{mbid}", s.handleLegacyReleaseRedirect)
	mux.HandleFunc("POST /releases/{mbid}/refresh", s.handleRefreshRelease)
	mux.HandleFunc("GET /albums/local/{id}", s.handleLocalAlbumDetailPage)
	mux.HandleFunc("POST /albums/local/{id}/tags", s.handleUpdateLocalAlbumTags)
	mux.HandleFunc("POST /albums/local/{id}/cover", s.handleUpdateLocalAlbumCover)
	mux.HandleFunc("POST /albums/local/{id}/match", s.handleMatchLocalAlbum)
	mux.HandleFunc("GET /albums/local/{id}/replace/candidates", s.handleReplaceLocalAlbumCandidates)
	mux.HandleFunc("POST /albums/local/{id}/replace", s.requireWritable(s.handleReplaceLocalAlbum))
	mux.HandleFunc("POST /releases/mbz/{mbid}/tags", s.handleUpdateAlbumTags)
	mux.HandleFunc("POST /releases/mbz/{mbid}/cover", s.handleUpdateAlbumCover)
	mux.HandleFunc("POST /releases/mbz/{mbid}/match", s.handleMatchAlbum)
	mux.HandleFunc("GET /releases/mbz/{mbid}/replace/candidates", s.handleReplaceAlbumCandidates)
	mux.HandleFunc("POST /releases/mbz/{mbid}/replace", s.requireWritable(s.handleReplaceAlbum))
	mux.HandleFunc("POST /releases/mbz/{mbid}/unmatch", s.handleUnmatchAlbum)
	mux.HandleFunc("POST /releases/mbz/{mbid}/seed", s.handleSeedRelease)
	mux.HandleFunc("POST /releases/mbz/{mbid}/switch-edition", s.handleSwitchEdition)
	mux.HandleFunc("POST /releases/mbz/{mbid}/grab-missing", s.requireWritable(s.handleGrabMissingReleaseTracks))
	mux.HandleFunc("POST /releases/mbz/{mbid}/reassign", s.requireWritable(s.handleReassignReleaseTracks))
	mux.HandleFunc("POST /releases/{mbid}/tags", s.handleUpdateAlbumTags)
	mux.HandleFunc("POST /releases/{mbid}/cover", s.handleUpdateAlbumCover)
	mux.HandleFunc("POST /releases/{mbid}/match", s.handleMatchAlbum)
	mux.HandleFunc("GET /releases/{mbid}/replace/candidates", s.handleReplaceAlbumCandidates)
	mux.HandleFunc("POST /releases/{mbid}/replace", s.requireWritable(s.handleReplaceAlbum))
	mux.HandleFunc("POST /releases/{mbid}/unmatch", s.handleUnmatchAlbum)
	mux.HandleFunc("POST /releases/{mbid}/seed", s.handleSeedRelease)
	mux.HandleFunc("POST /releases/{mbid}/switch-edition", s.handleSwitchEdition)
	mux.HandleFunc("POST /releases/{mbid}/grab-missing", s.requireWritable(s.handleGrabMissingReleaseTracks))
	mux.HandleFunc("POST /releases/{mbid}/reassign", s.requireWritable(s.handleReassignReleaseTracks))
	mux.HandleFunc("POST /tracks/{id}/tags", s.handleUpdateTrackTags)
	mux.HandleFunc("POST /tracks/{id}/lyrics", s.handleSaveTrackLyrics)
	mux.HandleFunc("POST /tracks/{id}/cover", s.handleUpdateTrackCover)
	mux.HandleFunc("POST /tracks/{id}/match", s.handleMatchTrack)
	mux.HandleFunc("POST /tracks/{id}/fingerprint", s.handleFingerprintTrack)
	mux.HandleFunc("POST /albums/fingerprint", s.handleFingerprintAlbum)
	mux.HandleFunc("GET /tracks/{id}/replace/candidates", s.handleReplaceTrackCandidates)
	mux.HandleFunc("POST /tracks/{id}/replace", s.requireWritable(s.handleReplaceTrack))
	mux.HandleFunc("POST /tracks/{id}/toggle-cutoff-lock", s.handleToggleTrackCutoffLock)
	mux.HandleFunc("POST /tracks/{id}/toggle-ignore-mb", s.handleToggleTrackIgnoreMBMatching)
	mux.HandleFunc("POST /albums/local/{id}/toggle-ignore-mb", s.handleToggleLocalAlbumIgnoreMBMatching)
	mux.HandleFunc("POST /tracks/{id}/delete", s.handleDeleteTrack)
	mux.HandleFunc("GET /match/search", s.handleMatchSearch)

	// Duplicates & Review
	mux.HandleFunc("GET /duplicates", s.handleDuplicatesPage)
	mux.HandleFunc("POST /duplicates/rescan", s.handleRescanDuplicates)
	mux.HandleFunc("POST /duplicates/delete", s.handleDeleteDuplicate)
	mux.HandleFunc("POST /duplicates/bulk-delete", s.handleBulkDeleteDuplicates)
	mux.HandleFunc("GET /review", s.handleReviewPage)
	mux.HandleFunc("POST /quarantine/fingerprint", s.handleFingerprintQuarantine)

	// Covers, Streams & Diagnostics
	mux.HandleFunc("GET /covers/candidates", s.handleCoverCandidates)
	mux.HandleFunc("GET /covers/local-files", s.handleLocalCoverFiles)
	mux.HandleFunc("GET /covers/local-file", s.handleServeLocalCoverFile)
	mux.HandleFunc("GET /covers/artist", s.handleServeArtistCover)
	mux.HandleFunc("GET /covers/{mbid}", s.handleServeCover)
	mux.HandleFunc("GET /covers/track/{id}", s.handleServeTrackCover)
	mux.HandleFunc("GET /stream/track/{id}", s.handleStreamTrack)
	mux.HandleFunc("GET /stream/quarantine", s.handleStreamQuarantine)
	mux.HandleFunc("GET /tracks/{id}/spectrogram.png", s.handleTrackSpectrogram)
	mux.HandleFunc("GET /tracks/{id}/transcode-check", s.handleTrackTranscodeCheck)
	mux.HandleFunc("GET /tracks/{id}/inspect", s.handleInspectTrack)
}

func (s *Server) registerArtistRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /artists", s.handleArtistsPage)
	mux.HandleFunc("GET /artists/calendar", s.handleArtistsCalendarPage)
	mux.HandleFunc("GET /artists/lookup", s.handleArtistLookup)
	mux.HandleFunc("GET /artists/local", s.handleLocalArtistDetailPage)
	mux.HandleFunc("POST /artists/local/cover", s.requireWritable(s.handleUploadArtistCover))
	mux.HandleFunc("POST /artists/local/match", s.handleMatchLocalArtist)
	mux.HandleFunc("POST /artists/merge", s.handleMergeArtists)
	mux.HandleFunc("POST /artists", s.requireWritable(s.handleAddArtist))
	mux.HandleFunc("POST /artists/import-file", s.requireWritable(s.handleImportArtistList))
	mux.HandleFunc("POST /artists/bulk-monitoring", s.handleBulkMonitoring)
	mux.HandleFunc("GET /artists/mbz/{mbid}", s.handleArtistDetailPage)
	mux.HandleFunc("POST /artists/mbz/{mbid}/cover", s.requireWritable(s.handleUploadArtistCover))
	mux.HandleFunc("POST /artists/mbz/{mbid}/delete", s.handleDeleteArtist)
	mux.HandleFunc("GET /artists/mbz/{mbid}/discography", s.handleArtistDetailDiscography)
	mux.HandleFunc("POST /artists/mbz/{mbid}/refresh", s.handleArtistRefresh)
	mux.HandleFunc("POST /artists/mbz/{mbid}/monitoring", s.handleArtistMonitoring)
	mux.HandleFunc("POST /artists/mbz/{mbid}/toggle", s.handleToggleArtist)
	mux.HandleFunc("POST /artists/mbz/{mbid}/check", s.requireWritable(s.handleCheckArtist))
	mux.HandleFunc("GET /artists/{mbid}", s.handleLegacyArtistRedirect)
	mux.HandleFunc("POST /artists/{mbid}/cover", s.requireWritable(s.handleUploadArtistCover))
	mux.HandleFunc("POST /artists/{mbid}/delete", s.handleDeleteArtist)
	mux.HandleFunc("POST /artists/{mbid}/refresh", s.handleArtistRefresh)
	mux.HandleFunc("POST /artists/{mbid}/monitoring", s.handleArtistMonitoring)
	mux.HandleFunc("POST /artists/{mbid}/toggle", s.handleToggleArtist)
	mux.HandleFunc("POST /artists/{mbid}/check", s.requireWritable(s.handleCheckArtist))
}

func (s *Server) registerSettingsRoutes(mux *http.ServeMux) {
	// Settings, Path Rules, Organize & Backup/Restore
	mux.HandleFunc("GET /settings", s.handleSettingsPage)
	mux.HandleFunc("POST /settings/paths", s.handleSavePathRules)
	mux.HandleFunc("POST /settings/upgrades", s.handleSaveUpgradePolicy)
	mux.HandleFunc("POST /settings/downloaders", s.handleSaveDownloaders)
	mux.HandleFunc("POST /settings/covers", s.handleSaveCoverSettings)
	mux.HandleFunc("POST /settings/lyrics", s.handleSaveLyricsSettings)
	mux.HandleFunc("POST /settings/directories", s.handleSaveDirectories)
	mux.HandleFunc("GET /api/fs/browse", s.handleFSBrowse)
	mux.HandleFunc("GET /import", s.handleImportPage)
	mux.HandleFunc("GET /import/sessions", s.handleImportSessionsPartial)
	mux.HandleFunc("GET /import/sessions/{id}", s.handleImportSessionPage)
	mux.HandleFunc("GET /upload/sessions", s.handleListUploadSessions)
	mux.HandleFunc("POST /upload/session", s.requireWritable(s.handleCreateUploadSession))
	mux.HandleFunc("GET /upload/session/{id}", s.handleGetUploadSession)
	mux.HandleFunc("PUT /upload/session/{id}/chunk", s.requireWritable(s.handleUploadChunk))
	mux.HandleFunc("POST /upload/session/{id}/extract", s.requireWritable(s.handleExtractUploadSession))
	mux.HandleFunc("POST /upload/session/{id}/fingerprint", s.handleFingerprintUploadSession)
	mux.HandleFunc("POST /upload/session/{id}/import", s.requireWritable(s.handleImportUploadSession))
	mux.HandleFunc("POST /upload/session/{id}/remove-album", s.requireWritable(s.handleRemoveUploadAlbum))
	mux.HandleFunc("DELETE /upload/session/{id}", s.handleDeleteUploadSession)
	mux.HandleFunc("POST /upload/session/{id}/delete", s.handleDeleteUploadSession)
	mux.HandleFunc("GET /settings/preview", s.handlePathPreview)
	mux.HandleFunc("POST /settings/organize/preview", s.handleOrganizePreview)
	mux.HandleFunc("POST /settings/organize/execute", s.requireWritable(s.handleOrganizeExecute))
	mux.HandleFunc("GET /settings/backup", s.handleExportBackup)
	mux.HandleFunc("POST /settings/backup/schedule", s.handleSaveDailyBackup)
	mux.HandleFunc("POST /settings/restore", s.handleImportBackup)
	mux.HandleFunc("POST /settings/test-webhook", s.handleTestWebhook)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("POST /settings/extended", s.handleSaveExtendedSettings)
	mux.HandleFunc("POST /settings/sleep", s.handleToggleSleep)
	mux.HandleFunc("POST /settings/replaygain/run", s.handleTriggerReplayGainPass)
	mux.HandleFunc("POST /settings/test-connection", s.handleTestConnection)
	mux.HandleFunc("POST /maintenance/health/slskd/refresh", s.handleRefreshSlskdShares)
	mux.HandleFunc("POST /settings/subsonic/scan", s.handleTriggerSubsonicScan)
	mux.HandleFunc("POST /settings/import-lists", s.handleAddImportList)
	mux.HandleFunc("POST /settings/import-lists/{id}/delete", s.handleDeleteImportList)
	mux.HandleFunc("POST /settings/import-lists/{id}/sync", s.requireWritable(s.handleSyncImportList))
	mux.HandleFunc("POST /settings/presets", s.handleSaveMonitoringPreset)
	mux.HandleFunc("POST /settings/presets/{id}/delete", s.handleDeleteMonitoringPreset)
	mux.HandleFunc("POST /settings/monitoring/reset-legacy", s.handleResetLegacyMonitoringRules)
	mux.HandleFunc("GET /api/preferences", s.handleGetUserPreferences)
	mux.HandleFunc("POST /api/preferences", s.handleSaveUserPreferences)
	mux.HandleFunc("PUT /api/preferences", s.handleSaveUserPreferences)
	mux.HandleFunc("GET /stats", s.handleStatsPage)
	mux.HandleFunc("GET /export/playlist.m3u", s.handleExportM3U)
	mux.HandleFunc("GET /export/album.zip", s.handleDownloadAlbumZIP)
	mux.HandleFunc("GET /export/track/{id}", s.handleDownloadTrack)
	mux.HandleFunc("POST /library/push-playlist", s.handlePushNavidromePlaylist)
	mux.HandleFunc("GET /export/library.csv", s.handleExportCSV)
	mux.HandleFunc("GET /audit", s.handleAuditPage)
	mux.HandleFunc("POST /audit/{id}/undo", s.handleUndoAudit)
	mux.HandleFunc("POST /audit/revert-actor", s.requireWritable(s.handleRevertActorAudit))
	mux.HandleFunc("GET /health", s.handleLibraryHealthPage)
	mux.HandleFunc("GET /maintenance/health", s.handleLibraryHealthPage)
	mux.HandleFunc("POST /maintenance/health/corrupt/delete-all", s.handleDeleteAllCorruptTracks)
	mux.HandleFunc("POST /maintenance/health/corrupt/retry-all", s.handleRetryAllCorruptTracks)
	mux.HandleFunc("POST /maintenance/health/corrupt/{id}/retry", s.handleRetryCorruptTrack)
	mux.HandleFunc("POST /maintenance/health/jobs/{id}/retry", s.handleRetryHealthJob)
	mux.HandleFunc("POST /maintenance/health/jobs/retry-all", s.handleRetryAllHealthJobs)
	mux.HandleFunc("POST /maintenance/health/jobs/{id}/dismiss", s.handleDismissHealthJob)
	mux.HandleFunc("POST /maintenance/health/jobs/clear", s.handleClearHealthJobs)
	mux.HandleFunc("POST /releases/mbz/{mbid}/delete", s.handleDeleteRelease)
	mux.HandleFunc("POST /releases/mbz/{mbid}/lyrics", s.handleBackfillReleaseLyrics)
	mux.HandleFunc("POST /releases/{mbid}/delete", s.handleDeleteRelease)
	mux.HandleFunc("POST /releases/{mbid}/lyrics", s.handleBackfillReleaseLyrics)
	mux.HandleFunc("GET /quarantine", s.handleQuarantinePage)
	mux.HandleFunc("POST /quarantine/purge", s.handlePurgeQuarantine)
	mux.HandleFunc("POST /quarantine/retry", s.requireWritable(s.handleRetryQuarantine))
	mux.HandleFunc("POST /quarantine/force-import", s.requireWritable(s.handleForceImportQuarantine))
	mux.HandleFunc("POST /stats/queue-upgrades", s.requireWritable(s.handleQueueUpgrades))
	mux.HandleFunc("GET /logs", s.handleLogsPage)
	mux.HandleFunc("GET /logs/rows", s.handleLogsRows)
	mux.HandleFunc("GET /logs/stream", s.handleLogsStream)
	mux.HandleFunc("GET /logs/export", s.handleLogsExport)
	mux.HandleFunc("POST /logs/clear", s.handleLogsClear)
	mux.HandleFunc("POST /logs/problems/ack", s.handleLogsProblemsAck)
	mux.HandleFunc("POST /logs/debug", s.handleToggleDebugLogs)
}

func (s *Server) wrapHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; media-src 'self' data: blob: https:; connect-src 'self' https://musicbrainz.org ws: wss:; font-src 'self' data:; object-src 'none'; base-uri 'self'; form-action 'self' https://musicbrainz.org; frame-ancestors 'self'")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
		w.Header().Set("X-DNS-Prefetch-Control", "off")
		w.Header().Set("X-Permitted-Cross-Domain-Policies", "none")

		if rejectReason := s.rejectUnsafeCrossOrigin(r); rejectReason != "" {
			http.Error(w, rejectReason, http.StatusForbidden)
			return
		}
		needSetup := s.isSetupRequired(r.Context())
		if !s.enforceSetupAndAuth(w, r, needSetup) {
			return
		}
		p := r.URL.Path
		if isSheddablePoll(p) && s.inFlight.Load() > 64 {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "server busy", http.StatusServiceUnavailable)
			return
		}
		s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		if !s.allowExpensiveRoute(r, p) {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		s.backend.RecordUIActivity(time.Now())
		reqCtx := withRequestLocation(r.Context(), resolveRequestLocation(r))
		r = r.WithContext(reqCtx)
		if shouldCapRequestBody(r, p) {
			r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		}
		start := time.Now()
		outW := http.ResponseWriter(&timingResponseWriter{ResponseWriter: w, start: start})
		rec := &statusRecorder{ResponseWriter: outW, status: http.StatusOK}
		if r.Method == http.MethodGet && isJSONETagCandidatePath(p) {
			ew := &jsonETagWriter{
				ResponseWriter: rec,
				req:            r,
				path:           p,
				compress:       shouldCompressHTTP(r, p),
			}
			next.ServeHTTP(ew, r)
			ew.finish()
		} else {
			handlerW := http.ResponseWriter(rec)
			if shouldCompressHTTP(r, p) {
				w.Header().Add("Vary", "Accept-Encoding")
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Del("Content-Length")
				gz, _ := gzipWriterPool.Get().(*gzip.Writer)
				gz.Reset(rec)
				defer func() {
					_ = gz.Close()
					gz.Reset(io.Discard)
					gzipWriterPool.Put(gz)
				}()
				handlerW = &gzipResponseWriter{ResponseWriter: rec, Writer: gz, gz: gz}
			}
			next.ServeHTTP(handlerW, r)
		}
		dur := time.Since(start)
		switch {
		case rec.status >= http.StatusInternalServerError:
			log.Printf("ERROR http %s %s -> %d (%s)", r.Method, r.URL.RequestURI(), rec.status, dur.Round(time.Millisecond))
		case dur >= slowHTTPThreshold && !isExcludedSlowPath(p):
			s.recordSlowRequest(r.Method, p, dur)
			log.Printf("WARN slow http %s %s -> %d (%s)", r.Method, r.URL.RequestURI(), rec.status, dur.Round(time.Millisecond))
		}
	})
}

func isSheddablePoll(p string) bool {
	return p == "/status/footer" || p == "/queue/rows"
}

func expensiveRouteTier(p string) (tier string, rps rate.Limit, burst int, ok bool) {
	switch {
	case p == "/library/scan":
		return "scan", rate.Limit(1), 5, true
	case p == "/search":
		return "search", rate.Limit(5), 20, true
	case strings.HasPrefix(p, "/stream/"):
		return "stream", rate.Limit(8), 30, true
	case strings.HasPrefix(p, "/artists/mbz/"):
		return "mbz", rate.Limit(5), 20, true
	default:
		return "", 0, 0, false
	}
}

func (s *Server) allowExpensiveRoute(r *http.Request, p string) bool {
	tier, rps, burst, ok := expensiveRouteTier(p)
	if !ok {
		return true
	}
	ident := s.clientIP(r)
	if ident == "" {
		ident = "unknown"
	}
	key := tier + ":" + ident
	now := time.Now()
	s.rateMu.Lock()
	if s.rateBuckets == nil {
		s.rateBuckets = make(map[string]*rateBucket)
	}
	if len(s.rateBuckets) > 1024 {
		cutoff := now.Add(-5 * time.Minute)
		for k, b := range s.rateBuckets {
			if b.lastSeen.Before(cutoff) {
				delete(s.rateBuckets, k)
			}
		}
	}
	b, exists := s.rateBuckets[key]
	if !exists {
		b = &rateBucket{lim: rate.NewLimiter(rps, burst)}
		s.rateBuckets[key] = b
	}
	b.lastSeen = now
	lim := b.lim
	s.rateMu.Unlock()
	return lim.AllowN(now, 1)
}

func isExcludedSlowPath(p string) bool {
	return strings.HasPrefix(p, "/stream/") ||
		strings.HasPrefix(p, "/static/") ||
		strings.HasPrefix(p, "/export/track/") ||
		p == "/export/album.zip" ||
		strings.HasSuffix(p, "/chunk") ||
		p == "/logs/stream" ||
		p == "/settings/test-connection"
}

type timingResponseWriter struct {
	http.ResponseWriter
	start       time.Time
	wroteHeader bool
}

func (t *timingResponseWriter) WriteHeader(code int) {
	if !t.wroteHeader {
		t.wroteHeader = true
		ms := float64(time.Since(t.start).Microseconds()) / 1000.0
		t.Header().Set("Server-Timing", fmt.Sprintf("app;dur=%.1f", ms))
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *timingResponseWriter) Write(b []byte) (int, error) {
	if !t.wroteHeader {
		t.WriteHeader(http.StatusOK)
	}
	n, err := t.ResponseWriter.Write(b)
	if err != nil {
		return n, fmt.Errorf("write response: %w", err)
	}
	return n, nil
}

func (t *timingResponseWriter) Flush() {
	_ = http.NewResponseController(t.ResponseWriter).Flush()
}

func (t *timingResponseWriter) Unwrap() http.ResponseWriter {
	return t.ResponseWriter
}

func shouldCapRequestBody(r *http.Request, p string) bool {
	if r.Body == nil {
		return false
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return false
	}
	if strings.HasPrefix(p, "/upload") || strings.HasPrefix(p, "/settings/backup/import") {
		return false
	}
	return !strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "multipart/form-data")
}

func shouldCompressHTTP(r *http.Request, p string) bool {
	if !strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
		return false
	}
	if p == "/logs/stream" || p == "/export/album.zip" || strings.HasPrefix(p, "/export/track/") || strings.HasPrefix(p, "/stream/") || strings.HasPrefix(p, "/covers/") || strings.HasSuffix(p, "/spectrogram.png") {
		return false
	}
	if strings.HasPrefix(p, "/static/") {
		return strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css")
	}
	return true
}

type gzipResponseWriter struct {
	http.ResponseWriter
	io.Writer
	gz *gzip.Writer
}

func (g *gzipResponseWriter) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	_ = http.NewResponseController(g.ResponseWriter).Flush()
}

const maxJSONETagBufferBytes = 4 << 20

func isJSONETagCandidatePath(p string) bool {
	if p == "/logs/stream" || p == "/export/album.zip" ||
		strings.HasPrefix(p, "/static/") ||
		strings.HasPrefix(p, "/covers/") ||
		strings.HasPrefix(p, "/export/track/") ||
		strings.HasPrefix(p, "/stream/") ||
		strings.HasSuffix(p, "/spectrogram.png") {
		return false
	}
	return true
}

func isJSONContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	return strings.HasPrefix(ct, "application/json")
}

func hasCacheControlNoStore(cc string) bool {
	for _, part := range strings.Split(strings.ToLower(cc), ",") {
		if strings.TrimSpace(part) == "no-store" {
			return true
		}
	}
	return false
}

// jsonETagWriter buffers eligible 200 GET JSON responses to compute a weak-compatible ETag
// and short-circuit matching conditional requests with 304 Not Modified.
type jsonETagWriter struct {
	http.ResponseWriter
	req         *http.Request
	path        string
	compress    bool
	wroteHeader bool
	buffering   bool
	passthrough bool
	status      int
	buf         bytes.Buffer
	dst         http.ResponseWriter
	gz          *gzip.Writer
}

func (e *jsonETagWriter) canBuffer(code int) bool {
	h := e.Header()
	return code == http.StatusOK &&
		isJSONContentType(h.Get("Content-Type")) &&
		h.Get("ETag") == "" &&
		len(h.Values("Set-Cookie")) == 0 &&
		!hasCacheControlNoStore(h.Get("Cache-Control"))
}

func (e *jsonETagWriter) startPassthrough(code int) {
	e.passthrough = true
	e.buffering = false
	dst := e.ResponseWriter
	if e.compress {
		e.Header().Add("Vary", "Accept-Encoding")
		e.Header().Set("Content-Encoding", "gzip")
		e.Header().Del("Content-Length")
		gz, _ := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(e.ResponseWriter)
		e.gz = gz
		dst = &gzipResponseWriter{ResponseWriter: e.ResponseWriter, Writer: gz, gz: gz}
	}
	e.dst = dst
	e.dst.WriteHeader(code)
	if e.buf.Len() > 0 {
		_, _ = e.dst.Write(e.buf.Bytes())
		e.buf.Reset()
	}
}

func (e *jsonETagWriter) WriteHeader(code int) {
	if e.wroteHeader {
		return
	}
	e.wroteHeader = true
	e.status = code
	if e.canBuffer(code) {
		e.buffering = true
		return
	}
	e.startPassthrough(code)
}

func (e *jsonETagWriter) Write(p []byte) (int, error) {
	if !e.wroteHeader {
		e.WriteHeader(http.StatusOK)
	}
	if e.buffering {
		if e.buf.Len()+len(p) > maxJSONETagBufferBytes || !e.canBuffer(e.status) {
			e.startPassthrough(e.status)
			n, err := e.dst.Write(p)
			if err != nil {
				return n, fmt.Errorf("write etag passthrough: %w", err)
			}
			return n, nil
		}
		n, err := e.buf.Write(p)
		if err != nil {
			return n, fmt.Errorf("buffer etag response: %w", err)
		}
		return n, nil
	}
	n, err := e.dst.Write(p)
	if err != nil {
		return n, fmt.Errorf("write etag response: %w", err)
	}
	return n, nil
}

func (e *jsonETagWriter) Flush() {
	if e.buffering {
		e.startPassthrough(e.status)
	}
	if e.dst != nil {
		_ = http.NewResponseController(e.dst).Flush()
		return
	}
	_ = http.NewResponseController(e.ResponseWriter).Flush()
}

func (e *jsonETagWriter) finish() {
	if e.gz != nil {
		_ = e.gz.Close()
		e.gz.Reset(io.Discard)
		gzipWriterPool.Put(e.gz)
		e.gz = nil
		return
	}
	if !e.buffering {
		return
	}
	if !e.canBuffer(e.status) {
		e.startPassthrough(e.status)
		if e.gz != nil {
			_ = e.gz.Close()
			e.gz.Reset(io.Discard)
			gzipWriterPool.Put(e.gz)
			e.gz = nil
		}
		return
	}
	sum := sha256.Sum256(e.buf.Bytes())
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	e.Header().Set("ETag", etag)
	if headerMatchesETag(e.req.Header.Get("If-None-Match"), etag) {
		e.Header().Del("Content-Length")
		e.Header().Del("Content-Encoding")
		e.ResponseWriter.WriteHeader(http.StatusNotModified)
		return
	}
	e.startPassthrough(e.status)
	if e.gz != nil {
		_ = e.gz.Close()
		e.gz.Reset(io.Discard)
		gzipWriterPool.Put(e.gz)
		e.gz = nil
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	n, err := g.Writer.Write(b)
	if err != nil {
		return n, fmt.Errorf("gzip write: %w", err)
	}
	return n, nil
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Flush() {
	if fl, ok := sr.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (s *Server) rejectUnsafeCrossOrigin(r *http.Request) string {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return "cross-site request rejected"
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if strings.EqualFold(origin, "null") {
			return "cross-origin request rejected"
		}
		if u, err := url.Parse(origin); err != nil || u.Host == "" || !s.matchesRequestHost(u.Host, r) {
			return "cross-origin request rejected"
		}
		return ""
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		if u, err := url.Parse(ref); err != nil || u.Host == "" || !s.matchesRequestHost(u.Host, r) {
			return "cross-origin request rejected"
		}
	}
	return ""
}

func (s *Server) isSetupRequired(ctx context.Context) bool {
	return s.setupPrompt && !s.backend.IsInitialSetupDone(ctx)
}

func (s *Server) enforceSetupAndAuth(w http.ResponseWriter, r *http.Request, needSetup bool) bool {
	p := r.URL.Path
	if p == "/healthz" || p == "/favicon.ico" || strings.HasPrefix(p, "/static/") {
		return true
	}
	if needSetup {
		if p == "/setup" || p == "/api/fs/browse" {
			return true
		}
		redirectOrHTMX(w, r, "/setup", "setup required")
		return false
	}
	return true
}

func redirectOrHTMX(w http.ResponseWriter, r *http.Request, target, msg string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		http.Error(w, msg, http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func parsePathID(w http.ResponseWriter, r *http.Request, param string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(param), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid "+param, http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

func parseMBIDParam(w http.ResponseWriter, raw string) (string, bool) {
	mbid := domain.NormalizeMBID(raw)
	if !domain.IsValidMBID(mbid) {
		http.Error(w, "invalid MusicBrainz UUID", http.StatusBadRequest)
		return "", false
	}
	return mbid, true
}

func handlePathGuardError(w http.ResponseWriter, err error, badRequest bool) {
	if errors.Is(err, tagger.ErrReadOnlyPath) || errors.Is(err, tagger.ErrOutsideWritableRoot) {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if badRequest {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func (s *Server) assertAllWritable(paths []string) error {
	if s.guard == nil {
		return nil
	}
	for _, p := range paths {
		if _, err := s.guard.AssertWritablePath(p); err != nil {
			return err
		}
	}
	return nil
}

func resolveViewMode(w http.ResponseWriter, r *http.Request) string {
	if q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("view"))); q == "grid" || q == "list" {
		http.SetCookie(w, &http.Cookie{Name: "md_view", Value: q, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 86400 * 30})
		return q
	}
	if c, err := r.Cookie("md_view"); err == nil && (c.Value == "grid" || c.Value == "list") {
		return c.Value
	}
	return "grid"
}

func parseMonitoringRuleFromForm(r *http.Request) MonitoringRule {
	rule := DefaultMonitoringRule()
	if sc := strings.ToLower(strings.TrimSpace(r.FormValue("scope"))); sc != "" {
		switch sc {
		case "selected", "all", "future", "albums", "none", "unmonitored":
			rule.Scope = sc
		default:
			rule.Scope = "selected"
		}
	}
	switch {
	case r.FormValue("use_default_types") == "1":
		rule.PrimaryTypes = []string{"Album", "EP"}
		rule.SecondaryTypes = nil
	case r.FormValue("monitoring_submitted") == "1":
		rule.PrimaryTypes = r.Form["primary_types"]
		rule.SecondaryTypes = r.Form["secondary_types"]
	default:
		if pt := r.Form["primary_types"]; len(pt) > 0 {
			rule.PrimaryTypes = pt
		}
		if st := r.Form["secondary_types"]; len(st) > 0 {
			rule.SecondaryTypes = st
		}
	}
	if qp := strings.TrimSpace(r.FormValue("quality_profile")); qp != "" {
		rule.QualityProfile = qp
	}
	if ct := strings.TrimSpace(r.FormValue("cutoff_tier")); ct != "" {
		rule.CutoffTier = ct
	}
	rule.MaxTier = strings.TrimSpace(r.FormValue("max_tier"))
	rule.TierOrder = strings.TrimSpace(r.FormValue("tier_order"))
	return rule
}

func parseArtistRuleAssignmentFromForm(r *http.Request) domain.ArtistRuleAssignment {
	mode := strings.ToLower(strings.TrimSpace(r.FormValue("rule_mode")))
	if strings.HasPrefix(mode, "preset:") {
		if id, err := strconv.ParseInt(strings.TrimPrefix(mode, "preset:"), 10, 64); err == nil && id > 0 {
			return domain.ArtistRuleAssignment{Mode: domain.RuleModePreset, PresetID: id}
		}
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	}
	switch mode {
	case domain.RuleModeDefault:
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	case domain.RuleModePreset:
		if id, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("preset_id")), 10, 64); err == nil && id > 0 {
			return domain.ArtistRuleAssignment{Mode: domain.RuleModePreset, PresetID: id}
		}
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	case domain.RuleModeCustom:
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: parseMonitoringRuleFromForm(r)}
	default:
		if r.FormValue("scope") != "" || r.FormValue("quality_profile") != "" || len(r.Form["primary_types"]) > 0 || len(r.Form["secondary_types"]) > 0 {
			return domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: parseMonitoringRuleFromForm(r)}
		}
		return domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	}
}

func (s *Server) invalidateRootsCache() {
	s.rootsMu.Lock()
	s.rootsCheckedAt = time.Time{}
	s.rootsMu.Unlock()
}

func (s *Server) rootsSignature() string {
	if s.guard == nil {
		return ""
	}
	w, r := s.guard.Roots()
	return strings.Join(w, "|") + "::" + strings.Join(r, "|")
}

func (s *Server) refreshRootsCache(ctx context.Context) (writable bool, reason string, readable bool) {
	sig := s.rootsSignature()
	s.rootsMu.Lock()
	if !s.rootsCheckedAt.IsZero() && s.rootsSig == sig && time.Since(s.rootsCheckedAt) < rootsCacheTTL {
		w, rsn, rd := s.rootsWritableOK, s.rootsWritableReason, s.rootsReadableOK
		s.rootsMu.Unlock()
		return w, rsn, rd
	}
	s.rootsMu.Unlock()

	w, rsn := s.backend.RootsWritableStatus(ctx)
	rd := s.checkReadableRoots()

	s.rootsMu.Lock()
	s.rootsSig = sig
	s.rootsWritableOK = w
	s.rootsWritableReason = rsn
	s.rootsReadableOK = rd
	if w {
		s.rootsCheckedAt = time.Now()
	} else {
		s.rootsCheckedAt = time.Time{}
	}
	s.rootsMu.Unlock()
	return w, rsn, rd
}

func (s *Server) rootsWritable(ctx context.Context) (bool, string) {
	w, rsn, _ := s.refreshRootsCache(ctx)
	return w, rsn
}

func (s *Server) hasReadableRoots(ctx context.Context) bool {
	_, _, rd := s.refreshRootsCache(ctx)
	return rd
}

func (s *Server) checkReadableRoots() bool {
	if s.guard == nil {
		return false
	}
	wRoots, rRoots := s.guard.Roots()
	for _, r := range append(append([]string(nil), wRoots...), rRoots...) {
		if strings.TrimSpace(r) == "" {
			continue
		}
		if info, err := os.Stat(r); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

func (s *Server) requireScannable(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, _ := s.rootsWritable(r.Context()); ok || s.hasReadableRoots(r.Context()) {
			next(w, r)
			return
		}
		_ = s.requireWritableRoots(w, r)
	}
}

func (s *Server) requireWritable(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireWritableRoots(w, r) {
			return
		}
		next(w, r)
	}
}

func (s *Server) requireWritableRoots(w http.ResponseWriter, r *http.Request) bool {
	ok, reason := s.rootsWritable(r.Context())
	if ok {
		return true
	}
	msg := "Library/staging roots are unconfigured or not writable"
	if reason != "" {
		msg += ": " + reason
	}
	msg += ". Configure writable roots at /settings?tab=roots."
	http.Error(w, msg, http.StatusConflict)
	return false
}

func (s *Server) handleStaticAsset(w http.ResponseWriter, r *http.Request) {
	name := path.Base(strings.TrimSpace(r.PathValue("file")))
	if name == "" || name == "." || name == ".." {
		http.NotFound(w, r)
		return
	}
	ent, ok := s.staticAssets[name]
	if !ok {
		data, err := staticFS.ReadFile("static/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		ent = staticAssetEntry{data: data, etag: staticAssetETag(data)}
		switch path.Ext(name) {
		case ".js":
			ent.contentType = "application/javascript; charset=utf-8"
		case ".css":
			ent.contentType = "text/css; charset=utf-8"
		}
	}
	if ent.contentType != "" {
		w.Header().Set("Content-Type", ent.contentType)
	}
	w.Header().Set("ETag", ent.etag)
	if v := strings.TrimSpace(r.URL.Query().Get("v")); v != "" && v == s.assetVersion {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	}
	if headerMatchesETag(r.Header.Get("If-None-Match"), ent.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(ent.data)
}

func staticAssetETag(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func headerMatchesETag(hdr, etag string) bool {
	if strings.TrimSpace(hdr) == "" {
		return false
	}
	for _, candidate := range strings.Split(hdr, ",") {
		c := strings.TrimSpace(candidate)
		if strings.HasPrefix(c, "W/") || strings.HasPrefix(c, "w/") {
			c = strings.TrimSpace(c[2:])
		}
		if c == "*" || c == etag {
			return true
		}
	}
	return false
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.backend.PingDB(pingCtx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"status": "unavailable",
			"error":  "database unreachable",
		})
		return
	}
	if r.URL.Query().Get("detail") != "1" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	ft := s.applyRuntimeSaturation(s.backend.FooterStatus(r.Context()))
	uptime := time.Since(s.startedAt).Round(time.Second)
	payload := map[string]any{
		"status":          "ok",
		"uptime":          uptime.String(),
		"uptime_seconds":  int64(uptime.Seconds()),
		"goroutines":      runtime.NumGoroutine(),
		"heap_alloc_mb":   ms.HeapAlloc / (1024 * 1024),
		"heap_inuse_mb":   ms.HeapInuse / (1024 * 1024),
		"pending_wanted":  ft.PendingJobs,
		"failed_wanted":   ft.FailedWanted,
		"failed_jobs":     ft.HealthCnt,
		"quarantine_cnt":  ft.QuarantineCnt,
		"slow_http_count": ft.SlowRequestCount,
		"open_circuits":   httpclient.OpenCircuits(),
	}
	if provider, ok := s.backend.(interface {
		DBStats() (map[string]any, bool)
	}); ok {
		if dbs, has := provider.DBStats(); has {
			payload["db_stats"] = dbs
		}
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) populateShellTemplateData(r *http.Request, data map[string]any) {
	if _, ok := data["Footer"]; !ok {
		data["Footer"] = s.applyRuntimeSaturation(s.backend.FooterStatus(r.Context()))
	}
	if _, ok := data["NavSections"]; !ok {
		if ft, okFt := data["Footer"].(FooterStatus); okFt {
			data["NavSections"] = BuildNavSections(ft)
		}
	}
	if _, ok := data["TopbarSearchScope"]; !ok {
		data["TopbarSearchScope"] = resolveSearchScopeFromRequest(r)
	}
}

func (s *Server) renderPage(w http.ResponseWriter, r *http.Request, page string, data map[string]any) {
	t := s.templates[page]
	if t == nil {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	boostedMain := r.Header.Get("HX-Boosted") == "true" && r.Header.Get("HX-Target") == "main-content"
	if _, ok := data["View"]; !ok {
		data["View"] = resolveViewMode(w, r)
	}
	if !boostedMain {
		s.populateShellTemplateData(r, data)
		s.hydrateUserPreferences(r, data)
	}
	if _, ok := data["Query"]; !ok {
		data["Query"] = r.URL.Query().Get("q")
	}
	if _, ok := data["AssetVersion"]; !ok {
		data["AssetVersion"] = s.assetVersion
	}
	if page == "settings" {
		if _, ok := data["SlskdThrottleDismissed"]; !ok {
			dismissed := hasCookieFlag(r, cookieSlskdThrottleDismiss)
			// Suppress the tip automatically once slskd reports both upload limits are active.
			if sv, ok := data["Settings"].(SettingsView); ok && sv.SlskdUploadThrottled {
				dismissed = true
			}
			data["SlskdThrottleDismissed"] = dismissed
		}
	}
	if _, ok := data["Density"]; !ok {
		var lp libraryPrefs
		if readJSONCookie(r, cookieLibraryPrefs, &lp) && lp.Density != "" {
			data["Density"] = lp.Density
		}
	}
	if _, ok := data["RootsReadOnlyMode"]; !ok {
		okRoots, reason := s.rootsWritable(r.Context())
		data["RootsReadOnlyMode"] = !okRoots
		data["RootsReadOnlyReason"] = reason
		data["ScanDisabled"] = !okRoots && !s.hasReadableRoots(r.Context())
	}
	if _, ok := data["ScanDisabled"]; !ok {
		okRoots, _ := s.rootsWritable(r.Context())
		data["ScanDisabled"] = !okRoots && !s.hasReadableRoots(r.Context())
	}
	tmplName := "layout"
	if boostedMain {
		tmplName = "boosted_main"
	}
	buf, _ := renderBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxPooledBufCap {
			buf.Reset()
			renderBufPool.Put(buf)
		}
	}()
	if err := t.ExecuteTemplate(buf, tmplName, data); err != nil {
		log.Printf("ERROR template %s (%s): %v", page, tmplName, err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

func firstForwardedValue(raw string) string {
	first, _, _ := strings.Cut(raw, ",")
	return strings.TrimSpace(first)
}

func (s *Server) matchesRequestHost(originHost string, r *http.Request) bool {
	originHost = strings.TrimSpace(originHost)
	if originHost == "" {
		return false
	}
	if strings.EqualFold(originHost, strings.TrimSpace(r.Host)) {
		return true
	}
	if s.isTrustedProxy(r.RemoteAddr) {
		if xfHost := firstForwardedValue(r.Header.Get("X-Forwarded-Host")); xfHost != "" {
			return strings.EqualFold(originHost, xfHost)
		}
	}
	return false
}

func isSafeRedirect(target string) bool {
	t := strings.TrimSpace(target)
	return strings.HasPrefix(t, "/") && !strings.HasPrefix(t, "//") && !strings.HasPrefix(t, "/\\")
}

func isAdminRoute(path string) bool {
	if path == "/settings" || strings.HasPrefix(path, "/settings/") {
		return true
	}
	switch path {
	case "/logs/clear", "/logs/debug", "/api/fs/browse", "/library/albums/batch", "/library/tracks/batch",
		"/library/merge", "/library/tracks/split",
		"/quarantine/purge", "/quarantine/force-import", "/quarantine/retry":
		return true
	}
	if strings.HasPrefix(path, "/duplicates/") && strings.Contains(path, "delete") {
		return true
	}
	if path == "/audit/revert-actor" || (strings.HasPrefix(path, "/audit/") && strings.HasSuffix(path, "/undo")) {
		return true
	}
	if strings.HasPrefix(path, "/maintenance/health/jobs/") {
		return true
	}
	if strings.HasPrefix(path, "/upload/session/") && (strings.HasSuffix(path, "/import") || strings.HasSuffix(path, "/delete") || strings.HasSuffix(path, "/remove-album")) {
		return true
	}
	if hasAdminMutationSuffix(path) {
		return true
	}
	return false
}

func hasAdminMutationSuffix(path string) bool {
	for _, sfx := range []string{"/delete", "/tags", "/cover", "/match", "/unmatch", "/switch-edition", "/reassign", "/replace", "/lyrics"} {
		if !strings.HasSuffix(path, sfx) {
			continue
		}
		if strings.HasPrefix(path, "/releases/") || strings.HasPrefix(path, "/tracks/") || strings.HasPrefix(path, "/albums/local/") || strings.HasPrefix(path, "/artists/") {
			return true
		}
	}
	return false
}

func (s *Server) recordSlowRequest(method, path string, dur time.Duration) {
	now := time.Now()
	cutoff := now.Add(-60 * time.Second)
	s.slowMu.Lock()
	defer s.slowMu.Unlock()
	kept := s.slowReqs[:0]
	for _, rec := range s.slowReqs {
		if rec.at.After(cutoff) {
			kept = append(kept, rec)
		}
	}
	kept = append(kept, slowRequestRecord{at: now, method: method, path: path, dur: dur})
	if len(kept) > 50 {
		kept = kept[len(kept)-50:]
	}
	s.slowReqs = kept
}

func (s *Server) applyRuntimeSaturation(ft FooterStatus) FooterStatus {
	cutoff := time.Now().Add(-60 * time.Second)
	s.slowMu.Lock()
	kept := s.slowReqs[:0]
	for _, rec := range s.slowReqs {
		if rec.at.After(cutoff) {
			kept = append(kept, rec)
		}
	}
	s.slowReqs = kept
	slowCnt := len(kept)
	var last slowRequestRecord
	if slowCnt > 0 {
		last = kept[slowCnt-1]
	}
	s.slowMu.Unlock()

	ft.SlowRequestCount = slowCnt
	if slowCnt > 0 {
		ft.HighLoad = true
		ft.SaturationLabel = fmt.Sprintf("Slow responses (%d)", slowCnt)
		ft.SaturationDetail = fmt.Sprintf("Last slow: %s %s (%s) · %d goroutines · %d MiB heap", last.method, last.path, last.dur.Round(time.Millisecond), ft.Goroutines, ft.HeapAllocMB)
	}
	return ft
}

func (s *Server) handleFooterStatus(w http.ResponseWriter, r *http.Request) {
	t := s.templates["home"]
	if t == nil {
		for _, cand := range s.templates {
			if cand != nil {
				t = cand
				break
			}
		}
	}
	okRoots, _ := s.rootsWritable(r.Context())
	data := map[string]any{
		"Footer":            s.applyRuntimeSaturation(s.backend.FooterStatus(r.Context())),
		"RootsReadOnlyMode": !okRoots,
		"ScanDisabled":      !okRoots && !s.hasReadableRoots(r.Context()),
	}
	renderPartialTemplate(w, t, "status_footer", data)
}
