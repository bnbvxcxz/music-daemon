package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
	"golang.org/x/sync/singleflight"
)

const (
	remoteFetchTimeout  = 30 * time.Second
	remoteCacheTTL      = 24 * time.Hour
	releaseCacheTTL     = 7 * 24 * time.Hour
	remoteCacheCapacity = 64
	duplicateCacheTTL   = 2 * time.Minute
)

// StoreBackend implements Backend against PostgreSQL, worker.JobQueue, scanner.Scanner,
// tagger.PathGuard, and bounded TTL caches for non-blocking UI renders.
type StoreBackend struct {
	st         *store.Store
	queue      worker.JobQueue
	scanner    *scanner.Scanner
	guard      *tagger.PathGuard
	tagBackend tagger.TagBackend
	catalog    CatalogFetcher

	mu                sync.RWMutex
	searchCache       *mb.Cache[string, SearchView]
	searchState       map[string]SearchView
	artistCache       *mb.Cache[string, ArtistDetailView]
	artistState       map[string]ArtistDetailView
	labelState        map[string]LabelView
	labelSF           singleflight.Group
	budget            *store.ProviderBudget
	pathRules         tagger.PathRulesConfig
	defaultRule       MonitoringRule
	defaultRuleLoaded bool
	artistRules       map[string]MonitoringRule
	artistAssignments map[string]domain.ArtistRuleAssignment
	audit             *worker.AuditStore
	scheduler         *worker.UsageScheduler
	hygiene           worker.HygieneConfig
	releasePrefs      worker.ReleasePreferences
	quarantineDir     string
	loadingAt         map[string]time.Time

	dupMu          sync.RWMutex
	dupCached      []scanner.DuplicateGroup
	dupCrossCached []scanner.DuplicateGroup
	dupCachedAt    time.Time
	dupHasCached   bool
	dupRunning     bool
	dupLastErr     string

	scanMu      sync.RWMutex
	scanRunning bool
	lastScanAt  time.Time
	lastScanErr string

	organizeMu sync.Mutex

	matchMu    sync.Mutex
	matchCache map[string]cachedMatchSearch

	relSyncMu        sync.Mutex
	relSyncRunning   map[string]bool
	relSyncChecked   map[string]time.Time
	relCache         map[string]cachedReleaseMeta
	coverMu          sync.Mutex
	caaCooldownUntil time.Time
	coverCache       map[string]cachedCover
	coverSF          singleflight.Group
	coverRegistry    *coverart.Registry
	coverClient      *http.Client
	coverSem         chan struct{}
	coverBaseURL     string

	downloaderCfg      DownloaderConfig
	directoryCfg       DirectoryConfig
	coverArtCfg        coverart.Config
	secretKey          []byte
	health             *domain.ServiceHealthRegistry
	onDownloaderChange func(DownloaderConfig)
	onDirectoryChange  func(DirectoryConfig)
	onCancelWanted     func(int64)
	subsonicNotifier   worker.SubsonicNotifier
	onMutationWrite    func()
	acoustIDBaseURL    string

	binDiagMu       sync.Mutex
	binDiagCached   []BinaryVersionInfo
	binDiagYtdlp    string
	binDiagCachedAt time.Time

	sidecarMu             sync.RWMutex
	sidecarCache          map[string]sidecarCacheEntry
	missingCoversTotal    int
	missingCoversTotalAt  time.Time
	missingCoversHasTotal bool

	belowCutoffMu       sync.Mutex
	belowCutoffCached   int
	belowCutoffCachedAt time.Time

	libCacheMu sync.RWMutex
	libCache   *librarySnapshot

	homeCacheMu        sync.Mutex
	footerCached       FooterStatus
	footerCachedAt     time.Time
	footerCachedSeq    uint64
	footerSlskdEnabled bool
	statsCached        StatsView
	statsCachedAt      time.Time
	statsCachedSeq     uint64
	smartCountsCached  map[string]int
	healthCountsCached healthTabCounts
	healthCountsAt     time.Time
	healthCountsSeq    uint64
	healthSF           singleflight.Group

	settingsMu       sync.Mutex
	settingsCached   SettingsView
	settingsCachedAt time.Time
	settingsValid    bool
	coverArtCached   coverart.Config
	coverArtValid    bool
	dlCfgCached      DownloaderConfig
	dlCfgValid       bool
	dirCfgCached     DirectoryConfig
	dirCfgValid      bool

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
}

type sidecarCacheEntry struct {
	hasCover  bool
	checkedAt time.Time
}

type healthTabCounts struct {
	corrupt       int
	missingTags   int
	missingMBIDs  int
	missingCovers int
}

type cachedMatchSearch struct {
	releases   []domain.Release
	recordings []mb.RecordingSearchHit
	cachedAt   time.Time
}

// NewStoreBackend initializes a StoreBackend bound to ctx for background lifecycle.
func NewStoreBackend(ctx context.Context, st *store.Store, queue worker.JobQueue, scn *scanner.Scanner, guard *tagger.PathGuard) *StoreBackend {
	bgCtx, bgCancel := context.WithCancel(ctx)
	b := &StoreBackend{
		st:                st,
		queue:             queue,
		scanner:           scn,
		guard:             guard,
		bgCtx:             bgCtx,
		bgCancel:          bgCancel,
		searchCache:       mb.NewCache[string, SearchView](remoteCacheTTL, remoteCacheCapacity, time.Now),
		searchState:       make(map[string]SearchView),
		artistCache:       mb.NewCache[string, ArtistDetailView](remoteCacheTTL, remoteCacheCapacity, time.Now),
		artistState:       make(map[string]ArtistDetailView),
		labelState:        make(map[string]LabelView),
		pathRules:         tagger.DefaultPathRulesConfig(),
		defaultRule:       DefaultMonitoringRule(),
		artistRules:       make(map[string]MonitoringRule),
		artistAssignments: make(map[string]domain.ArtistRuleAssignment),
		audit:             worker.NewAuditStore(st),
		scheduler:         worker.NewUsageScheduler(worker.DefaultSleepConfig(), time.Now()),
		hygiene:           worker.DefaultHygieneConfig(),
		releasePrefs:      worker.ReleasePreferences{PreferredCountries: []string{"US", "GB", "JP"}, PreferredMedia: []string{"Digital Media", "CD"}},
		loadingAt:         make(map[string]time.Time),
	}
	b.applySavedDirectoryConfig(ctx)
	return b
}

