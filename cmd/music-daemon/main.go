// Command music-daemon runs the MusicBrainz-keyed acquisition worker,
// periodic artist monitor, Subsonic scan notifier, and embedded HTMX UI.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/lib/pq"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/web"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

type appConfig struct {
	DatabaseURL             string
	HTTPAddr                string
	MusicRoot               string
	ReadOnlyRoots           []string
	StagingRoot             string
	QuarantineDir           string
	Subcommand              string
	SlskdURL                string
	SlskdAPIKey             string
	SlskdDownloadRoot       string
	SlskdLocalDownloadRoot  string
	SubsonicURL             string
	SubsonicUser            string
	SubsonicPass            string
	YtdlpBin                string
	YtdlpCookies            string
	AcoustIDAPIKey          string
	FetchCoverArt           bool
	EmbedCoverArt           bool
	TrustedProxyCIDRs       []string
	PrometheusMetrics       bool
	FanartTVAPIKey          string
	DeezerARL               string
	SettingsEncryptionKey   string
	LogLevel                string
	LogDedupeWindow         time.Duration
	MonitorInterval         time.Duration
	ScanConcurrency         int
	DBStatementTimeout      time.Duration
	MinFreeDiskMB           int
	UploadSessionTTL        time.Duration
	UploadMaxDiskBytes      int64
	UploadMaxExtractBytes   int64
	UploadMaxExtractEntries int
	UploadMinFreeMiB        int64
	UploadProbeWorkers      int
	Healthcheck             bool
}

