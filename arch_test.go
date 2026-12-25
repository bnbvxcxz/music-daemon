package musicdaemon_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestArchitectureImportBoundaries(t *testing.T) {
	fset := token.NewFileSet()
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		pkgDir := filepath.ToSlash(filepath.Dir(path))
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if pkgDir == "internal/domain" {
				if p == "database/sql" || p == "net/http" || p == "os" || strings.HasPrefix(p, "github.com/bnbvxcxz/music-daemon/internal/") {
					t.Errorf("internal/domain purity violation in %s: forbidden import %q", path, p)
				}
			}
			if pkgDir != "internal/store" && p == "database/sql" {
				t.Errorf("SQL isolation violation in %s: database/sql imported outside internal/store", path)
			}
			switch pkgDir {
			case "internal/app":
				if p == "github.com/bnbvxcxz/music-daemon/internal/web" {
					t.Errorf("layering violation in %s: internal/app must not import internal/web", path)
				}
			case "internal/store", "internal/matcher", "internal/judge", "internal/tagger":
				if p == "github.com/bnbvxcxz/music-daemon/internal/web" || p == "github.com/bnbvxcxz/music-daemon/internal/app" {
					t.Errorf("layering violation in %s: must not import internal/app or internal/web (%q)", path, p)
				}
			}
		}

		if pkgDir != "internal/httpclient" {
			srcBytes, rErr := os.ReadFile(path)
			if rErr != nil {
				return rErr
			}
			src := string(srcBytes)
			for _, bad := range []string{"&http.Client{", "http.Client{", "http.Get(", "http.Post(", "http.DefaultClient"} {
				if strings.Contains(src, bad) {
					t.Errorf("HTTP client isolation violation in %s: contains %q outside internal/httpclient", path, bad)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
}

func TestETagAndHotPathQueryGuards(t *testing.T) {
	// 1. No raw If-None-Match string equality in internal/web/.
	webFiles, err := filepath.Glob(filepath.Join("internal", "web", "*.go"))
	if err != nil {
		t.Fatalf("glob internal/web: %v", err)
	}
	for _, wf := range webFiles {
		if strings.HasSuffix(wf, "_test.go") {
			continue
		}
		raw, rErr := os.ReadFile(wf)
		if rErr != nil {
			t.Fatalf("read %s: %v", wf, rErr)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if strings.Contains(line, "If-None-Match") && !strings.Contains(line, "headerMatchesETag") {
				t.Errorf("%s:%d must use headerMatchesETag for If-None-Match comparison", wf, i+1)
			}
		}
	}

	// 2. No regexp_replace path-stripping or COUNT(*) OVER() in summary/hot-path store queries.
	storeFiles, err := filepath.Glob(filepath.Join("internal", "store", "*.go"))
	if err != nil {
		t.Fatalf("glob internal/store: %v", err)
	}
	for _, sf := range storeFiles {
		if strings.HasSuffix(sf, "_test.go") {
			continue
		}
		raw, rErr := os.ReadFile(sf)
		if rErr != nil {
			t.Fatalf("read %s: %v", sf, rErr)
		}
		src := string(raw)
		if strings.Contains(src, `regexp_replace(path, '/[^/]+$'`) {
			t.Errorf("%s uses regexp_replace path-stripping; use strpos/reverse or summary table", sf)
		}
		for _, hotTable := range []string{"library_album_summaries", "library_artist_summaries", "library_genre_summaries", "audit_log"} {
			if idx := strings.Index(src, hotTable); idx >= 0 {
				// Check no COUNT(*) OVER() in queries touching summary tables or audit_log.
				for _, line := range strings.Split(src, "\n") {
					if strings.Contains(line, "COUNT(*) OVER()") && strings.Contains(line, hotTable) {
						t.Errorf("%s uses COUNT(*) OVER() on %s", sf, hotTable)
					}
				}
			}
		}
	}
}

func TestSummaryRollupSyncCoverage(t *testing.T) {
	writeRaw, err := os.ReadFile(filepath.Join("internal", "store", "track_repo_write.go"))
	if err != nil {
		t.Fatalf("read track_repo_write.go: %v", err)
	}
	writeSrc := string(writeRaw)
	requiredSyncMethods := []string{
		"DeleteTrackByID", "DeleteTrackByPath", "DeleteTracksByPaths", "DeleteTracksByReleaseMBID",
		"UpsertTrackMeta", "DeleteTrackMetaByPaths", "DeleteTrackMetaByReleaseMBID",
		"UpsertTrackAlbumArtist", "UpsertTrackMetaBatchEdit", "UpsertTrackReleaseTrackMBID",
		"ClearTrackReleaseMBID", "ClearReleaseMBID", "UpdateTrackBatchEdit",
	}
	for _, fn := range requiredSyncMethods {
		re := regexp.MustCompile(`(?s)func \(r \*pgTrackRepo\) ` + fn + `\(.*?\n\}`)
		body := re.FindString(writeSrc)
		if body == "" {
			t.Errorf("missing method %s in track_repo_write.go", fn)
			continue
		}
		if !strings.Contains(body, "refreshSummariesIfStandalone") && !strings.Contains(body, "refreshLibrarySummariesTx") && !strings.Contains(body, "scheduleSummaryRefresh") {
			t.Errorf("track_repo_write.go:%s must sync library summaries when standalone", fn)
		}
	}

	// Scan all pgTrackRepo methods doing DELETE FROM library_tracks / UPDATE library_tracks
	// (excluding an explicit non-rollup column allowlist) so pruning/batch methods cannot omit sync.
	nonRollupUpdateAllowlist := map[string]bool{
		"UpdateTrackPath":                      true,
		"UpdateTrackPathByOldPath":             true,
		"UpdateTrackMetadata":                  true,
		"UpdateTrackTagsByPath":                true,
		"UpdateTrackPartialTags":               true,
		"MatchTrackMBIDs":                      true,
		"UpdateTrackReleaseMBIDByPath":         true,
		"UpdateTrackReleaseAndGroupMBIDByPath": true,
		"SetTrackCutoffLock":                   true,
		"SetTrackStarred":                      true,
		"ReplaceStarredTracks":                 true,
		"UpdateTrackLyrics":                    true,
		"UpdateTrackAlbumTitleByPath":          true,
		"UpdateTrackDiscNumberByPath":          true,
		"ToggleTrackCutoffLock":                true,
		"ToggleTrackIgnoreMBMatching":          true,
		"SetTracksIgnoreMBMatching":            true,
		"UpdateTrackReplaced":                  true,
		"ReassignTrackByID":                    true,
		"UpsertReassignedTrack":                true,
		"UpdateTrackDuration":                  true,
	}
	repoFiles, err := filepath.Glob(filepath.Join("internal", "store", "track_repo*.go"))
	if err != nil {
		t.Fatalf("glob track_repo*.go: %v", err)
	}
	methodRe := regexp.MustCompile(`(?s)func \(r \*pgTrackRepo\) ([A-Za-z0-9_]+)\(.*?\n\}`)
	for _, rf := range repoFiles {
		if strings.HasSuffix(rf, "_test.go") {
			continue
		}
		rRaw, rErr := os.ReadFile(rf)
		if rErr != nil {
			t.Fatalf("read %s: %v", rf, rErr)
		}
		for _, m := range methodRe.FindAllStringSubmatch(string(rRaw), -1) {
			name, body := m[1], m[0]
			hasDelete := strings.Contains(body, "DELETE FROM library_tracks")
			hasUpdate := strings.Contains(body, "UPDATE library_tracks")
			if !hasDelete && (!hasUpdate || nonRollupUpdateAllowlist[name]) {
				continue
			}
			if !strings.Contains(body, "refreshSummariesIfStandalone") && !strings.Contains(body, "refreshLibrarySummariesTx") && !strings.Contains(body, "scheduleSummaryRefresh") {
				t.Errorf("%s:%s mutates library_tracks without calling refreshSummariesIfStandalone", rf, name)
			}
		}
	}

	// Verify indexImportedTracks in worker refreshes summaries.
	acqRaw, err := os.ReadFile(filepath.Join("internal", "worker", "pipeline_acquire.go"))
	if err != nil {
		t.Fatalf("read pipeline_acquire.go: %v", err)
	}
	reIdx := regexp.MustCompile(`(?s)func \(w \*Worker\) indexImportedTracks\(.*?\n\}`)
	idxBody := reIdx.FindString(string(acqRaw))
	if !strings.Contains(idxBody, "RefreshLibrarySummaries") {
		t.Errorf("pipeline_acquire.go:indexImportedTracks must call RefreshLibrarySummaries")
	}

	// Verify non-scan InTx blocks in internal/app that mutate Tracks() call RefreshLibrarySummaries.
	appFiles, err := filepath.Glob(filepath.Join("internal", "app", "*.go"))
	if err != nil {
		t.Fatalf("glob internal/app: %v", err)
	}
	inTxRe := regexp.MustCompile(`(?s)\.InTx\([^,]+,\s*"([^"]+)"(.*?)\n\t\}\)`)
	for _, af := range appFiles {
		if strings.HasSuffix(af, "_test.go") {
			continue
		}
		raw, rErr := os.ReadFile(af)
		if rErr != nil {
			t.Fatalf("read %s: %v", af, rErr)
		}
		for _, m := range inTxRe.FindAllStringSubmatch(string(raw), -1) {
			opName, block := m[1], m[2]
			if opName == "persist scan batch" || opName == "organize_move tx" || opName == "batch_edit_track tx" {
				continue
			}
			if strings.Contains(block, "txSt.Tracks().") && !strings.Contains(block, "RefreshLibrarySummaries") {
				t.Errorf("%s InTx(%q) mutates txSt.Tracks() without calling RefreshLibrarySummaries", af, opName)
			}
		}
	}
}

func TestDaemonStateAccessGuard(t *testing.T) {
	// Only approved state layer files may reference raw daemon_state SQL or legacy setStateJSON/decodeStateFromMapOrDB.
	approved := map[string]bool{
		"internal/store/state_repo.go":  true,
		"internal/app/state_store.go":   true,
		"internal/app/store_backend.go": true,
	}
	legacyAllowlist := map[string]bool{
		"internal/app/catalog_artists.go":  true,
		"internal/app/catalog_labels.go":   true,
		"internal/app/catalog_releases.go": true,
		"internal/app/catalog_search.go":   true,
		"internal/app/store_album_ops.go":  true,
		"internal/app/store_cover_ops.go":  true,
		"internal/app/store_health_ops.go": true,
		"internal/store/artist_repo.go":    true,
	}
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return walkErr
		}
		slash := filepath.ToSlash(path)
		if approved[slash] || legacyAllowlist[slash] {
			return nil
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		src := string(raw)
		for _, bad := range []string{"daemon_state", "setStateJSON(", "decodeStateFromMapOrDB("} {
			if strings.Contains(src, bad) {
				t.Errorf("daemon_state access violation in %s: contains %q (route through internal/app/state_store.go or internal/store/state_repo.go)", slash, bad)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
}

func TestWebRouteMiddlewareParity(t *testing.T) {
	webFiles, err := filepath.Glob(filepath.Join("internal", "web", "*.go"))
	if err != nil {
		t.Fatalf("glob internal/web: %v", err)
	}

	routeRe := regexp.MustCompile(`mux\.HandleFunc\(\s*"(?:[A-Z]+\s+)?(/[^"]+)"`)
	var routes []string
	var routePatterns []*regexp.Regexp
	for _, wf := range webFiles {
		if strings.HasSuffix(wf, "_test.go") {
			continue
		}
		raw, rErr := os.ReadFile(wf)
		if rErr != nil {
			t.Fatalf("read %s: %v", wf, rErr)
		}
		for _, m := range routeRe.FindAllStringSubmatch(string(raw), -1) {
			pat := m[1]
			if pat == "/{$}" {
				pat = "/"
			}
			routes = append(routes, pat)
			rePat := "^" + regexp.MustCompile(`\\\{[^}]+\\\}`).ReplaceAllString(regexp.QuoteMeta(pat), `[^/]+`) + "$"
			routePatterns = append(routePatterns, regexp.MustCompile(rePat))
		}
	}
	if len(routes) == 0 {
		t.Fatal("no routes discovered in internal/web/*.go")
	}

	matchesAnyRoute := func(kind, lit string) bool {
		for i, r := range routes {
			switch kind {
			case "exact":
				if routePatterns[i].MatchString(lit) {
					return true
				}
			case "prefix":
				// Route or its static prefix starts with lit (or lit is a prefix of a parameterized route).
				cleanR := strings.Split(r, "{")[0]
				if strings.HasPrefix(r, lit) || strings.HasPrefix(cleanR, lit) || (strings.HasPrefix(lit, cleanR) && cleanR != "/") {
					return true
				}
			case "suffix":
				if strings.HasSuffix(r, lit) {
					return true
				}
			}
		}
		return false
	}

	targetFuncs := map[string]bool{
		"shouldCapRequestBody":    true,
		"isSheddablePoll":         true,
		"expensiveRouteTier":      true,
		"isExcludedSlowPath":      true,
		"shouldCompressHTTP":      true,
		"isJSONETagCandidatePath": true,
		"enforceSetupAndAuth":     true,
	}

	fset := token.NewFileSet()
	checked := 0
	for _, wf := range webFiles {
		if strings.HasSuffix(wf, "_test.go") {
			continue
		}
		f, pErr := parser.ParseFile(fset, wf, nil, 0)
		if pErr != nil {
			t.Fatalf("parse %s: %v", wf, pErr)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !targetFuncs[fn.Name.Name] {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BinaryExpr:
					if x.Op == token.EQL {
						for _, side := range []ast.Expr{x.X, x.Y} {
							if bl, ok := side.(*ast.BasicLit); ok && bl.Kind == token.STRING {
								if lit, uErr := strconv.Unquote(bl.Value); uErr == nil && strings.HasPrefix(lit, "/") {
									checked++
									if !matchesAnyRoute("exact", lit) {
										t.Errorf("%s (%s): exact middleware path %q does not match any registered route", wf, fn.Name.Name, lit)
									}
								}
							}
						}
					}
				case *ast.CallExpr:
					sel, ok := x.Fun.(*ast.SelectorExpr)
					if !ok || len(x.Args) != 2 {
						return true
					}
					var kind string
					switch sel.Sel.Name {
					case "HasPrefix":
						kind = "prefix"
					case "HasSuffix":
						kind = "suffix"
					default:
						return true
					}
					if bl, ok := x.Args[1].(*ast.BasicLit); ok && bl.Kind == token.STRING {
						if lit, uErr := strconv.Unquote(bl.Value); uErr == nil && strings.HasPrefix(lit, "/") {
							checked++
							if !matchesAnyRoute(kind, lit) {
								t.Errorf("%s (%s): %s(%q) does not match any registered route", wf, fn.Name.Name, sel.Sel.Name, lit)
							}
						}
					}
				}
				return true
			})
		}
	}
	if checked == 0 {
		t.Fatal("no middleware path checks inspected")
	}
}

func TestNoRawWantedStatusLiterals(t *testing.T) {
	bannedGoLiterals := []string{`"canceled"`, `"cancelled"`, `"rejected"`, `"skipped"`}
	for _, dir := range []string{
		filepath.Join("internal", "store"),
		filepath.Join("internal", "app"),
		filepath.Join("internal", "worker"),
		filepath.Join("internal", "web"),
	} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatalf("glob %s: %v", dir, err)
		}
		for _, gf := range files {
			if strings.HasSuffix(gf, "_test.go") {
				continue
			}
			raw, rErr := os.ReadFile(gf)
			if rErr != nil {
				t.Fatalf("read %s: %v", gf, rErr)
			}
			src := string(raw)
			if strings.Contains(src, "wantedTerminalStatusesSQL") {
				t.Errorf("%s must use domain.WantedTerminalStatuses instead of wantedTerminalStatusesSQL", gf)
			}
			for _, bad := range bannedGoLiterals {
				for lineNo, line := range strings.Split(src, "\n") {
					if strings.Contains(line, "`json:") {
						continue
					}
					if filepath.ToSlash(gf) == "internal/web/catalog_handlers.go" && strings.Contains(line, `r.URL.Query().Get("skipped")`) {
						continue
					}
					if strings.Contains(line, bad) {
						t.Errorf("%s:%d contains raw wanted status literal %s; use domain.WantedStatus* constant", gf, lineNo+1, bad)
					}
				}
			}
		}
	}

	tmplFiles, err := filepath.Glob(filepath.Join("internal", "web", "templates", "*.html"))
	if err != nil {
		t.Fatalf("glob templates: %v", err)
	}
	bannedTemplateStatuses := []string{`"canceled"`, `"cancelled"`, `"rejected"`, `"skipped"`, `"completed"`, `"imported"`, `"failed"`, `"pending"`, `"searching"`, `"downloading"`, `"staged"`}
	for _, tf := range tmplFiles {
		raw, rErr := os.ReadFile(tf)
		if rErr != nil {
			t.Fatalf("read %s: %v", tf, rErr)
		}
		src := string(raw)
		for _, bad := range bannedTemplateStatuses {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains raw status literal %s; use typed Go view helper methods instead", tf, bad)
			}
		}
	}
}