func (b *StoreBackend) bgCtxOr(ctx context.Context) context.Context {
	if b != nil && b.bgCtx != nil {
		return b.bgCtx
	}
	if ctx != nil {
		return context.WithoutCancel(ctx)
	}
	return context.Background()
}

func (b *StoreBackend) goTracked(ctx context.Context, fn func(ctx context.Context)) {
	if b == nil || fn == nil {
		return
	}
	base := b.bgCtxOr(ctx)
	b.bgWG.Add(1)
	go func() {
		defer b.bgWG.Done()
		domain.RunSafe("background task", func() { fn(base) })
	}()
}

// Shutdown cancels background StoreBackend tasks and waits for them to exit before ctx expires.
func (b *StoreBackend) Shutdown(ctx context.Context) error {
	if b == nil {
		return nil
	}
	if b.bgCancel != nil {
		b.bgCancel()
	}
	done := make(chan struct{})
	go func() {
		b.bgWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// InvalidateCatalogCaches clears cached release/search entries after library mutations.
func (b *StoreBackend) InvalidateCatalogCaches(releaseMBIDs ...string) {
	if b == nil {
		return
	}
	b.relSyncMu.Lock()
	if b.relCache != nil {
		if len(releaseMBIDs) == 0 {
			clear(b.relCache)
		} else {
			for _, id := range releaseMBIDs {
				if norm := domain.NormalizeMBID(id); norm != "" {
					delete(b.relCache, norm)
				}
			}
		}
	}
	b.relSyncMu.Unlock()

	b.mu.Lock()
	clear(b.searchState)
	if b.searchCache != nil {
		b.searchCache.Clear()
	}
	b.mu.Unlock()
	b.InvalidateLibraryCache()
}

// InvalidateLibraryCache clears the cached library track/aggregation snapshot.
func (b *StoreBackend) InvalidateLibraryCache() {
	if b == nil {
		return
	}
	b.libCacheMu.Lock()
	b.libCache = nil
	b.libCacheMu.Unlock()
}

func (b *StoreBackend) applySavedDirectoryConfig(ctx context.Context) {
	if !b.st.HasDB() {
		return
	}
	var savedDirs DirectoryConfig
	if ok, _ := b.getStateJSON(ctx, "directory_config", &savedDirs); !ok {
		return
	}
	var writable []string
	if mr := strings.TrimSpace(savedDirs.MusicRoot); mr != "" {
		writable = append(writable, mr)
	}
	if sr := strings.TrimSpace(savedDirs.StagingRoot); sr != "" {
		writable = append(writable, sr)
	}
	if len(writable) == 0 && len(savedDirs.ReadOnlyRoots) == 0 {
		return
	}
	b.mu.Lock()
	b.directoryCfg = savedDirs
	b.mu.Unlock()
	if b.guard != nil {
		if len(writable) == 0 {
			writable, _ = b.guard.Roots()
		}
		b.guard.SetRoots(writable, savedDirs.ReadOnlyRoots)
	}
	if b.scanner != nil && strings.TrimSpace(savedDirs.MusicRoot) != "" {
		b.scanner.SetRoots(scanner.RootConfig{
			WritableRoots: []string{strings.TrimSpace(savedDirs.MusicRoot)},
			ReadOnlyRoots: savedDirs.ReadOnlyRoots,
		})
	}
}

// SetCatalogFetcher implements SetCatalogFetcher.
func (b *StoreBackend) SetCatalogFetcher(f CatalogFetcher) {
	b.mu.Lock()
	b.catalog = f
	b.mu.Unlock()
}

// SetHealthRegistry implements SetHealthRegistry.
func (b *StoreBackend) SetHealthRegistry(reg *domain.ServiceHealthRegistry) {
	b.mu.Lock()
	b.health = reg
	b.mu.Unlock()
}

// SetCoverArtConfig implements SetCoverArtConfig.
func (b *StoreBackend) SetCoverArtConfig(cfg coverart.Config) {
	b.mu.Lock()
	b.coverArtCfg = coverart.NormalizeConfig(cfg)
	b.mu.Unlock()
	b.invalidateSettingsCache()
}

func (b *StoreBackend) invalidateSettingsCache() {
	b.settingsMu.Lock()
	b.settingsValid = false
	b.coverArtValid = false
	b.dlCfgValid = false
	b.dirCfgValid = false
	b.settingsMu.Unlock()
	b.homeCacheMu.Lock()
	b.footerCachedAt = time.Time{}
	b.homeCacheMu.Unlock()
}

// SetTagBackend implements SetTagBackend.
func (b *StoreBackend) SetTagBackend(tb tagger.TagBackend) {
	b.mu.Lock()
	b.tagBackend = tb
	b.mu.Unlock()
}

// SetProviderBudget implements SetProviderBudget.
func (b *StoreBackend) SetProviderBudget(pb *store.ProviderBudget) {
	b.mu.Lock()
	b.budget = pb
	b.mu.Unlock()
	b.coverMu.Lock()
	if b.coverRegistry != nil {
		b.coverRegistry.SetProviderBudget(pb)
	}
	b.coverMu.Unlock()
}

// SetSubsonicNotifier implements SetSubsonicNotifier.
func (b *StoreBackend) SetSubsonicNotifier(n worker.SubsonicNotifier) {
	b.mu.Lock()
	b.subsonicNotifier = n
	b.mu.Unlock()
}

// SetOnMutationWrite registers a callback invoked on disk-mutating user actions.
func (b *StoreBackend) SetOnMutationWrite(fn func()) {
	b.mu.Lock()
	b.onMutationWrite = fn
	b.mu.Unlock()
}

func (b *StoreBackend) notifyMutationWrite() {
	b.mu.RLock()
	fn := b.onMutationWrite
	b.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (b *StoreBackend) triggerSubsonicScan(ctx context.Context) {
	b.notifyMutationWrite()
	dc := b.loadDownloaderConfig(ctx)
	if !dc.IsSourceEnabled("subsonic") {
		return
	}
	b.mu.RLock()
	n := b.subsonicNotifier
	b.mu.RUnlock()
	if n == nil {
		if strings.TrimSpace(dc.SubsonicURL) == "" {
			return
		}
		sc := subsonic.NewClient(dc.SubsonicURL, dc.SubsonicUser, dc.SubsonicPass)
		dn := subsonic.NewDebouncedScanner(b.bgCtxOr(ctx), sc, 10*time.Second, func(err error) {
			domain.Debugf("subsonic startScan error: %v", err)
		})
		b.mu.Lock()
		if b.subsonicNotifier == nil {
			b.subsonicNotifier = dn
			n = dn
		} else {
			dn.Stop()
			n = b.subsonicNotifier
		}
		b.mu.Unlock()
	}
	if n != nil {
		n.TriggerScan()
	}
}

// TriggerSubsonicScan implements TriggerSubsonicScan.
func (b *StoreBackend) TriggerSubsonicScan(ctx context.Context) (subsonic.ScanStatus, error) {
	dc := b.loadDownloaderConfig(ctx)
	if strings.TrimSpace(dc.SubsonicURL) == "" {
		return subsonic.ScanStatus{}, fmt.Errorf("OpenSubsonic URL is not configured")
	}
	c := subsonic.NewClient(dc.SubsonicURL, dc.SubsonicUser, dc.SubsonicPass)
	return c.StartScan(ctx)
}

// GetSubsonicStatus implements GetSubsonicStatus.
func (b *StoreBackend) GetSubsonicStatus(ctx context.Context) (subsonic.ScanStatus, error) {
	dc := b.loadDownloaderConfig(ctx)
	if strings.TrimSpace(dc.SubsonicURL) == "" {
		return subsonic.ScanStatus{}, fmt.Errorf("OpenSubsonic URL is not configured")
	}
	c := subsonic.NewClient(dc.SubsonicURL, dc.SubsonicUser, dc.SubsonicPass)
	return c.GetScanStatus(ctx)
}

func (b *StoreBackend) getStateJSON(ctx context.Context, key string, dst any) (bool, error) {
	if !b.st.HasDB() {
		return false, nil
	}
	return b.st.State().GetJSON(ctx, key, dst)
}

func (b *StoreBackend) getStatesMap(ctx context.Context, keys []string) map[string]string {
	if b.st == nil || !b.st.HasDB() || len(keys) == 0 {
		return nil
	}
	m, err := b.st.State().GetMany(ctx, keys)
	if err != nil {
		return nil
	}
	return m
}

func (b *StoreBackend) setStateJSON(ctx context.Context, key string, val any) error {
	return stateSet(ctx, b, key, val)
}

func (b *StoreBackend) getCachedStateJSON(ctx context.Context, key string, maxAge time.Duration, dst any) (bool, error) {
	if !b.st.HasDB() {
		return false, nil
	}
	return b.st.State().GetCachedJSON(ctx, key, maxAge, dst)
}

func (b *StoreBackend) ensureReleaseRow(ctx context.Context, releaseMBID, releaseGroupMBID, title, artistCredit string) {
	if !b.st.HasDB() || !domain.IsValidMBID(releaseMBID) {
		return
	}
	_ = b.st.Artists().EnsureRelease(ctx, releaseMBID, releaseGroupMBID, title, artistCredit)
}

// SetQuarantineDir implements SetQuarantineDir.
func (b *StoreBackend) SetQuarantineDir(dir string) {
	b.mu.Lock()
	b.quarantineDir = strings.TrimSpace(dir)
	b.mu.Unlock()
}

func (b *StoreBackend) enqueueReleaseJob(ctx context.Context, wantedID int64, mbid string, isRelease bool, artist, title string) error {
	if b.queue == nil {
		return nil
	}
	actor := domain.ActorFromContext(ctx)
	isBulk := strings.EqualFold(strings.TrimSpace(actor), "bulk_missing")
	origin := "manual"
	if isBulk {
		origin = "bulk_missing"
	}
	if isRelease {
		return b.enqueueWantedJob(ctx, worker.JobKindReleaseAcquire, wantedID, mbid, artist, title, false)
	}
	_, err := b.queue.EnqueueIdempotent(ctx, worker.JobKindReleaseAcquire, worker.ReleaseAcquirePayload{
		WantedID:         wantedID,
		ReleaseGroupMBID: mbid,
		ArtistName:       artist,
		Title:            title,
		Origin:           origin,
		AutoQueued:       isBulk,
		Manual:           !isBulk,
	}, "release_group_mbid", mbid, time.Now().UTC())
	return err
}

func (b *StoreBackend) upsertTrackMeta(ctx context.Context, p string, tags tagger.AudioTags, sz int64) {
	if !b.st.HasDB() {
		return
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(p)), ".")
	ctime := time.Now().UTC()
	if info, err := os.Stat(p); err == nil {
		if sz <= 0 {
			sz = info.Size()
		}
		ctime = fileCTime(info)
	}
	year := tags.Year
	if year == 0 && len(tags.Date) >= 4 {
		_, _ = fmt.Sscanf(tags.Date[:4], "%d", &year)
	}
	_ = b.st.Tracks().UpsertTrackMeta(ctx, store.TrackMetaRow{
		Path:             p,
		Format:           ext,
		BitrateKbps:      tags.BitrateKbps,
		BitDepth:         tags.BitDepth,
		SampleRate:       tags.SampleRate,
		SizeBytes:        sz,
		Genres:           strings.Join(tags.Genres, "; "),
		ReleaseGroupMBID: tags.ReleaseGroupMBID,
		ReleaseTrackMBID: tags.ReleaseTrackMBID,
		AlbumArtist:      strings.TrimSpace(tags.AlbumArtist),
		Year:             year,
		Ctime:            ctime,
	})
}

func (b *StoreBackend) isStillLoading(key string) bool {
	t, ok := b.loadingAt[key]
	if !ok {
		return false
	}
	return time.Since(t) < 15*time.Second
}

func (b *StoreBackend) clearLoadingNow(key string) {
	if b.loadingAt != nil {
		delete(b.loadingAt, key)
	}
}

func (b *StoreBackend) enqueueWantedJob(ctx context.Context, kind string, wantedID int64, mbid, artist, title string, preferYtdlp bool) error {
	if b.queue == nil {
		return nil
	}
	if kind == worker.JobKindReleaseAcquire {
		actor := domain.ActorFromContext(ctx)
		isBulk := strings.EqualFold(strings.TrimSpace(actor), "bulk_missing")
		origin := "manual"
		if isBulk {
			origin = "bulk_missing"
		}
		_, err := b.queue.EnqueueIdempotent(ctx, worker.JobKindReleaseAcquire, worker.ReleaseAcquirePayload{
			WantedID:    wantedID,
			ReleaseMBID: mbid,
			ArtistName:  artist,
			Title:       title,
			Origin:      origin,
			AutoQueued:  isBulk,
			Manual:      !isBulk,
		}, "release_mbid", mbid, time.Now().UTC())
		return err
	}
	_, err := b.queue.EnqueueIdempotent(ctx, worker.JobKindRecordingAcquire, worker.RecordingAcquirePayload{
		WantedID:      wantedID,
		RecordingMBID: mbid,
		ArtistName:    artist,
		Title:         title,
		PreferYtdlp:   preferYtdlp,
	}, "recording_mbid", mbid, time.Now().UTC())
	return err
}

// PingDB verifies PostgreSQL connectivity for health checks.
func (b *StoreBackend) PingDB(ctx context.Context) error {
	if b == nil || b.st == nil {
		return fmt.Errorf("database store not configured")
	}
	return b.st.Ping(ctx)
}

// DBStats returns the underlying *sql.DB connection pool stats when configured.
func (b *StoreBackend) DBStats() (map[string]any, bool) {
	if b == nil || b.st == nil || b.st.DB() == nil {
		return nil, false
	}
	dbs := b.st.DB().Stats()
	return map[string]any{
		"open":       dbs.OpenConnections,
		"in_use":     dbs.InUse,
		"idle":       dbs.Idle,
		"wait_count": dbs.WaitCount,
		"wait_ms":    dbs.WaitDuration.Milliseconds(),
		"max_open":   dbs.MaxOpenConnections,
	}, true
}

// IsQueuePaused implements IsQueuePaused.
func (b *StoreBackend) IsQueuePaused(ctx context.Context) (bool, error) {
	if b.queue == nil {
		return false, nil
	}
	return b.queue.IsQueuePaused(ctx)
}

// SetQueuePaused implements SetQueuePaused.
func (b *StoreBackend) SetQueuePaused(ctx context.Context, paused bool) error {
	if b.queue == nil {
		return nil
	}
	return b.queue.SetQueuePaused(ctx, paused)
}

func (b *StoreBackend) countQuarantineFiles(ctx context.Context) int {
	if b.st != nil && b.st.HasDB() {
		n, err := b.st.Wanted().CountStagedWanted(ctx)
		if err == nil {
			return n
		}
	}
	b.mu.RLock()
	qdir := b.quarantineDir
	b.mu.RUnlock()
	if qdir == "" {
		return 0
	}
	entries, err := os.ReadDir(qdir)
	if err != nil {
		return 0
	}
	cnt := 0
	for _, e := range entries {
		if !e.IsDir() {
			cnt++
		}
	}
	return cnt
}

func hasConfiguredDownloader(dc DownloaderConfig) bool {
	return (dc.IsSourceEnabled("slskd") && strings.TrimSpace(dc.SlskdURL) != "") || dc.IsSourceEnabled("ytdlp")
}

func (b *StoreBackend) loadFooterDBCounts(ctx context.Context) (paused, slEnabled, noDownloader bool, pending, failed, healthCnt, qCount int) {
	qCtx, qCancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer qCancel()
	if b.st != nil && b.st.HasDB() {
		var wg sync.WaitGroup
		var states map[string]string
		wg.Add(3)
		go func(ctx context.Context) {
			defer wg.Done()
			states = b.getStatesMap(ctx, []string{store.StateKeyQueuePaused, store.StateKeyDownloaderConfig})
		}(qCtx)
		go func(ctx context.Context) {
			defer wg.Done()
			pending, failed, qCount, _ = b.st.Wanted().CountWantedHealth(ctx)
		}(qCtx)
		go func(ctx context.Context) {
			defer wg.Done()
			_, failedJobs, staleJobs, _ := b.st.Jobs().CountJobHealth(ctx)
			healthCnt = failedJobs + staleJobs
		}(qCtx)
		wg.Wait()
		if raw, ok := states[store.StateKeyQueuePaused]; ok {
			paused = strings.TrimSpace(strings.Trim(raw, `"`)) == "true"
		}
		dc := b.loadDownloaderConfigWithStates(qCtx, states)
		slEnabled = dc.IsSourceEnabled("slskd")
		noDownloader = !hasConfiguredDownloader(dc)
		return paused, slEnabled, noDownloader, pending, failed, healthCnt, qCount
	}
	paused, _ = b.IsQueuePaused(qCtx)
	qCount = b.countQuarantineFiles(ctx)
	dc := b.loadDownloaderConfig(qCtx)
	slEnabled = dc.IsSourceEnabled("slskd")
	noDownloader = !hasConfiguredDownloader(dc)
	return paused, slEnabled, noDownloader, pending, failed, healthCnt, qCount
}

// FooterStatus implements FooterStatus.
func (b *StoreBackend) FooterStatus(ctx context.Context) FooterStatus {
	const footerCacheTTL = 5 * time.Second
	seq := b.currentLibrarySeq()
	var paused, slEnabled, noDownloader bool
	var pending, failed, healthCnt, qCount int
	b.homeCacheMu.Lock()
	cacheHit := !b.footerCachedAt.IsZero() && b.footerCachedSeq == seq && time.Since(b.footerCachedAt) < footerCacheTTL
	if cacheHit {
		paused = b.footerCached.QueuePaused
		pending = b.footerCached.PendingJobs
		failed = b.footerCached.FailedWanted
		healthCnt = b.footerCached.HealthCnt
		qCount = b.footerCached.QuarantineCnt
		slEnabled = b.footerSlskdEnabled
		noDownloader = b.footerCached.NoDownloaderConfigured
	}
	b.homeCacheMu.Unlock()

	if !cacheHit {
		paused, slEnabled, noDownloader, pending, failed, healthCnt, qCount = b.loadFooterDBCounts(ctx)
	}
	reviewCnt := failed + qCount
	b.scanMu.Lock()
	scanning := b.scanRunning
	b.scanMu.Unlock()
	b.dupMu.RLock()
	dupScanning := b.dupRunning
	b.dupMu.RUnlock()
	activeHeavy := 0
	if scanning {
		activeHeavy++
	}
	if dupScanning {
		activeHeavy++
	}
	goroutines := runtime.NumGoroutine()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	heapMB := ms.HeapAlloc / (1024 * 1024)
	st := FooterStatus{
		QueuePaused:            paused,
		Scanning:               scanning,
		PendingJobs:            pending,
		FailedWanted:           failed,
		QuarantineCnt:          qCount,
		ReviewCnt:              reviewCnt,
		HealthCnt:              healthCnt,
		Goroutines:             goroutines,
		HeapAllocMB:            heapMB,
		ActiveHeavyJobs:        activeHeavy,
		HighLoad:               activeHeavy >= 2 || goroutines > 250 || heapMB > 1024,
		NoDownloaderConfigured: noDownloader,
	}
	if st.HighLoad {
		st.SaturationLabel = fmt.Sprintf("High load (%d workers)", activeHeavy)
		st.SaturationDetail = fmt.Sprintf("%d goroutines · %d MiB heap", goroutines, heapMB)
	}
	b.mu.RLock()
	hReg := b.health
	b.mu.RUnlock()
	if hReg != nil && slEnabled {
		if sl, ok := hReg.Get("slskd"); ok && !sl.OK {
			st.SlskdDown = true
			st.SlskdHealth = sl.Detail
		}
		slSnap := hReg.Slskd()
		st.SlskdConnecting = slSnap.Connecting
		st.SlskdBanned = slSnap.Disconnected
		if st.SlskdBanned && slSnap.BanReason != "" {
			st.SlskdHealth = slSnap.BanReason
		} else if st.SlskdConnecting && slSnap.Detail != "" {
			st.SlskdHealth = slSnap.Detail
		}
		st.SlskdNotSharing = slSnap.NotSharing
		st.SlskdVersion = slSnap.Version
		st.SlskdLatestVersion = slSnap.LatestVersion
		st.SlskdUpdateAvailable = slSnap.UpdateAvailable
	}
	if b.guard != nil {
		wRoots, _ := b.guard.Roots()
		for _, root := range wRoots {
			if strings.TrimSpace(root) == "" {
				continue
			}
			var stat syscall.Statfs_t
			if err := syscall.Statfs(root, &stat); err == nil {
				st.FreeBytes = stat.Bavail * uint64(stat.Bsize)
				st.TotalBytes = stat.Blocks * uint64(stat.Bsize)
				break
			}
		}
	}
	b.homeCacheMu.Lock()
	b.footerCached = st
	b.footerCachedAt = time.Now()
	b.footerCachedSeq = seq
	b.footerSlskdEnabled = slEnabled
	b.homeCacheMu.Unlock()
	return st
}

// FooterStatus finishes here; wanted/quarantine operations live in store_wanted_ops.go.

// ListArtists implements ListArtists.
func (b *StoreBackend) ListArtists(ctx context.Context) ([]ArtistRow, error) {
	if !b.st.HasDB() {
		return nil, nil
	}
	rows, err := b.st.Artists().ListArtists(ctx, "")
	if err != nil {
		return nil, err
	}
	def := b.getDefaultRule(ctx)
	var dbAssignments map[string]domain.ArtistRuleAssignment
	if m, aErr := b.st.Artists().ListArtistRuleAssignments(ctx); aErr == nil && len(m) > 0 {
		dbAssignments = m
	}
	out := make([]ArtistRow, 0, len(rows))
	for _, ar := range rows {
		a := ArtistRow{
			MBID:      ar.MBID,
			Name:      ar.Name,
			Monitored: ar.Monitored,
		}
		if ar.LastCheckedAt != nil {
			a.LastCheckedAt = ar.LastCheckedAt.UTC().Format(time.RFC3339)
		}
		norm := domain.NormalizeMBID(a.MBID)
		if asgn, ok := dbAssignments[norm]; ok {
			a.Rule, a.RuleMode, a.RulePresetID, a.RulePresetName = resolveFromAssignment(asgn, def)
		} else {
			a.Rule, a.RuleMode, a.RulePresetID, a.RulePresetName = b.resolveArtistRuleDetails(ctx, a.MBID)
		}
		out = append(out, a)
	}
	return out, nil
}

func (b *StoreBackend) getDefaultRule(ctx context.Context) MonitoringRule {
	b.mu.RLock()
	def := b.defaultRule
	loaded := b.defaultRuleLoaded
	b.mu.RUnlock()
	if !loaded && b.st != nil && b.st.HasDB() {
		if raw, _, ok, err := b.st.State().Get(ctx, store.StateKeyDefaultRule); err == nil && ok && strings.TrimSpace(raw) != "" {
			var dr MonitoringRule
			if json.Unmarshal([]byte(raw), &dr) == nil && strings.TrimSpace(dr.Scope) != "" {
				b.mu.Lock()
				b.defaultRule = dr
				b.defaultRuleLoaded = true
				b.mu.Unlock()
				return dr
			}
		}
		b.mu.Lock()
		b.defaultRuleLoaded = true
		b.mu.Unlock()
	}
	return def
}

func resolveFromAssignment(asgn domain.ArtistRuleAssignment, def MonitoringRule) (MonitoringRule, string, int64, string) {
	mode := strings.ToLower(strings.TrimSpace(asgn.Mode))
	switch mode {
	case domain.RuleModeDefault, "":
		if mode == "" && strings.TrimSpace(asgn.Rule.Scope) != "" {
			return asgn.Rule, domain.RuleModeCustom, 0, ""
		}
		return def, domain.RuleModeDefault, 0, ""
	case domain.RuleModePreset:
		if strings.TrimSpace(asgn.Rule.Scope) != "" {
			return asgn.Rule, domain.RuleModePreset, asgn.PresetID, asgn.PresetName
		}
		return def, domain.RuleModePreset, asgn.PresetID, asgn.PresetName
	case domain.RuleModeCustom:
		if strings.TrimSpace(asgn.Rule.Scope) != "" {
			return asgn.Rule, domain.RuleModeCustom, 0, ""
		}
		return def, domain.RuleModeDefault, 0, ""
	default:
		return def, domain.RuleModeDefault, 0, ""
	}
}

func (b *StoreBackend) resolveArtistRuleDetails(ctx context.Context, mbid string) (MonitoringRule, string, int64, string) {
	norm := domain.NormalizeMBID(mbid)
	def := b.getDefaultRule(ctx)
	b.mu.RLock()
	asgn, hasAsgn := b.artistAssignments[norm]
	legacyRule, hasLegacy := b.artistRules[norm]
	b.mu.RUnlock()
	if hasAsgn {
		return resolveFromAssignment(asgn, def)
	}
	if b.st != nil && b.st.HasDB() {
		if storedAsgn, found, err := b.st.Artists().GetArtistRuleAssignment(ctx, norm); err == nil && found {
			b.mu.Lock()
			b.artistAssignments[norm] = storedAsgn
			b.mu.Unlock()
			return resolveFromAssignment(storedAsgn, def)
		}
		if stored, found, err := b.st.Artists().GetArtistRule(ctx, norm); err == nil && found {
			custom := domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: stored}
			b.mu.Lock()
			b.artistAssignments[norm] = custom
			b.artistRules[norm] = stored
			b.mu.Unlock()
			return stored, domain.RuleModeCustom, 0, ""
		}
	}
	if hasLegacy {
		return legacyRule, domain.RuleModeCustom, 0, ""
	}
	var stored MonitoringRule
	if found, err := b.getStateJSON(ctx, "artist_rule:"+norm, &stored); err == nil && found {
		custom := domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: stored}
		b.mu.Lock()
		b.artistAssignments[norm] = custom
		b.artistRules[norm] = stored
		b.mu.Unlock()
		return stored, domain.RuleModeCustom, 0, ""
	}
	return def, domain.RuleModeDefault, 0, ""
}