func loadConfig(args []string, getenv func(string) string) (appConfig, error) {
	envOr := func(k, def string) string {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			return v
		}
		return def
	}

	cfg := appConfig{
		DatabaseURL:            envOr("DATABASE_URL", ""),
		HTTPAddr:               envOr("HTTP_ADDR", ":8080"),
		MusicRoot:              envOr("MUSIC_ROOT", "/music"),
		StagingRoot:            envOr("STAGING_ROOT", "/staging"),
		QuarantineDir:          envOr("QUARANTINE_DIR", ""),
		SlskdURL:               envOr("SLSKD_URL", ""),
		SlskdAPIKey:            envOr("SLSKD_API_KEY", ""),
		SlskdDownloadRoot:      envOr("SLSKD_DOWNLOAD_ROOT", "/downloads"),
		SlskdLocalDownloadRoot: envOr("SLSKD_LOCAL_DOWNLOAD_ROOT", envOr("SLSKD_DOWNLOAD_ROOT", "/downloads")),
		SubsonicURL:            envOr("SUBSONIC_URL", ""),
		SubsonicUser:           envOr("SUBSONIC_USER", ""),
		SubsonicPass:           envOr("SUBSONIC_PASS", ""),
		YtdlpBin:               envOr("YTDLP_BIN", "yt-dlp"),
		YtdlpCookies:           envOr("YTDLP_COOKIES", ""),
		AcoustIDAPIKey:         envOr("ACOUSTID_API_KEY", ""),
		FetchCoverArt:          !strings.EqualFold(envOr("FETCH_COVER_ART", "true"), "false"),
		EmbedCoverArt:          strings.EqualFold(envOr("EMBED_COVER_ART", "false"), "true"),
		PrometheusMetrics:      strings.EqualFold(envOr("PROMETHEUS_METRICS", ""), "true"),
		FanartTVAPIKey:         envOr("FANART_TV_API_KEY", ""),
		DeezerARL:              envOr("DEEZER_ARL", ""),
		SettingsEncryptionKey:  envOr("SETTINGS_ENCRYPTION_KEY", ""),
		LogLevel:               envOr("LOG_LEVEL", "info"),
		LogDedupeWindow:        app.DefaultLogDedupeWindow,
		MonitorInterval:        15 * time.Minute,
		ScanConcurrency:        scanner.DefaultScanConcurrency,
		DBStatementTimeout:     store.DefaultStatementTimeout,
		MinFreeDiskMB:          int(tagger.DefaultMinFreeDiskBytes >> 20),
		UploadSessionTTL:       app.UploadSessionTTL,
	}
	if cfg.SettingsEncryptionKey == "" {
		if kf := envOr("SETTINGS_ENCRYPTION_KEY_FILE", ""); kf != "" {
			if raw, err := os.ReadFile(kf); err == nil {
				cfg.SettingsEncryptionKey = strings.TrimSpace(string(raw))
			}
		}
	}
	parseEnvOverrides(&cfg, getenv)

	fs := flag.NewFlagSet("music-daemon", flag.ContinueOnError)
	fs.StringVar(&cfg.DatabaseURL, "database-url", cfg.DatabaseURL, "PostgreSQL DSN")
	fs.StringVar(&cfg.HTTPAddr, "http-addr", cfg.HTTPAddr, "HTTP listen address")
	fs.StringVar(&cfg.MusicRoot, "music-root", cfg.MusicRoot, "writable /music library root")
	readOnlyRaw := envOr("READ_ONLY_ROOTS", "")
	fs.StringVar(&readOnlyRaw, "read-only-roots", readOnlyRaw, "comma-separated read-only library roots")
	trustedCIDRsRaw := envOr("TRUSTED_PROXY_CIDRS", "")
	fs.StringVar(&trustedCIDRsRaw, "trusted-proxy-cidrs", trustedCIDRsRaw, "comma-separated trusted reverse-proxy CIDRs")
	fs.BoolVar(&cfg.PrometheusMetrics, "prometheus-metrics", cfg.PrometheusMetrics, "enable /metrics Prometheus endpoint")
	fs.StringVar(&cfg.StagingRoot, "staging-root", cfg.StagingRoot, "download staging root")
	fs.StringVar(&cfg.QuarantineDir, "quarantine-dir", cfg.QuarantineDir, "quarantine directory for failed downloads")
	fs.StringVar(&cfg.SlskdURL, "slskd-url", cfg.SlskdURL, "slskd base URL")
	fs.StringVar(&cfg.SlskdAPIKey, "slskd-api-key", cfg.SlskdAPIKey, "slskd API key")
	fs.StringVar(&cfg.SlskdDownloadRoot, "slskd-download-root", cfg.SlskdDownloadRoot, "slskd remote download root")
	fs.StringVar(&cfg.SubsonicURL, "subsonic-url", cfg.SubsonicURL, "OpenSubsonic server URL")
	fs.StringVar(&cfg.SubsonicUser, "subsonic-user", cfg.SubsonicUser, "OpenSubsonic username")
	fs.StringVar(&cfg.SubsonicPass, "subsonic-pass", cfg.SubsonicPass, "OpenSubsonic password")
	fs.StringVar(&cfg.YtdlpBin, "ytdlp-bin", cfg.YtdlpBin, "yt-dlp binary path")
	fs.StringVar(&cfg.YtdlpCookies, "ytdlp-cookies", cfg.YtdlpCookies, "yt-dlp cookies.txt path")
	fs.StringVar(&cfg.AcoustIDAPIKey, "acoustid-api-key", cfg.AcoustIDAPIKey, "AcoustID API key")
	fs.BoolVar(&cfg.FetchCoverArt, "fetch-cover-art", cfg.FetchCoverArt, "fetch cover.jpg from Cover Art Archive on release acquire")
	fs.BoolVar(&cfg.EmbedCoverArt, "embed-cover-art", cfg.EmbedCoverArt, "embed cover art into acquired tracks if missing")
	fs.DurationVar(&cfg.MonitorInterval, "monitor-interval", cfg.MonitorInterval, "artist monitoring interval")
	fs.IntVar(&cfg.ScanConcurrency, "scan-concurrency", cfg.ScanConcurrency, "scanner ffprobe worker concurrency")
	fs.DurationVar(&cfg.DBStatementTimeout, "db-statement-timeout", cfg.DBStatementTimeout, "PostgreSQL statement_timeout ceiling (0 disables)")
	fs.IntVar(&cfg.MinFreeDiskMB, "min-free-disk-mb", cfg.MinFreeDiskMB, "minimum free disk space in MiB before downloads/staging (0 disables)")
	fs.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "log verbosity (debug, info, warn, error)")
	fs.DurationVar(&cfg.LogDedupeWindow, "log-dedupe-window", cfg.LogDedupeWindow, "deduplication window for repeated WARN/ERROR log lines (0 disables)")
	fs.BoolVar(&cfg.Healthcheck, "healthcheck", false, "probe local /healthz endpoint and exit 0 if healthy, 1 otherwise")
	if err := fs.Parse(args); err != nil {
		return appConfig{}, fmt.Errorf("parse flags: %w", err)
	}
	for _, c := range strings.Split(trustedCIDRsRaw, ",") {
		if t := strings.TrimSpace(c); t != "" {
			cfg.TrustedProxyCIDRs = append(cfg.TrustedProxyCIDRs, t)
		}
	}
	for _, r := range strings.Split(readOnlyRaw, ",") {
		if t := strings.TrimSpace(r); t != "" {
			cfg.ReadOnlyRoots = append(cfg.ReadOnlyRoots, t)
		}
	}
	if cfg.QuarantineDir == "" && cfg.StagingRoot != "" {
		cfg.QuarantineDir = filepath.Join(cfg.StagingRoot, "quarantine")
	}
	if fs.NArg() > 0 {
		cfg.Subcommand = strings.ToLower(strings.TrimSpace(fs.Arg(0)))
	}
	return cfg, nil
}

func parseEnvOverrides(cfg *appConfig, getenv func(string) string) {
	if raw := strings.TrimSpace(getenv("SCAN_CONCURRENCY")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			cfg.ScanConcurrency = n
		}
	}
	if raw := strings.TrimSpace(getenv("LOG_DEDUPE_WINDOW")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			cfg.LogDedupeWindow = d
		}
	}
	if raw := strings.TrimSpace(getenv("MONITOR_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			cfg.MonitorInterval = d
		}
	}
	if raw := strings.TrimSpace(getenv("DB_STATEMENT_TIMEOUT")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			cfg.DBStatementTimeout = d
		}
	}
	if raw := strings.TrimSpace(getenv("MIN_FREE_DISK_MB")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			cfg.MinFreeDiskMB = n
		}
	}
	parseUploadEnvOverrides(cfg, getenv)
}

