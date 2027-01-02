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
	"regexp"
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
	mbzRowsTmpl         *template.Template
	logRowsTmpl         *template.Template
	importSessionsTmpl  *template.Template
	logBuf              *LogBuffer
	authTmpls           map[string]*template.Template
	setupPrompt         bool
	trustedProxyCIDRs   []*net.IPNet
	prometheusMetrics   bool
	buildVersion        string
	buildCommit         string
	webhookClient       *http.Client
	assetVersion        string
	staticAssets        map[string]staticAssetEntry
	startedAt           time.Time
	rootsMu             sync.Mutex
	rootsSig            string
	rootsWritableOK     bool
	rootsWritableReason string
	sseMu               sync.Mutex
	sseDone             chan struct{}
	sseClosed           bool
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

var (
	reHTTP503 = regexp.MustCompile(`\b503\b`)
	reHTTP429 = regexp.MustCompile(`\b429\b`)
)

func formatReadableError(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	switch {
	case reHTTP503.MatchString(low) || strings.Contains(low, "service unavailable") || strings.Contains(low, "temporarily busy"):
		if strings.Contains(low, "musicbrainz") || strings.Contains(low, "/ws/2/") || strings.Contains(low, "mb ") {
			return "MusicBrainz unavailable (HTTP 503) — retrying"
		}
		return "Upstream service unavailable (HTTP 503)"
	case reHTTP429.MatchString(low) || strings.Contains(low, "rate limit") || strings.Contains(low, "too many requests"):
		return "Rate limited (HTTP 429) — retrying"
	case strings.Contains(low, "circuit breaker"):
		return "Upstream temporarily paused (circuit breaker)"
	case strings.Contains(low, "duration mismatch"):
		return "Duration mismatch (file length differs from expected track)"
	case strings.Contains(low, "timed out") || strings.Contains(low, "timeout") || strings.Contains(low, "stalled"):
		return "Transfer or search timed out"
	case strings.Contains(low, "peer rejected") || strings.Contains(low, "reject"):
		return "Peer rejected transfer"
	case strings.Contains(low, "format") || strings.Contains(low, "unsupported media") || strings.Contains(low, "corrupt"):
		return "Unsupported or corrupt audio format"
	case strings.Contains(low, "identity") || strings.Contains(low, "conflict"):
		return "Tag identity conflict (wrong track or edition)"
	case strings.Contains(low, "no matching release"):
		return "No matching release found on peers"
	default:
		if len(s) > 120 {
			return s[:117] + "..."
		}
		return s
	}
}