func (b *StoreBackend) getArtistRule(ctx context.Context, mbid string) MonitoringRule {
	rule, _, _, _ := b.resolveArtistRuleDetails(ctx, mbid)
	return rule
}

// DeleteArtist implements DeleteArtist.
func (b *StoreBackend) DeleteArtist(ctx context.Context, mbid string) error {
	mbid = domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(mbid) {
		return fmt.Errorf("invalid artist MBID")
	}
	if b.st.HasDB() {
		if err := b.st.Artists().DeleteArtist(ctx, mbid); err != nil {
			return err
		}
	}
	b.mu.Lock()
	delete(b.artistRules, mbid)
	delete(b.artistAssignments, mbid)
	delete(b.artistState, mbid)
	b.mu.Unlock()
	if b.audit != nil {
		_, _ = b.audit.Record(ctx, "artist_delete", mbid, "removed artist from monitoring", "", nil)
	}
	return nil
}

// AddArtist implements AddArtist.
func (b *StoreBackend) AddArtist(ctx context.Context, mbid, name string) error {
	return b.AddArtistWithAssignment(ctx, mbid, name, domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault})
}

// AddArtistWithRule implements AddArtistWithRule.
func (b *StoreBackend) AddArtistWithRule(ctx context.Context, mbid, name string, rule MonitoringRule) error {
	return b.AddArtistWithAssignment(ctx, mbid, name, domain.ArtistRuleAssignment{
		Mode: domain.RuleModeCustom,
		Rule: rule,
	})
}