func parseUploadEnvOverrides(cfg *appConfig, getenv func(string) string) {
	if raw := strings.TrimSpace(getenv("UPLOAD_SESSION_TTL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			cfg.UploadSessionTTL = d
		}
	}
	if raw := strings.TrimSpace(getenv("UPLOAD_MAX_DISK_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
			cfg.UploadMaxDiskBytes = n
		}
	}
	if raw := strings.TrimSpace(getenv("UPLOAD_MAX_EXTRACT_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			cfg.UploadMaxExtractBytes = n
		}
	}
	if raw := strings.TrimSpace(getenv("UPLOAD_MAX_EXTRACT_ENTRIES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			cfg.UploadMaxExtractEntries = n
		}
	}
	if raw := strings.TrimSpace(getenv("UPLOAD_MIN_FREE_MIB")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
			cfg.UploadMinFreeMiB = n
		}
	}
	if raw := strings.TrimSpace(getenv("UPLOAD_PROBE_WORKERS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			cfg.UploadProbeWorkers = n
		}
	}
}

func initStore(ctx context.Context, cfg appConfig, db *sql.DB) (*store.Store, error) {
	if strings.TrimSpace(cfg.MusicRoot) == "" {
		return nil, fmt.Errorf("MUSIC_ROOT or --music-root must be non-empty")
	}
	if db == nil {
		return nil, fmt.Errorf("database handle is required")
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		return nil, fmt.Errorf("database unreachable (postgres): %w", err)
	}
	st := store.New(db)
	if err := st.Migrate(ctx); err != nil {
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	return st, nil
}

type daemonRuntime struct {
	wrk         *worker.Worker
	webBackend  *app.StoreBackend
	webSrv      *web.Server
	queue       worker.JobQueue
	scanRoots   []string
	stagingRoot string
	stopSub     func()
	probeWG     *sync.WaitGroup
}

func run(ctx context.Context, cfg appConfig, db *sql.DB, onReady func(addr string)) error {
	st, err := initStore(ctx, cfg, db)
	if err != nil {
		return err
	}
	rt, err := buildRuntime(ctx, cfg, st)
	if err != nil {
		return err
	}
	defer rt.stopSub()
	return serveRuntime(ctx, cfg, st, rt, onReady)
}

func applySavedRuntimeConfig(ctx context.Context, cfg appConfig, st *store.Store) appConfig {
	if st == nil || !st.HasDB() {
		return cfg
	}
	cfg = applySavedDirConfig(ctx, cfg, st)
	return applySavedDownloaderConfig(ctx, cfg, st)
}

func logStateLoadErr(key string, err error) {
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		log.Printf("WARN load state %q: %v", key, err)
	}
}

func applySavedDirConfig(ctx context.Context, cfg appConfig, st *store.Store) appConfig {
	var savedDirs app.DirectoryConfig
	if ok, err := st.State().GetJSON(ctx, store.StateKeyDirectoryConfig, &savedDirs); !ok {
		logStateLoadErr(store.StateKeyDirectoryConfig, err)
		return cfg
	}
	oldDefaultQuarantine := ""
	if strings.TrimSpace(cfg.StagingRoot) != "" {
		oldDefaultQuarantine = filepath.Join(cfg.StagingRoot, "quarantine")
	}
	if mr := strings.TrimSpace(savedDirs.MusicRoot); mr != "" {
		cfg.MusicRoot = mr
	}
	if sr := strings.TrimSpace(savedDirs.StagingRoot); sr != "" {
		cfg.StagingRoot = sr
		if strings.TrimSpace(cfg.QuarantineDir) == "" || cfg.QuarantineDir == oldDefaultQuarantine {
			cfg.QuarantineDir = filepath.Join(sr, "quarantine")
		}
	}
	cfg.ReadOnlyRoots = append([]string(nil), savedDirs.ReadOnlyRoots...)
	return cfg
}

func applySavedDownloaderConfig(ctx context.Context, cfg appConfig, st *store.Store) appConfig {
	var savedDL app.DownloaderConfig
	if ok, err := st.State().GetJSON(ctx, store.StateKeyDownloaderConfig, &savedDL); !ok {
		logStateLoadErr(store.StateKeyDownloaderConfig, err)
		return cfg
	}
	setIfNonEmpty(&cfg.SlskdURL, savedDL.SlskdURL)
	setIfNonEmpty(&cfg.SlskdAPIKey, savedDL.SlskdAPIKey)
	setIfNonEmpty(&cfg.SlskdDownloadRoot, savedDL.SlskdDownloadRoot)
	setIfNonEmpty(&cfg.SlskdLocalDownloadRoot, savedDL.SlskdLocalDownloadRoot)
	setIfNonEmpty(&cfg.YtdlpBin, savedDL.YtdlpBin)
	setIfNonEmpty(&cfg.YtdlpCookies, savedDL.YtdlpCookies)
	setIfNonEmpty(&cfg.SubsonicURL, savedDL.SubsonicURL)
	setIfNonEmpty(&cfg.SubsonicUser, savedDL.SubsonicUser)
	setIfNonEmpty(&cfg.SubsonicPass, savedDL.SubsonicPass)
	setIfNonEmpty(&cfg.AcoustIDAPIKey, savedDL.AcoustIDAPIKey)
	return cfg
}

func setIfNonEmpty(dst *string, val string) {
	if val != "" {
		*dst = val
	}
}

