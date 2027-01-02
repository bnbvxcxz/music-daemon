package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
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
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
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

type coverService struct {
	mu               sync.Mutex
	caaCooldownUntil time.Time
	cache            map[string]cachedCover
	sf               singleflight.Group
	registry         *coverart.Registry
	client           *http.Client
	sem              chan struct{}
	baseURL          string
}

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
	budget            *store.ProviderBudget
	pathRules         tagger.PathRulesConfig
	defaultRule       domain.MonitoringRule
	defaultRuleLoaded bool
	artistAssignments map[string]domain.ArtistRuleAssignment
	audit             *worker.AuditStore
	scheduler         *worker.UsageScheduler
	hygiene           worker.HygieneConfig
	releasePrefs      worker.ReleasePreferences
	quarantineDir     string

	cat      catalogCache
	lib      librarySnapshotCache
	cfgCache settingsCache
	diag     diagnosticsCache

	organizeMu sync.Mutex

	uploadCancelsMu    sync.Mutex
	uploadCancels      map[string]context.CancelFunc
	uploadCache        uploadSessionCache
	uploadCfg          UploadPipelineConfig
	uploadMaxDiskBytes int64

	cover coverService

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
	acoustIDInst       *worker.AcoustIDClient
	acoustIDKey        string
	acoustIDURL        string
	slskdClient        *slskd.Client
	slskdURL           string
	slskdAPIKey        string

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
		cat:               newCatalogCache(),
		pathRules:         tagger.DefaultPathRulesConfig(),
		defaultRule:       DefaultMonitoringRule(),
		artistAssignments: make(map[string]domain.ArtistRuleAssignment),
		audit:             worker.NewAuditStore(st),
		scheduler:         worker.NewUsageScheduler(worker.DefaultSleepConfig(), time.Now()),
		hygiene:           worker.DefaultHygieneConfig(),
		releasePrefs:      worker.ReleasePreferences{PreferredCountries: []string{"US", "GB", "JP"}, PreferredMedia: []string{"Digital Media", "CD"}},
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

// Shutdown cancels background StoreBackend tasks, flushes dirty upload sessions, and waits for exit before ctx expires.
func (b *StoreBackend) Shutdown(ctx context.Context) error {
	if b == nil {
		return nil
	}
	b.FlushUploadSessionCache(ctx)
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
	b.cat.invalidate(releaseMBIDs...)
	b.InvalidateLibraryCache()
}