// AddArtistWithAssignment adds or updates an artist with an explicit monitoring assignment (default, preset, or custom).
func (b *StoreBackend) AddArtistWithAssignment(ctx context.Context, mbid, name string, assignment domain.ArtistRuleAssignment) error {
	effRule, _, _, _ := resolveFromAssignment(assignment, b.getDefaultRule(ctx))
	if assignment.Mode == domain.RuleModePreset && assignment.PresetID > 0 && b.st != nil && b.st.HasDB() {
		if p, ok, err := b.st.Artists().GetMonitoringPreset(ctx, assignment.PresetID); err == nil && ok {
			effRule = p.Rule
			assignment.PresetName = p.Name
			assignment.Rule = p.Rule
		}
	}
	monitored := !strings.EqualFold(effRule.Scope, "none") && !strings.EqualFold(effRule.Scope, "unmonitored")
	if b.st.HasDB() {
		if err := b.st.Artists().UpsertArtist(ctx, mbid, name, monitored); err != nil {
			return err
		}
	}
	if err := b.UpdateArtistRuleAssignment(ctx, mbid, assignment); err != nil {
		return err
	}
	if monitored && b.queue != nil {
		_, _ = b.queue.EnqueueIdempotent(ctx, worker.JobKindArtistMonitor, worker.ArtistMonitorPayload{
			ArtistMBID: mbid,
			ArtistName: name,
		}, "artist_mbid", mbid, time.Now().UTC())
	}
	return nil
}