func buildRuntime(ctx context.Context, cfg appConfig, st *store.Store) (*daemonRuntime, error) {
	cfg = applySavedRuntimeConfig(ctx, cfg, st)
	readOnlyRoots := append([]string(nil), cfg.ReadOnlyRoots...)
	writableRoots := []string{cfg.MusicRoot}
	if cfg.StagingRoot != "" {
		writableRoots = append(writableRoots, cfg.StagingRoot)
	}

	guard := tagger.NewPathGuard(writableRoots, readOnlyRoots)
	tagBackend := worker.NewFFmpegTagBackend()
	tagBackend.SetPathGuard(guard)
	tgr := tagger.New(guard, tagBackend)
	scn := scanner.New(scanner.RootConfig{
		WritableRoots: []string{cfg.MusicRoot},
		ReadOnlyRoots: readOnlyRoots,
	}, tagBackend).WithConcurrency(cfg.ScanConcurrency)

	budget := st.ProviderBudget()
	mbClient := mb.NewClient(mb.WithProviderBudget(budget))
	slskdClient := buildSlskdClient(cfg.SlskdURL, cfg.SlskdAPIKey, cfg.SlskdDownloadRoot, cfg.SlskdLocalDownloadRoot)
	ytdlpClient := ytdlp.NewClient(ytdlp.WithBinary(cfg.YtdlpBin), ytdlp.WithCookiesPath(cfg.YtdlpCookies))
	lyricsProvider := lyrics.NewMultiProvider(lyrics.WithBudget(budget))
	var savedLyrCfg lyrics.Config
	if ok, _ := st.State().GetJSON(ctx, store.StateKeyLyricsConfig, &savedLyrCfg); ok {
		lyricsProvider.SetConfig(savedLyrCfg)
	}
	lyricsSvc := lyrics.NewService(lyricsProvider, guard)

	var subMu sync.Mutex
	var subNotifier *subsonic.DebouncedScanner
	var subInterface worker.SubsonicNotifier
	dcStartup := web.DefaultDownloaderConfig()
	if st.HasDB() {
		if _, err := st.State().GetJSON(ctx, store.StateKeyDownloaderConfig, &dcStartup); err != nil {
			logStateLoadErr(store.StateKeyDownloaderConfig, err)
		}
	}
	dcStartup = app.NormalizeDownloaderConfig(dcStartup)
	subURL := domain.FirstNonEmpty(strings.TrimSpace(dcStartup.SubsonicURL), strings.TrimSpace(cfg.SubsonicURL))
	subUser := domain.FirstNonEmpty(dcStartup.SubsonicUser, cfg.SubsonicUser)
	subPass := domain.FirstNonEmpty(dcStartup.SubsonicPass, cfg.SubsonicPass)
	if dcStartup.IsSourceEnabled("subsonic") && subURL != "" {
		subClient := subsonic.NewClient(subURL, subUser, subPass)
		subNotifier = subsonic.NewDebouncedScanner(ctx, subClient, 10*time.Second, func(err error) {
			if errors.Is(err, subsonic.ErrScanUnsupported) {
				domain.Debugf("subsonic startScan unsupported: %v", err)
				return
			}
			log.Printf("WARN subsonic startScan error: %v", err)
		})
		subInterface = subNotifier
	}
	stopSub := func() {
		subMu.Lock()
		cur := subNotifier
		subMu.Unlock()
		if cur != nil {
			cur.Stop()
		}
	}

	pathRules := tagger.DefaultPathRulesConfig()
	if _, err := st.State().GetJSON(ctx, "path_rules", &pathRules); err != nil {
		logStateLoadErr("path_rules", err)
	}
	queue := worker.NewPostgresQueue(st)
	hygDefaults := worker.DefaultHygieneConfig()
	hygDefaults.FetchCoverArt = cfg.FetchCoverArt
	hygDefaults.EmbedCoverArt = cfg.EmbedCoverArt

	minFreeBytes := int64(-1)
	if cfg.MinFreeDiskMB > 0 {
		minFreeBytes = int64(cfg.MinFreeDiskMB) << 20
	}
	wrk := worker.NewWorker(
		worker.Config{
			MusicRoot:        cfg.MusicRoot,
			StagingRoot:      cfg.StagingRoot,
			QuarantineDir:    cfg.QuarantineDir,
			ReadOnlyRoots:    readOnlyRoots,
			PathRules:        pathRules,
			HygieneDefaults:  &hygDefaults,
			AcoustIDAPIKey:   cfg.AcoustIDAPIKey,
			MinFreeDiskBytes: minFreeBytes,
		},
		st, queue, worker.NewMBAdapter(mbClient, "", ""), slskdClient, ytdlpClient, tgr, guard, scn, lyricsSvc, subInterface,
	)
	wrk.SetValidator(worker.NewQuarantineValidator())
	healthReg := domain.NewServiceHealthRegistry()
	wrk.SetHealthRegistry(healthReg)
	sleepCfg := worker.DefaultSleepConfig()
	if _, err := st.State().GetJSON(ctx, store.StateKeySleepConfig, &sleepCfg); err != nil {
		logStateLoadErr(store.StateKeySleepConfig, err)
	}
	sched := worker.NewUsageScheduler(sleepCfg, time.Now())
	wrk.SetScheduler(sched)
	queue.SetOnEnqueue(wrk.Wake)
	webBackend := app.NewStoreBackend(ctx, st, queue, scn, guard)
	webBackend.SetSlskdClient(slskdClient)
	if cfg.SettingsEncryptionKey != "" {
		if mk, mkErr := store.ParseMasterKey(cfg.SettingsEncryptionKey); mkErr == nil && len(mk) == 32 {
			webBackend.SetSecretKey(mk)
			wrk.SetSecretKey(mk)
		}
	}
	wireWorkerHooks(wrk, webBackend)
	webBackend.SetScheduler(sched)
	webBackend.SetSubsonicNotifier(subInterface)
	var probeWG sync.WaitGroup
	webBackend.SetOnDownloaderChange(makeDownloaderChangeHook(ctx, &probeWG, &subMu, &subNotifier, wrk, webBackend))
	webBackend.SetOnDirectoryChange(func(dc app.DirectoryConfig) {
		wrk.SetDirectoryConfig(dc.MusicRoot, dc.StagingRoot, dc.ReadOnlyRoots)
	})
	webBackend.SetOnCancelWanted(func(id int64) {
		wrk.CancelWanted(ctx, id)
	})
	configureWebBackend(webBackend, cfg, readOnlyRoots, mbClient, tagBackend, budget, healthReg)

	webSrv, err := buildWebServer(ctx, cfg, webBackend, guard)
	if err != nil {
		stopSub()
		return nil, err
	}
	return &daemonRuntime{
		wrk:         wrk,
		webBackend:  webBackend,
		webSrv:      webSrv,
		queue:       queue,
		scanRoots:   append([]string{cfg.MusicRoot}, readOnlyRoots...),
		stagingRoot: cfg.StagingRoot,
		stopSub:     stopSub,
		probeWG:     &probeWG,
	}, nil
}