// InvalidateLibraryCache clears the cached library track/aggregation snapshot.
func (b *StoreBackend) InvalidateLibraryCache() {
	if b == nil {
		return
	}
	b.lib.invalidateSnapshot()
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

// SetSlskdClient injects the daemon's shared slskd client so interactive
// searches serialize through the same coordinator and cache as worker jobs.
func (b *StoreBackend) SetSlskdClient(c *slskd.Client) {
	b.mu.Lock()
	b.slskdClient = c
	b.slskdURL = ""
	b.slskdAPIKey = ""
	b.mu.Unlock()
}

func (b *StoreBackend) getSlskdClient(ctx context.Context) (*slskd.Client, error) {
	dc := b.loadDownloaderConfig(ctx)
	rawURL := strings.TrimSpace(dc.SlskdURL)
	if rawURL == "" {
		return nil, fmt.Errorf("slskd is not configured")
	}
	apiKey := strings.TrimSpace(dc.SlskdAPIKey)

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.slskdClient != nil && (b.slskdURL == "" || (b.slskdURL == rawURL && b.slskdAPIKey == apiKey)) {
		return b.slskdClient, nil
	}
	cli := slskd.NewClient(rawURL, slskd.WithAPIKey(apiKey))
	b.slskdClient = cli
	b.slskdURL = rawURL
	b.slskdAPIKey = apiKey
	return cli, nil
}

func (b *StoreBackend) invalidateFooterCache() {
	b.lib.mu.Lock()
	b.lib.footer.invalidate()
	b.lib.mu.Unlock()
}

func (b *StoreBackend) invalidateSettingsCache() {
	b.cfgCache.invalidate()
	b.invalidateFooterCache()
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
	if b.acoustIDInst != nil && pb != nil {
		b.acoustIDInst.Budget = pb
	}
	b.mu.Unlock()
	b.cover.mu.Lock()
	if b.cover.registry != nil {
		b.cover.registry.SetProviderBudget(pb)
	}
	b.cover.mu.Unlock()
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
	if !domain.IsValidMBID(mbid) {
		return fmt.Errorf("cannot enqueue release_acquire for wanted_id=%d: invalid or empty MBID %q", wantedID, mbid)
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
	b.cat.mu.RLock()
	t, ok := b.cat.loadingAt[key]
	b.cat.mu.RUnlock()
	if !ok {
		return false
	}
	return time.Since(t) < 15*time.Second
}

func (b *StoreBackend) clearLoadingNow(key string) {
	b.cat.mu.Lock()
	b.cat.clearLoading(key)
	b.cat.mu.Unlock()
}

func (b *StoreBackend) enqueueWantedJob(ctx context.Context, kind string, wantedID int64, mbid, artist, title string, preferYtdlp bool) error {
	if b.queue == nil {
		return nil
	}
	if kind == worker.JobKindReleaseAcquire {
		if !domain.IsValidMBID(mbid) {
			return fmt.Errorf("cannot enqueue release_acquire for wanted_id=%d: invalid or empty MBID %q", wantedID, mbid)
		}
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
	if err := b.queue.SetQueuePaused(ctx, paused); err != nil {
		return err
	}
	b.recordAudit(ctx, "queue_pause", "queue", fmt.Sprintf("paused=%t", paused))
	log.Printf("queue paused=%t (actor=%s)", paused, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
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

func (b *StoreBackend) loadFooterDBCounts(ctx context.Context) (paused, slEnabled, noDownloader bool, pending, failed, healthCnt, qCount, importErr, importWarn, importActive int) {
	qCtx, qCancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer qCancel()
	if b.st != nil && b.st.HasDB() {
		var wg sync.WaitGroup
		var states map[string]string
		wg.Add(4)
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
		go func(ctx context.Context) {
			defer wg.Done()
			importErr, importWarn, importActive, _ = b.st.Uploads().CountSessionBadgeStates(ctx)
		}(qCtx)
		wg.Wait()
		if raw, ok := states[store.StateKeyQueuePaused]; ok {
			paused = strings.TrimSpace(strings.Trim(raw, `"`)) == "true"
		}
		dc := b.loadDownloaderConfigWithStates(qCtx, states)
		slEnabled = dc.IsSourceEnabled("slskd")
		noDownloader = !hasConfiguredDownloader(dc)
		return paused, slEnabled, noDownloader, pending, failed, healthCnt, qCount, importErr, importWarn, importActive
	}
	paused, _ = b.IsQueuePaused(qCtx)
	qCount = b.countQuarantineFiles(ctx)
	for _, sess := range b.ListUploadSessions(ctx) {
		switch sess.Status {
		case "error", "paused":
			importErr++
		case "ready", "partial_failed":
			importWarn++
		case "uploading", "extracting", "importing":
			importActive++
		}
	}
	dc := b.loadDownloaderConfig(qCtx)
	slEnabled = dc.IsSourceEnabled("slskd")
	noDownloader = !hasConfiguredDownloader(dc)
	return paused, slEnabled, noDownloader, pending, failed, healthCnt, qCount, importErr, importWarn, importActive
}

// FooterStatus implements FooterStatus.
func (b *StoreBackend) FooterStatus(ctx context.Context) FooterStatus {
	const footerCacheTTL = 5 * time.Second
	seq := b.currentLibrarySeq()
	var paused, slEnabled, noDownloader bool
	var pending, failed, healthCnt, qCount, importErr, importWarn, importActive int
	b.lib.mu.RLock()
	cachedFooter, cacheHit := b.lib.footer.getWithSeq(footerCacheTTL, seq, time.Now())
	if cacheHit {
		paused = cachedFooter.QueuePaused
		pending = cachedFooter.PendingJobs
		failed = cachedFooter.FailedWanted
		healthCnt = cachedFooter.HealthCnt
		qCount = cachedFooter.QuarantineCnt
		importErr = cachedFooter.ImportErrCnt
		importWarn = cachedFooter.ImportWarnCnt
		importActive = cachedFooter.ImportActiveCnt
		slEnabled = !cachedFooter.NoDownloaderConfigured
		noDownloader = cachedFooter.NoDownloaderConfigured
	}
	b.lib.mu.RUnlock()

	if !cacheHit {
		paused, slEnabled, noDownloader, pending, failed, healthCnt, qCount, importErr, importWarn, importActive = b.loadFooterDBCounts(ctx)
	}
	reviewCnt := failed + qCount
	b.diag.mu.RLock()
	scanning := b.diag.scanRunning
	dupScanning := b.diag.dupRunning
	b.diag.mu.RUnlock()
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
		ImportErrCnt:           importErr,
		ImportWarnCnt:          importWarn,
		ImportActiveCnt:        importActive,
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
	b.lib.mu.Lock()
	b.lib.footer.setWithSeq(st, seq, time.Now())
	b.lib.mu.Unlock()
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

func (b *StoreBackend) getDefaultRule(ctx context.Context) domain.MonitoringRule {
	b.mu.RLock()
	def := b.defaultRule
	loaded := b.defaultRuleLoaded
	b.mu.RUnlock()
	if !loaded && b.st != nil && b.st.HasDB() {
		if raw, _, ok, err := b.st.State().Get(ctx, store.StateKeyDefaultRule); err == nil && ok && strings.TrimSpace(raw) != "" {
			var dr domain.MonitoringRule
			if json.Unmarshal([]byte(raw), &dr) == nil && strings.TrimSpace(string(dr.Scope)) != "" {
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

func resolveFromAssignment(asgn domain.ArtistRuleAssignment, def domain.MonitoringRule) (domain.MonitoringRule, string, int64, string) {
	mode := domain.RuleMode(strings.ToLower(strings.TrimSpace(string(asgn.Mode))))
	switch mode {
	case domain.RuleModeDefault, "":
		if mode == "" && strings.TrimSpace(string(asgn.Rule.Scope)) != "" {
			return asgn.Rule, string(domain.RuleModeCustom), 0, ""
		}
		return def, string(domain.RuleModeDefault), 0, ""
	case domain.RuleModePreset:
		if strings.TrimSpace(string(asgn.Rule.Scope)) != "" {
			return asgn.Rule, string(domain.RuleModePreset), asgn.PresetID, asgn.PresetName
		}
		return def, string(domain.RuleModePreset), asgn.PresetID, asgn.PresetName
	case domain.RuleModeCustom:
		if strings.TrimSpace(string(asgn.Rule.Scope)) != "" {
			return asgn.Rule, string(domain.RuleModeCustom), 0, ""
		}
		return def, string(domain.RuleModeDefault), 0, ""
	default:
		return def, string(domain.RuleModeDefault), 0, ""
	}
}

func (b *StoreBackend) resolveArtistRuleDetails(ctx context.Context, mbid string) (domain.MonitoringRule, string, int64, string) {
	norm := domain.NormalizeMBID(mbid)
	def := b.getDefaultRule(ctx)
	b.mu.RLock()
	asgn, hasAsgn := b.artistAssignments[norm]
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
	}
	return def, string(domain.RuleModeDefault), 0, ""
}

func (b *StoreBackend) getArtistRule(ctx context.Context, mbid string) domain.MonitoringRule {
	rule, _, _, _ := b.resolveArtistRuleDetails(ctx, mbid)
	return rule
}

func (b *StoreBackend) deleteArtistLocalTracks(ctx context.Context, nameCandidates []string) (deleted, skippedReadOnly int, err error) {
	if b.st == nil || !b.st.HasDB() || len(nameCandidates) == 0 {
		return 0, 0, nil
	}
	tracks, _, err := b.loadArtistTracksAndRGMap(ctx, nameCandidates)
	if err != nil {
		return 0, 0, err
	}
	for _, tr := range tracks {
		if tr.ReadOnly {
			skippedReadOnly++
			continue
		}
		resolved := tr.Path
		if b.guard != nil {
			gPath, gErr := b.guard.AssertWritablePath(tr.Path)
			if gErr != nil {
				skippedReadOnly++
				continue
			}
			resolved = gPath
		}
		if err := b.deleteTrackFileWithAudit(ctx, tr.ID, resolved, "delete_track", "deleted track during artist deletion"); err != nil {
			return deleted, skippedReadOnly, fmt.Errorf("delete track %d (%s): %w", tr.ID, tr.Title, err)
		}
		deleted++
	}
	return deleted, skippedReadOnly, nil
}

// DeleteArtist deletes an artist's monitoring/DB records and safely removes
// all writable owned local tracks belonging to the artist.
func (b *StoreBackend) DeleteArtist(ctx context.Context, mbid string) error {
	mbid = domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(mbid) {
		return fmt.Errorf("invalid artist MBID")
	}

	var nameCandidates []string
	if cached, ok := b.cat.artists.Get(mbid); ok {
		nameCandidates = append(nameCandidates, cached.Artist.Name, cached.Profile.Name)
		nameCandidates = append(nameCandidates, cached.Profile.Aliases...)
	}
	if b.st != nil && b.st.HasDB() {
		if a, ok, err := b.st.Artists().GetArtist(ctx, mbid); err == nil && ok {
			nameCandidates = append(nameCandidates, a.Name)
		}
	}
	nameCandidates = uniqueNonEmptyStrings(nameCandidates...)

	deletedTracks, skippedReadOnly, err := b.deleteArtistLocalTracks(ctx, nameCandidates)
	if err != nil {
		return err
	}

	if b.st != nil && b.st.HasDB() {
		if err := b.st.Artists().DeleteArtist(ctx, mbid); err != nil {
			return err
		}
	}
	b.mu.Lock()
	delete(b.artistAssignments, mbid)
	b.mu.Unlock()
	b.cat.artists.Delete(mbid)
	if deletedTracks > 0 {
		b.InvalidateCatalogCaches()
		b.diag.invalidateDups()
		b.triggerSubsonicScan(ctx)
	}
	detail := fmt.Sprintf("removed artist and deleted %d local track(s)", deletedTracks)
	if skippedReadOnly > 0 {
		detail = fmt.Sprintf("%s (%d read-only skipped)", detail, skippedReadOnly)
	}
	b.recordAudit(ctx, "artist_delete", mbid, detail)
	return nil
}

// AddArtist adds or updates an artist with an explicit monitoring assignment (default, preset, or custom).
// A zero assignment defaults to RuleModeDefault.
func (b *StoreBackend) AddArtist(ctx context.Context, mbid, name string, assignment domain.ArtistRuleAssignment) error {
	if assignment.Mode == "" && assignment.PresetID == 0 && assignment.PresetName == "" && assignment.Rule.IsZero() {
		assignment.Mode = domain.RuleModeDefault
	}
	if err := assignment.Validate(); err != nil {
		return err
	}
	effRule, _, _, _ := resolveFromAssignment(assignment, b.getDefaultRule(ctx))
	if assignment.Mode == domain.RuleModePreset && assignment.PresetID > 0 && b.st != nil && b.st.HasDB() {
		if p, ok, err := b.st.Artists().GetMonitoringPreset(ctx, assignment.PresetID); err == nil && ok {
			effRule = p.Rule
			assignment.PresetName = p.Name
			assignment.Rule = p.Rule
		}
	}
	monitored := !strings.EqualFold(string(effRule.Scope), string(domain.ScopeNone)) && !strings.EqualFold(string(effRule.Scope), string(domain.ScopeUnmonitored))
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

// UpdateArtistRuleAssignment updates an artist's monitoring assignment (default, preset, or custom).
func (b *StoreBackend) UpdateArtistRuleAssignment(ctx context.Context, mbid string, assignment domain.ArtistRuleAssignment) error {
	norm := domain.NormalizeMBID(mbid)
	mode := domain.RuleMode(strings.ToLower(strings.TrimSpace(string(assignment.Mode))))
	if mode == "" {
		mode = domain.RuleModeCustom
	}
	assignment.Mode = mode
	if err := assignment.Validate(); err != nil {
		return err
	}
	if mode == domain.RuleModePreset && assignment.PresetID > 0 && b.st != nil && b.st.HasDB() {
		if p, ok, err := b.st.Artists().GetMonitoringPreset(ctx, assignment.PresetID); err == nil && ok {
			assignment.PresetName = p.Name
			assignment.Rule = p.Rule
		}
	}
	effRule, _, _, _ := resolveFromAssignment(assignment, b.getDefaultRule(ctx))

	b.mu.Lock()
	b.artistAssignments[norm] = assignment
	b.mu.Unlock()

	if !b.st.HasDB() {
		return nil
	}
	if err := b.st.Artists().UpsertArtistRuleAssignment(ctx, norm, assignment); err != nil {
		return err
	}
	monitored := !strings.EqualFold(string(effRule.Scope), string(domain.ScopeNone)) && !strings.EqualFold(string(effRule.Scope), string(domain.ScopeUnmonitored))
	if err := b.st.Artists().SetArtistMonitored(ctx, norm, monitored); err != nil {
		return err
	}
	if !monitored {
		if err := b.st.Artists().CancelUnstartedForArtist(ctx, norm); err != nil {
			return err
		}
	}
	if pruned, pErr := b.PruneDisallowedWanted(ctx); pErr != nil {
		log.Printf("WARN auto-prune disallowed wanted after UpdateArtistRuleAssignment(%s): %v", norm, pErr)
	} else if pruned > 0 {
		log.Printf("auto-pruned %d disallowed wanted item(s) after UpdateArtistRuleAssignment(%s)", pruned, norm)
	}
	return nil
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
	if pruned, pErr := b.PruneDisallowedWanted(ctx); pErr != nil {
		log.Printf("WARN auto-prune disallowed wanted after SaveMonitoringPreset: %v", pErr)
	} else if pruned > 0 {
		log.Printf("auto-pruned %d disallowed wanted item(s) after SaveMonitoringPreset", pruned)
	}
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
	if pruned, pErr := b.PruneDisallowedWanted(ctx); pErr != nil {
		log.Printf("WARN auto-prune disallowed wanted after DeleteMonitoringPreset: %v", pErr)
	} else if pruned > 0 {
		log.Printf("auto-pruned %d disallowed wanted item(s) after DeleteMonitoringPreset", pruned)
	}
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

// ScanProgress returns the current in-memory library scan state without querying the database.
func (b *StoreBackend) ScanProgress(ctx context.Context) LibraryScanStatus {
	b.diag.mu.RLock()
	defer b.diag.mu.RUnlock()
	scan := LibraryScanStatus{
		Scanning:  b.diag.scanRunning,
		Stage:     b.diag.scanStage,
		Done:      b.diag.scanDone,
		Total:     b.diag.scanTotal,
		LastError: b.diag.lastScanErr,
	}
	if !b.diag.lastScanAt.IsZero() {
		scan.LastScanAt = FormatTimeInCtx(ctx, b.diag.lastScanAt, "2006-01-02 15:04:05 MST")
	}
	return scan
}

// GetHome implements GetHome.
func (b *StoreBackend) GetHome(ctx context.Context) (HomeView, error) {
	var hv HomeView
	hv.Scan = b.ScanProgress(ctx)
	hv.SubsonicConfigured = strings.TrimSpace(b.loadDownloaderConfig(ctx).SubsonicURL) != ""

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
	b.cover.mu.Lock()
	defer b.cover.mu.Unlock()
	b.cover.baseURL = u
}