// UpdateArtistRule implements UpdateArtistRule.
func (b *StoreBackend) UpdateArtistRule(ctx context.Context, mbid string, rule MonitoringRule) error {
	return b.UpdateArtistRuleAssignment(ctx, mbid, domain.ArtistRuleAssignment{
		Mode: domain.RuleModeCustom,
		Rule: rule,
	})
}

// UpdateArtistRuleAssignment updates an artist's monitoring assignment (default, preset, or custom).
func (b *StoreBackend) UpdateArtistRuleAssignment(ctx context.Context, mbid string, assignment domain.ArtistRuleAssignment) error {
	norm := domain.NormalizeMBID(mbid)
	mode := strings.ToLower(strings.TrimSpace(assignment.Mode))
	switch mode {
	case domain.RuleModeDefault, domain.RuleModePreset, domain.RuleModeCustom:
	default:
		mode = domain.RuleModeCustom
	}
	assignment.Mode = mode
	if mode == domain.RuleModePreset && assignment.PresetID > 0 && b.st != nil && b.st.HasDB() {
		if p, ok, err := b.st.Artists().GetMonitoringPreset(ctx, assignment.PresetID); err == nil && ok {
			assignment.PresetName = p.Name
			assignment.Rule = p.Rule
		}
	}
	effRule, _, _, _ := resolveFromAssignment(assignment, b.getDefaultRule(ctx))

	b.mu.Lock()
	b.artistAssignments[norm] = assignment
	if mode == domain.RuleModeCustom {
		b.artistRules[norm] = assignment.Rule
	} else {
		delete(b.artistRules, norm)
	}
	b.mu.Unlock()

	if b.st.HasDB() {
		if err := b.st.Artists().UpsertArtistRuleAssignment(ctx, norm, assignment); err != nil {
			return err
		}
		monitored := !strings.EqualFold(effRule.Scope, "none") && !strings.EqualFold(effRule.Scope, "unmonitored")
		if err := b.st.Artists().SetArtistMonitored(ctx, norm, monitored); err != nil {
			return err
		}
		if !monitored {
			if err := b.st.Artists().CancelUnstartedForArtist(ctx, norm); err != nil {
				return err
			}
		}
	}
	return nil
}