func wireWorkerHooks(wrk *worker.Worker, webBackend *app.StoreBackend) {
	wrk.SetUpgradePassFn(func(ctx context.Context) error { _, err := webBackend.QueueQualityUpgrades(ctx); return err })
	wrk.SetManualAlbumMatchFn(webBackend.MatchAlbumPathsToRelease)
	wrk.SetLibraryOrganizeFn(webBackend.RunOrganizeJob)
	wrk.SetReplayGainPassFn(webBackend.RunReplayGainPass)
	wrk.SetImportListSyncFn(webBackend.RunImportListSync)
	wrk.SetUploadHandlers(
		webBackend.RunUploadExtractJob,
		webBackend.RunUploadImportJob,
		webBackend.RunUploadMatchJob,
	)
}

func makeDownloaderChangeHook(ctx context.Context, probeWG *sync.WaitGroup, subMu *sync.Mutex, subNotifier **subsonic.DebouncedScanner, wrk *worker.Worker, webBackend *app.StoreBackend) func(app.DownloaderConfig) {
	return func(dc app.DownloaderConfig) {
		dc = app.NormalizeDownloaderConfig(dc)
		var newSlskd *slskd.Client
		var newSlskdIface worker.SlskdClient
		if dc.IsSourceEnabled("slskd") {
			newSlskd = buildSlskdClient(dc.SlskdURL, dc.SlskdAPIKey, dc.SlskdDownloadRoot, domain.FirstNonEmpty(dc.SlskdLocalDownloadRoot, dc.SlskdDownloadRoot))
			if newSlskd != nil {
				newSlskdIface = newSlskd
			}
		}
		var newYtdlp *ytdlp.Client
		if dc.IsSourceEnabled("ytdlp") {
			newYtdlp = ytdlp.NewClient(ytdlp.WithBinary(dc.YtdlpBin), ytdlp.WithCookiesPath(dc.YtdlpCookies))
		}
		var newScanner *subsonic.DebouncedScanner
		var newSub worker.SubsonicNotifier
		if dc.IsSourceEnabled("subsonic") && strings.TrimSpace(dc.SubsonicURL) != "" {
			sc := subsonic.NewClient(dc.SubsonicURL, dc.SubsonicUser, dc.SubsonicPass)
			newScanner = subsonic.NewDebouncedScanner(ctx, sc, 10*time.Second, func(err error) {
				if errors.Is(err, subsonic.ErrScanUnsupported) {
					domain.Debugf("subsonic startScan unsupported: %v", err)
					return
				}
				log.Printf("WARN subsonic startScan error: %v", err)
			})
			newSub = newScanner
		}
		subMu.Lock()
		oldScanner := *subNotifier
		*subNotifier = newScanner
		subMu.Unlock()
		if oldScanner != nil {
			oldScanner.Stop()
		}
		wrk.SetDownloaders(newSlskdIface, newYtdlp, newSub)
		webBackend.SetSlskdClient(newSlskd)
		webBackend.SetSubsonicNotifier(newSub)
		if probeWG != nil {
			probeWG.Add(1)
			domain.GoSafe("probe services after downloader change", func() {
				defer probeWG.Done()
				wrk.ProbeServicesNow(ctx)
			})
		} else {
			domain.GoSafe("probe services after downloader change", func() { wrk.ProbeServicesNow(ctx) })
		}
		log.Printf("updated live downloader clients (slskd=%t subsonic=%t)", newSlskd != nil, newSub != nil)
	}
}

func buildSlskdClient(rawURL, apiKey, dlRoot, localRoot string) *slskd.Client {
	if strings.TrimSpace(rawURL) == "" {
		return nil
	}
	return slskd.NewClient(rawURL, slskd.WithAPIKey(apiKey), slskd.WithDownloadRoots(dlRoot, localRoot))
}