func TestWebTestsUseRouterNotDirectHandlers(t *testing.T) {
	testFiles, err := filepath.Glob(filepath.Join("internal", "web", "*_test.go"))
	if err != nil {
		t.Fatalf("glob web tests: %v", err)
	}
	directCallRe := regexp.MustCompile(`\.handle[A-Z]\w*\(`)
	for _, tf := range testFiles {
		raw, rErr := os.ReadFile(tf)
		if rErr != nil {
			t.Fatalf("read %s: %v", tf, rErr)
		}
		for lineNo, line := range strings.Split(string(raw), "\n") {
			if directCallRe.MatchString(line) {
				t.Errorf("%s:%d calls handler method directly (%s); route through Server.Handler().ServeHTTP instead", tf, lineNo+1, strings.TrimSpace(line))
			}
		}
	}
}

func TestSQLDriverStubRatchet(t *testing.T) {
	// Freeze the exact set of *_test.go files allowed to import database/sql/driver
	// so new tests use real Postgres in internal/store/pg_integration_test.go instead.
	allowed := map[string]bool{
		"internal/app/activity_parity_test.go":             true,
		"internal/app/backup_roundtrip_test.go":            true,
		"internal/app/health_rework_test.go":               true,
		"internal/app/monitoring_modes_test.go":            true,
		"internal/app/root_prune_backup_test.go":           true,
		"internal/lyrics/lyrics_test.go":                   true,
		"internal/scanner/scanner_sync_test.go":            true,
		"internal/scanner/scanner_test.go":                 true,
		"internal/store/budget_test.go":                    true,
		"internal/store/cache_and_unmonitor_test.go":       true,
		"internal/store/leases_test.go":                    true,
		"internal/store/migrations_028_test.go":            true,
		"internal/store/sql_fixes_test.go":                 true,
		"internal/store/store_test.go":                     true,
		"internal/store/transfer_history_test.go":          true,
		"internal/web/monitoring_cover_cooldown_test.go":   true,
		"internal/web/perf_budget_test.go":                 true,
		"internal/web/real_media_test.go":                  true,
		"internal/web/slow_db_test.go":                     true,
		"internal/web/store_backend_sql_test.go":           true,
		"internal/web/web_test.go":                         true,
		"internal/worker/acquire_rule_gate_test.go":        true,
		"internal/worker/audit_peers_test.go":              true,
		"internal/worker/cadence_lyrics_test.go":           true,
		"internal/worker/daily_backup_test.go":             true,
		"internal/worker/finalize_imported_test.go":        true,
		"internal/worker/hygiene_acquire_pipeline_test.go": true,
		"internal/worker/lifecycle_fallback_test.go":       true,
		"internal/worker/loudness_cache_test.go":           true,
		"internal/worker/pipelines_sql_test.go":            true,
		"internal/worker/worker_test.go":                   true,
	}
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return walkErr
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		if strings.Contains(string(raw), `"database/sql/driver"`) {
			slash := filepath.ToSlash(path)
			if !allowed[slash] {
				t.Errorf("new database/sql/driver stub test %s forbidden; add real Postgres test in internal/store/pg_integration_test.go", slash)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
}

func TestNoNilPathGuardInWriteCalls(t *testing.T) {
	callRe := regexp.MustCompile(`\b(?:tagger\.)?(?:AtomicReplaceFile|MoveFile|MoveFileOverwrite)\s*\(([^)]*)\)`)
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return walkErr
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		for _, m := range callRe.FindAllStringSubmatch(string(raw), -1) {
			args := strings.Split(m[1], ",")
			if len(args) > 0 && strings.TrimSpace(args[len(args)-1]) == "nil" {
				t.Errorf("%s passes nil PathGuard to %s", filepath.ToSlash(path), m[0])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
}

func TestMultipartHandlersUseMaxBytesReader(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("internal", "web", "*.go"))
	if err != nil {
		t.Fatalf("glob internal/web: %v", err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			t.Fatalf("read %s: %v", path, rErr)
		}
		src := string(raw)
		if strings.Contains(src, "ParseMultipartForm(") && !strings.Contains(src, "http.MaxBytesReader(") {
			t.Errorf("%s calls ParseMultipartForm without http.MaxBytesReader", filepath.ToSlash(path))
		}
	}
}

func TestNoRawNewClientInExternalURLPaths(t *testing.T) {
	raw, err := os.ReadFile("internal/worker/scheduler.go")
	if err != nil {
		t.Fatalf("read scheduler.go: %v", err)
	}
	if strings.Contains(string(raw), "httpclient.NewClient(") {
		t.Errorf("internal/worker/scheduler.go uses httpclient.NewClient instead of NewSafeClient for external URLs")
	}
	for _, path := range []string{"internal/worker/import_lists.go", "internal/web/stream_handlers.go"} {
		b, rErr := os.ReadFile(path)
		if rErr != nil {
			t.Fatalf("read %s: %v", path, rErr)
		}
		if !strings.Contains(string(b), "httpclient.NewSafeClient(") {
			t.Errorf("%s must instantiate httpclient.NewSafeClient for user-configured external URLs", path)
		}
	}
}

func TestMutatingRoutesRequireWritableParity(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("internal", "web", "server_routes.go"))
	if err != nil {
		t.Fatalf("read server_routes.go: %v", err)
	}
	diskMutatingSuffixes := []string{
		"/tags",
		"/cover",
		"/replace",
		"/organize/execute",
		"/duplicates/delete",
		"/duplicates/bulk-delete",
		"/quarantine/purge",
		"/quarantine/retry",
		"/quarantine/force-import",
		"/audit/{id}/undo",
		"/audit/revert-actor",
		"/tracks/{id}/delete",
		"/releases/mbz/{mbid}/delete",
		"/releases/{mbid}/delete",
		"/upload/session/{id}/chunk",
		"/upload/session/{id}/extract",
		"/upload/session/{id}/import",
		"/upload/session/{id}/remove-album",
	}
	routeRe := regexp.MustCompile(`mux\.HandleFunc\("(POST|PUT|DELETE)\s+([^"]+)",\s*(.+)\)`)
	for _, line := range strings.Split(string(raw), "\n") {
		m := routeRe.FindStringSubmatch(line)
		if len(m) != 4 {
			continue
		}
		route, rhs := m[2], m[3]
		if strings.Contains(rhs, "s.requireWritable(") {
			continue
		}
		for _, suf := range diskMutatingSuffixes {
			if strings.HasSuffix(route, suf) {
				t.Errorf("disk-mutating route %s %s does not wrap handler with s.requireWritable(...)", m[1], route)
			}
		}
	}
}

func TestWebNonAppImportsRatchet(t *testing.T) {
	allowed := map[string]bool{
		"github.com/bnbvxcxz/music-daemon/internal/app":        true,
		"github.com/bnbvxcxz/music-daemon/internal/coverart":   true,
		"github.com/bnbvxcxz/music-daemon/internal/domain":     true,
		"github.com/bnbvxcxz/music-daemon/internal/httpclient": true,
		"github.com/bnbvxcxz/music-daemon/internal/lyrics":     true,
		"github.com/bnbvxcxz/music-daemon/internal/matcher":    true,
		"github.com/bnbvxcxz/music-daemon/internal/mb":         true,
		"github.com/bnbvxcxz/music-daemon/internal/subsonic":   true,
		"github.com/bnbvxcxz/music-daemon/internal/tagger":     true,
		"github.com/bnbvxcxz/music-daemon/internal/worker":     true,
		"github.com/bnbvxcxz/music-daemon/internal/ytdlp":      true,
	}
	fset := token.NewFileSet()
	files, err := filepath.Glob(filepath.Join("internal", "web", "*.go"))
	if err != nil {
		t.Fatalf("glob internal/web: %v", err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, pErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if pErr != nil {
			t.Fatalf("parse %s: %v", path, pErr)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(p, "github.com/bnbvxcxz/music-daemon/") && !allowed[p] {
				t.Errorf("%s introduces new internal/web dependency %s", filepath.ToSlash(path), p)
			}
		}
	}
}