// BulkUpdateArtistRules implements BulkUpdateArtistRules.
func (b *StoreBackend) BulkUpdateArtistRules(ctx context.Context, mbids []string, rule MonitoringRule) error {
	return b.BulkUpdateArtistRuleAssignments(ctx, mbids, domain.ArtistRuleAssignment{
		Mode: domain.RuleModeCustom,
		Rule: rule,
	})
}

// BulkUpdateArtistRuleAssignments updates multiple artists to the given monitoring assignment.
func (b *StoreBackend) BulkUpdateArtistRuleAssignments(ctx context.Context, mbids []string, assignment domain.ArtistRuleAssignment) error {
	for _, mbid := range mbids {
		if err := b.UpdateArtistRuleAssignment(ctx, mbid, assignment); err != nil {
			return err
		}
	}
	return nil
}

// ListMonitoringPresets returns all configured monitoring presets.
func (b *StoreBackend) ListMonitoringPresets(ctx context.Context) ([]domain.MonitoringPreset, error) {
	if b.st == nil || !b.st.HasDB() {
		return nil, nil
	}
	return b.st.Artists().ListMonitoringPresets(ctx)
}

// SaveMonitoringPreset creates or updates a monitoring preset and invalidates cached artist assignments.
func (b *StoreBackend) SaveMonitoringPreset(ctx context.Context, preset domain.MonitoringPreset) (domain.MonitoringPreset, error) {
	if b.st == nil || !b.st.HasDB() {
		return preset, nil
	}
	saved, err := b.st.Artists().UpsertMonitoringPreset(ctx, preset)
	if err != nil {
		return domain.MonitoringPreset{}, err
	}
	b.mu.Lock()
	b.artistAssignments = make(map[string]domain.ArtistRuleAssignment)
	b.mu.Unlock()
	b.invalidateSettingsCache()
	return saved, nil
}