func configureWebBackend(wb *app.StoreBackend, cfg appConfig, readOnlyRoots []string, mbClient *mb.Client, tb tagger.TagBackend, budget *store.ProviderBudget, healthReg *domain.ServiceHealthRegistry) {
	wb.SetCatalogFetcher(mbClient)
	wb.SetTagBackend(tb)
	wb.SetProviderBudget(budget)
	wb.SetDownloaderConfig(app.DownloaderConfig{
		SlskdURL: cfg.SlskdURL, SlskdAPIKey: cfg.SlskdAPIKey,
		SlskdDownloadRoot: cfg.SlskdDownloadRoot, SlskdLocalDownloadRoot: cfg.SlskdLocalDownloadRoot,
		YtdlpBin: cfg.YtdlpBin, YtdlpCookies: cfg.YtdlpCookies,
		SubsonicURL: cfg.SubsonicURL, SubsonicUser: cfg.SubsonicUser, SubsonicPass: cfg.SubsonicPass,
		AcoustIDAPIKey: cfg.AcoustIDAPIKey,
	})
	coverCfg := coverart.DefaultConfig()
	coverCfg.FanartTVAPIKey = cfg.FanartTVAPIKey
	coverCfg.DeezerARL = cfg.DeezerARL
	wb.SetHealthRegistry(healthReg)
	wb.SetCoverArtConfig(coverCfg)
	wb.SetDirectoryConfig(app.DirectoryConfig{
		MusicRoot: cfg.MusicRoot, StagingRoot: cfg.StagingRoot, ReadOnlyRoots: readOnlyRoots,
	})
	if cfg.UploadSessionTTL > 0 {
		app.UploadSessionTTL = cfg.UploadSessionTTL
	}
	wb.SetUploadMaxDiskBytes(cfg.UploadMaxDiskBytes)
	wb.SetUploadPipelineConfig(app.UploadPipelineConfig{
		MaxExtractBytes:   cfg.UploadMaxExtractBytes,
		MaxExtractEntries: cfg.UploadMaxExtractEntries,
		MinFreeMiB:        cfg.UploadMinFreeMiB,
		ProbeWorkers:      cfg.UploadProbeWorkers,
	})
}

func buildWebServer(_ context.Context, cfg appConfig, wb *app.StoreBackend, guard *tagger.PathGuard) (*web.Server, error) {
	webSrv, err := web.NewServer(wb, guard)
	if err != nil {
		return nil, fmt.Errorf("init web server: %w", err)
	}
	webSrv.EnableSetupPrompt()
	if len(cfg.TrustedProxyCIDRs) > 0 {
		webSrv.SetTrustedProxyCIDRs(cfg.TrustedProxyCIDRs)
	}
	webSrv.SetPrometheusMetrics(cfg.PrometheusMetrics)
	v, c := resolveBuildMeta()
	webSrv.SetBuildInfo(v, c)
	return webSrv, nil
}

func serveRuntime(ctx context.Context, cfg appConfig, st *store.Store, rt *daemonRuntime, onReady func(addr string)) error {
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	ln, err := (&net.ListenConfig{}).Listen(runCtx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.HTTPAddr, err)
	}
	if onReady != nil {
		onReady(ln.Addr().String())
	}
	prots := new(http.Protocols)
	prots.SetHTTP1(true)
	prots.SetUnencryptedHTTP2(true)
	httpSrv := &http.Server{
		Handler:           rt.webSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       150 * time.Second,
		MaxHeaderBytes:    1 << 20,
		Protocols:         prots,
	}
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				domain.RecoverPanic("http server", r)
				errCh <- fmt.Errorf("http server panic: %v", r)
			}
		}()
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("http server: %w", err)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				domain.RecoverPanic("worker loop", r)
				errCh <- fmt.Errorf("worker loop panic: %v", r)
			}
		}()
		if err := rt.wrk.Start(runCtx); err != nil && !errors.Is(err, context.Canceled) {
			errCh <- fmt.Errorf("worker loop: %w", err)
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		domain.RunSafe("initial scan", func() { maybeEnqueueInitialScan(runCtx, st, rt.queue, rt.scanRoots) })
	}()
	watcher := scanner.NewWatcher(scanner.WatcherConfig{
		Roots: rt.scanRoots, IgnoreDirs: []string{domain.FirstNonEmpty(rt.stagingRoot, cfg.StagingRoot)},
	}, func(wctx context.Context) {
		if _, err := rt.queue.EnqueueIdempotent(wctx, worker.JobKindLibraryScan, map[string]any{"source": "fsnotify"}, "source", "fsnotify", time.Now().UTC()); err != nil {
			log.Printf("WARN fsnotify enqueue library_scan: %v", err)
		}
	})
	rt.wrk.SetOnHygieneWrite(func() {
		watcher.SuppressFor(5 * time.Second)
	})
	if rt.webBackend != nil {
		rt.webBackend.SetOnMutationWrite(func() {
			watcher.SuppressFor(5 * time.Second)
		})
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		domain.RunSafe("fsnotify watcher", func() {
			if wErr := watcher.Run(runCtx); wErr != nil && !errors.Is(wErr, context.Canceled) {
				log.Printf("WARN fsnotify watcher exited: %v", wErr)
			}
		})
	}()
	if cfg.MonitorInterval > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			domain.RunSafe("monitor ticker", func() {
				runMonitorTicker(runCtx, cfg.MonitorInterval, st, rt.queue, rt.wrk.AllowScheduledMonitor)
			})
		}()
	}
	if rt.webBackend != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			domain.RunSafe("upload cleanup ticker", func() {
				runUploadCleanupTicker(runCtx, app.UploadCleanupInterval, rt.webBackend)
			})
		}()
	}
	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errCh:
	}
	if rt.webSrv != nil {
		rt.webSrv.CancelStreams()
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("WARN http server shutdown: %v", err)
	}
	if rt.webSrv != nil {
		if err := rt.webSrv.Shutdown(shutdownCtx); err != nil {
			log.Printf("WARN web server shutdown: %v", err)
		}
	} else if rt.webBackend != nil {
		if err := rt.webBackend.Shutdown(shutdownCtx); err != nil {
			log.Printf("WARN web backend shutdown: %v", err)
		}
	}
	rt.stopSub()
	if st != nil {
		st.StopSummaryScheduler()
	}
	cancelRun()
	wg.Wait()
	if rt.probeWG != nil {
		rt.probeWG.Wait()
	}
	return runErr
}