func formatPercent(v float64) string {
	if v <= 0 {
		return "0.0%"
	}
	if v < 0.1 {
		return "<0.1%"
	}
	return fmt.Sprintf("%.1f%%", v)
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
		"join":                strings.Join,
		"artistURL":           canonicalArtistURL,
		"artistCreditParts":   splitArtistCreditParts,
		"firstArtistPart":     firstArtistCreditPart,
		"releaseURL":          canonicalReleaseURL,
		"discographySections": buildDiscographySections,
		"editionGroups":       buildEditionGroups,
		"hasPrefix":           strings.HasPrefix,
		"formatReadableError": formatReadableError,
		"formatPercent":       formatPercent,
		"sub":                 func(a, b int) int { return a - b },
		"thumbURL":            thumbURLForCover,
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
		"undoKindLabel": func(k string) string {
			switch k {
			case "file_restore":
				return "Restore File"
			case "tag_rollback":
				return "Rollback Tags"
			case "move_back":
				return "Move Back"
			default:
				return k
			}
		},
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
			files = append(files, "templates/queue_rows.html", "templates/mbz_rows.html")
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
	rowsTmpl, err := template.New("queue_rows").Funcs(funcs).ParseFS(templateFS, "templates/_partials.html", "templates/queue_rows.html")
	if err != nil {
		return nil, fmt.Errorf("parse queue_rows template: %w", err)
	}
	mbzRowsTmpl, err := template.New("mbz_rows").Funcs(funcs).ParseFS(templateFS, "templates/mbz_rows.html")
	if err != nil {
		return nil, fmt.Errorf("parse mbz_rows template: %w", err)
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
	t, err := template.New("setup_layout").Funcs(funcs).ParseFS(templateFS, "templates/_partials.html", "templates/setup.html")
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
		mbzRowsTmpl:        mbzRowsTmpl,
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
		case ".svg":
			ct = "image/svg+xml"
		}
		assets[name] = staticAssetEntry{
			data:        data,
			etag:        staticAssetETag(data),
			contentType: ct,
		}
	}
	return assets, hex.EncodeToString(h.Sum(nil))[:12]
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
			rule.Scope = domain.MonitoringScope(sc)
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
		rule.QualityProfile = domain.QualityProfile(qp)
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
	switch domain.RuleMode(mode) {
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

const rootsNegativeCacheTTL = 8 * time.Second

func (s *Server) refreshRootsCache(ctx context.Context) (writable bool, reason string, readable bool) {
	sig := s.rootsSignature()
	s.rootsMu.Lock()
	ttl := rootsCacheTTL
	if !s.rootsWritableOK {
		ttl = rootsNegativeCacheTTL
	}
	if !s.rootsCheckedAt.IsZero() && s.rootsSig == sig && time.Since(s.rootsCheckedAt) < ttl {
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
	s.rootsCheckedAt = time.Now()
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
		case ".svg":
			ent.contentType = "image/svg+xml"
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
	} else if _, ok := data["Footer"]; !ok {
		data["Footer"] = s.applyRuntimeSaturation(s.backend.FooterStatus(r.Context()))
	}
	if _, ok := data["Query"]; !ok {
		data["Query"] = r.URL.Query().Get("q")
	}
	if _, ok := data["AssetVersion"]; !ok {
		data["AssetVersion"] = s.assetVersion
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
	if _, ok := data["NoDownloaderConfigured"]; !ok {
		if ft, hasFt := data["Footer"].(FooterStatus); hasFt {
			data["NoDownloaderConfigured"] = ft.NoDownloaderConfigured
		} else if page == "queue" || page == "health" || page == "home" || page == "settings" {
			data["NoDownloaderConfigured"] = s.backend.FooterStatus(r.Context()).NoDownloaderConfigured
		}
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
	if ft.BuildVersion == "" {
		ft.BuildVersion, ft.BuildCommit = formatBuildFooter(s.buildVersion, s.buildCommit)
	}
	return ft
}

// SetBuildInfo configures the daemon version tag and git commit displayed in the status footer.
func (s *Server) SetBuildInfo(version, commit string) {
	if s == nil {
		return
	}
	s.buildVersion = strings.TrimSpace(version)
	s.buildCommit = strings.TrimSpace(commit)
}

func formatBuildFooter(version, commit string) (display, title string) {
	v := strings.TrimSpace(version)
	c := strings.TrimSpace(commit)
	hasCommit := c != "" && !strings.EqualFold(c, "unknown")
	hasTag := v != "" && v != "dev" && v != "(devel)"
	if hasTag {
		if hasCommit {
			return v, c
		}
		return v, ""
	}
	if hasCommit {
		short := c
		if len(short) > 7 {
			short = short[:7]
		}
		return "main@" + short, c
	}
	return "", ""
}

func navKeyFromURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	p := u.Path
	switch {
	case p == "/" || p == "":
		return "home"
	case strings.HasPrefix(p, "/library"), strings.HasPrefix(p, "/releases"), strings.HasPrefix(p, "/release-groups"), strings.HasPrefix(p, "/albums"), strings.HasPrefix(p, "/labels"):
		return "library"
	case strings.HasPrefix(p, "/search"):
		return "search"
	case strings.HasPrefix(p, "/stats"):
		return "stats"
	case strings.HasPrefix(p, "/artists"):
		return "artists"
	case strings.HasPrefix(p, "/activity"), strings.HasPrefix(p, "/queue"):
		return "queue"
	case strings.HasPrefix(p, "/import"), strings.HasPrefix(p, "/upload"):
		return "import"
	case strings.HasPrefix(p, "/maintenance/health"):
		return "health"
	case strings.HasPrefix(p, "/duplicates"):
		return "duplicates"
	case strings.HasPrefix(p, "/review"), strings.HasPrefix(p, "/quarantine"):
		return "review"
	case strings.HasPrefix(p, "/settings"):
		return "settings"
	case strings.HasPrefix(p, "/logs"):
		return "logs"
	default:
		return ""
	}
}

func (s *Server) handleScanProgressStatus(w http.ResponseWriter, r *http.Request) {
	t := s.templates["home"]
	if t == nil {
		http.Error(w, "template not found", http.StatusInternalServerError)
		return
	}
	var scan LibraryScanStatus
	if sp, ok := s.backend.(interface {
		ScanProgress(context.Context) LibraryScanStatus
	}); ok {
		scan = sp.ScanProgress(r.Context())
	}
	renderPartialTemplate(w, t, "home_scan_progress", scan)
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
	ft := s.applyRuntimeSaturation(s.backend.FooterStatus(r.Context()))
	nav := navKeyFromURL(r.Header.Get("HX-Current-URL"))
	data := map[string]any{
		"Nav":               nav,
		"Footer":            ft,
		"NavSections":       BuildNavSections(ft),
		"SidebarOOB":        true,
		"RootsReadOnlyMode": !okRoots,
		"ScanDisabled":      !okRoots && !s.hasReadableRoots(r.Context()),
	}
	renderPartialTemplate(w, t, "status_footer", data)
}