// DeleteMonitoringPreset deletes a monitoring preset and reverts assigned artists to default mode.
func (b *StoreBackend) DeleteMonitoringPreset(ctx context.Context, id int64) error {
	if b.st == nil || !b.st.HasDB() {
		return nil
	}
	if err := b.st.Artists().DeleteMonitoringPreset(ctx, id); err != nil {
		return err
	}
	b.mu.Lock()
	b.artistAssignments = make(map[string]domain.ArtistRuleAssignment)
	b.mu.Unlock()
	b.invalidateSettingsCache()
	return nil
}

// ToggleArtist implements ToggleArtist.
func (b *StoreBackend) ToggleArtist(ctx context.Context, mbid string) error {
	if !b.st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	_, err := b.st.Artists().ToggleArtistMonitoredAndCancel(ctx, mbid)
	return err
}

// TriggerArtistCheck implements TriggerArtistCheck.
func (b *StoreBackend) TriggerArtistCheck(ctx context.Context, mbid string) error {
	if !b.st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	ar, ok, err := b.st.Artists().GetArtist(ctx, mbid)
	if err != nil {
		return err
	}
	if !ok {
		return store.ErrNotFound
	}
	name := ar.Name
	if b.queue == nil {
		return nil
	}
	_, err = b.queue.EnqueueIdempotent(ctx, worker.JobKindArtistMonitor, worker.ArtistMonitorPayload{
		ArtistMBID: mbid,
		ArtistName: name,
	}, "artist_mbid", mbid, time.Now().UTC())
	return err
}