func runUploadCleanupTicker(ctx context.Context, interval time.Duration, wb *app.StoreBackend) {
	if wb == nil || interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if removed := wb.CleanupExpiredUploadSessions(ctx); removed > 0 {
				log.Printf("upload cleanup ticker removed %d expired session(s)", removed)
			}
		}
	}
}

func runMonitorTicker(ctx context.Context, interval time.Duration, st *store.Store, queue worker.JobQueue, allowRun func(time.Time) bool) {
	enqueueDueMonitoredArtists(ctx, st, queue, allowRun, time.Now().UTC())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			enqueueDueMonitoredArtists(ctx, st, queue, allowRun, now.UTC())
		}
	}
}

func enqueueDueMonitoredArtists(ctx context.Context, st *store.Store, queue worker.JobQueue, allowRun func(time.Time) bool, now time.Time) {
	if st == nil || queue == nil {
		return
	}
	if allowRun != nil && !allowRun(now) {
		return
	}
	artists, err := st.Artists().ListMonitoredArtists(ctx)
	if err != nil {
		log.Printf("WARN monitor ticker: list monitored artists: %v", err)
		return
	}
	dueIdx := 0
	for _, a := range artists {
		if a.LastCheckedAt != nil {
			cadence := worker.ArtistCheckCadence(a.LastReleaseDate, now)
			if a.LastCheckedAt.Add(cadence).After(now) {
				continue
			}
		}
		runAt := now.Add(time.Duration(dueIdx) * 15 * time.Second)
		dueIdx++
		if _, err := queue.EnqueueIdempotent(ctx, worker.JobKindArtistMonitor, worker.ArtistMonitorPayload{
			ArtistMBID: a.MBID,
			ArtistName: a.Name,
		}, "artist_mbid", a.MBID, runAt); err != nil {
			log.Printf("WARN monitor ticker: enqueue artist %s: %v", a.MBID, err)
		}
	}
}