// SetScheduler implements SetScheduler.
func (b *StoreBackend) SetScheduler(s *worker.UsageScheduler) {
	b.mu.Lock()
	if s != nil {
		b.scheduler = s
	}
	b.mu.Unlock()
}

// RecordUIActivity implements RecordUIActivity.
func (b *StoreBackend) RecordUIActivity(now time.Time) {
	if b.scheduler != nil {
		b.scheduler.RecordActivity(now)
	}
}

// GetHome implements GetHome.
func (b *StoreBackend) GetHome(ctx context.Context) (HomeView, error) {
	var hv HomeView
	b.scanMu.RLock()
	hv.Scan = LibraryScanStatus{
		Scanning:  b.scanRunning,
		LastError: b.lastScanErr,
	}
	if !b.lastScanAt.IsZero() {
		hv.Scan.LastScanAt = FormatTimeInCtx(ctx, b.lastScanAt, "2006-01-02 15:04:05 MST")
	}
	b.scanMu.RUnlock()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		hv.Footer = b.FooterStatus(ctx)
	}()
	go func() {
		defer wg.Done()
		if st, err := b.GetStats(ctx, ""); err == nil {
			hv.Stats = st.Stats
		}
	}()
	go func() {
		defer wg.Done()
		if sv, err := b.GetSettings(ctx); err == nil {
			hv.Health = sv.Health
			hv.UpgradeEnabled = sv.UpgradePolicy.Enabled
		}
	}()
	if b.st != nil && b.st.HasDB() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.populateHomeDBSections(ctx, &hv)
		}()
	}
	wg.Wait()

	hv.QuarantineCnt = hv.Footer.QuarantineCnt
	hv.FailedWanted = hv.Footer.FailedWanted
	hv.FailedJobs = hv.Footer.HealthCnt
	lb := DefaultLogBuffer()
	errEntries := lb.Entries("ERROR", "", 50)
	warnEntries := lb.Entries("WARN", "", 50)
	hv.ErrorLogCount = len(errEntries)
	hv.WarnLogCount = len(warnEntries)
	for _, e := range lb.Entries("ALL", "", 200) {
		if e.Level == "ERROR" || e.Level == "WARN" {
			hv.RecentIssues = append(hv.RecentIssues, e)
			if len(hv.RecentIssues) >= 8 {
				break
			}
		}
	}
	return hv, nil
}

func (b *StoreBackend) populateHomeDBSections(ctx context.Context, hv *HomeView) {
	if rows, err := b.st.Tracks().ListRecentAlbums(ctx, 4); err == nil && len(rows) > 0 {
		identity := matcher.NewArtistIdentityIndex(nil)
		b.loadDBArtistsAndRGs(ctx, identity, false)
		albums := make([]LibraryAlbumRow, 0, len(rows))
		for _, r := range rows {
			albums = append(albums, mapAlbumPageRow(ctx, r, identity))
		}
		hv.RecentAlbums = albums
	}
	wantedRows, err := b.st.Wanted().ListActiveOrFailedWanted(ctx, 6)
	if err != nil {
		return
	}
	for _, wr := range wantedRows {
		hv.ActiveQueue = append(hv.ActiveQueue, WantedRow{
			ID:          wr.ID,
			ArtistName:  wr.ArtistName,
			Title:       wr.Title,
			Status:      domain.WantedStatus(wr.Status),
			LastError:   wr.LastError,
			ReleaseMBID: wr.ReleaseMBID,
		})
	}
}

// SetAcoustIDBaseURL overrides the AcoustID API base URL (used in tests).
func (b *StoreBackend) SetAcoustIDBaseURL(u string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.acoustIDBaseURL = u
}

// SetCoverBaseURL overrides the remote cover art base URL (used in tests).
func (b *StoreBackend) SetCoverBaseURL(u string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.coverBaseURL = u
}