func runSubcommand(ctx context.Context, subcmd string, cfg appConfig, db *sql.DB, out io.Writer) error {
	st, err := initStore(ctx, cfg, db)
	if err != nil {
		return err
	}
	readOnlyRoots := append([]string(nil), cfg.ReadOnlyRoots...)
	writableRoots := []string{cfg.MusicRoot}
	if cfg.StagingRoot != "" {
		writableRoots = append(writableRoots, cfg.StagingRoot)
	}
	guard := tagger.NewPathGuard(writableRoots, readOnlyRoots)
	tagBackend := worker.NewFFmpegTagBackend()
	tagBackend.SetPathGuard(guard)
	scn := scanner.New(scanner.RootConfig{
		WritableRoots: []string{cfg.MusicRoot},
		ReadOnlyRoots: readOnlyRoots,
	}, tagBackend).WithConcurrency(cfg.ScanConcurrency)
	queue := worker.NewPostgresQueue(st)
	backend := app.NewStoreBackend(ctx, st, queue, scn, guard)
	if cfg.SettingsEncryptionKey != "" {
		if mk, mkErr := store.ParseMasterKey(cfg.SettingsEncryptionKey); mkErr == nil && len(mk) == 32 {
			backend.SetSecretKey(mk)
		}
	}
	backend.SetTagBackend(tagBackend)

	switch subcmd {
	case "status":
		footer := backend.FooterStatus(ctx)
		stats, err := backend.GetStats(ctx, "")
		if err != nil {
			return err
		}
		if err := json.NewEncoder(out).Encode(map[string]any{
			"queue_paused": footer.QueuePaused,
			"pending_jobs": footer.PendingJobs,
			"storage":      footer.StorageLabel,
			"stats":        stats.Stats,
		}); err != nil {
			return fmt.Errorf("encode status: %w", err)
		}
		return nil
	case "backup":
		snap, err := backend.ExportBackup(ctx)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(snap); err != nil {
			return fmt.Errorf("encode backup: %w", err)
		}
		return nil
	case "scan":
		if _, err := queue.EnqueueIdempotent(ctx, worker.JobKindLibraryScan, map[string]string{"trigger": "cli"}, "scope", "full", time.Now().UTC()); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(out, "library_scan enqueued"); err != nil {
			return fmt.Errorf("write scan output: %w", err)
		}
		return nil
	case "organize":
		moved, err := backend.ExecuteOrganize(ctx)
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintf(out, "organized %d file(s)\n", moved); err != nil {
			return fmt.Errorf("write organize output: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("unknown subcommand %q (supported: scan, organize, backup, status)", subcmd)
	}
}

var (
	version   = "dev"
	gitCommit = "unknown"
)

func resolveBuildMeta() (string, string) {
	v, c := version, gitCommit
	if info, ok := debug.ReadBuildInfo(); ok {
		if v == "dev" && info.Main.Version != "" && info.Main.Version != "(devel)" {
			v = info.Main.Version
		}
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && c == "unknown" && s.Value != "" {
				if len(s.Value) > 12 {
					c = s.Value[:12]
				} else {
					c = s.Value
				}
			}
		}
	}
	return v, c
}

func setupProcessLogging(cfg appConfig) func() {
	stderrLvl := domain.ParseLogLevel(cfg.LogLevel)
	// Keep DEBUG recording always-on in the rotating log & ring buffer.
	domain.SetLogLevel("debug")
	writers := []io.Writer{
		app.NewLevelFilteredWriterFor(os.Stderr, stderrLvl),
		web.DefaultLogBuffer(),
	}
	var rot *app.RotatingFileWriter
	if strings.TrimSpace(cfg.StagingRoot) != "" {
		if rw, err := app.NewRotatingFileWriter(filepath.Join(cfg.StagingRoot, "logs"), 5<<20, 2); err == nil {
			rot = rw
			writers = append(writers, rw)
		}
	}
	deduper := app.NewDeduplicatingWriter(io.MultiWriter(writers...), cfg.LogDedupeWindow)
	log.SetOutput(deduper)
	v, c := resolveBuildMeta()
	httpclient.SetUserAgentVersion(v)
	log.Printf("[STARTUP] version=%s git_commit=%s pid=%d log_level=%s", v, c, os.Getpid(), stderrLvl.String())
	return func() {
		deduper.Flush()
		log.Printf("[SHUTDOWN] pid=%d", os.Getpid())
		if rot != nil {
			_ = rot.Close()
		}
	}
}

func main() {
	log.SetOutput(io.MultiWriter(app.NewLevelFilteredWriter(os.Stderr), web.DefaultLogBuffer()))
	cfg, err := loadConfig(os.Args[1:], os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		log.Fatalf("config: %v", err)
	}
	if cfg.Healthcheck {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := runHealthcheck(ctx, cfg.HTTPAddr)
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if cfg.DatabaseURL == "" {
		log.Fatal("DATABASE_URL or --database-url is required")
	}
	cleanupLog := setupProcessLogging(cfg)
	var exitErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("ERROR [PANIC] pid=%d err=%v\n%s", os.Getpid(), r, debug.Stack())
				exitErr = fmt.Errorf("panic: %v", r)
			}
			cleanupLog()
		}()
		exitErr = execute(cfg)
	}()
	if exitErr != nil {
		log.Fatal(exitErr)
	}
}

func execute(cfg appConfig) error {
	dsn := store.WithDSNStatementTimeout(cfg.DatabaseURL, cfg.DBStatementTimeout)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer func() {
		if cErr := db.Close(); cErr != nil {
			log.Printf("WARN db close: %v", cErr)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.Subcommand != "" {
		if err := runSubcommand(ctx, cfg.Subcommand, cfg, db, os.Stdout); err != nil {
			return fmt.Errorf("subcommand %s: %w", cfg.Subcommand, err)
		}
		return nil
	}

	if err := run(ctx, cfg, db, func(addr string) {
		log.Printf("music-daemon listening on %s", addr)
	}); err != nil {
		return fmt.Errorf("music-daemon exited: %w", err)
	}
	return nil
}

func maybeEnqueueInitialScan(ctx context.Context, st *store.Store, queue worker.JobQueue, roots []string) {
	if !st.HasDB() || queue == nil {
		return
	}
	if count, err := st.Tracks().CountTracks(ctx); err != nil || count > 0 {
		return
	}
	if !rootsContainAudio(ctx, roots) {
		return
	}
	_, _ = queue.EnqueueIdempotent(ctx, worker.JobKindLibraryScan, map[string]string{"trigger": "startup_empty_db"}, "trigger", "startup_empty_db", time.Now().UTC())
}

func rootsContainAudio(ctx context.Context, roots []string) bool {
	found := false
	errFound := errors.New("audio found")
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr == nil && !d.IsDir() && matcher.IsAudioFile(p) {
				found = true
				return errFound
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}

func healthcheckURL(httpAddr string) string {
	addr := strings.TrimSpace(httpAddr)
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		if strings.HasPrefix(addr, ":") {
			return "http://127.0.0.1" + addr + "/healthz"
		}
		return "http://" + addr + "/healthz"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

func runHealthcheck(ctx context.Context, httpAddr string) error {
	target := healthcheckURL(httpAddr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("build healthcheck request: %w", err)
	}
	client := httpclient.NewClient(4 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("healthcheck request %s: %w", target, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s returned HTTP %d", target, resp.StatusCode)
	}
	return nil
}
