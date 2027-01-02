package app

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

const (
	// DefaultUploadMaxExtractBytes is the default extracted archive byte budget (16 GiB).
	DefaultUploadMaxExtractBytes int64 = 16 << 30
	// DefaultUploadMaxExtractEntries is the default extracted archive entry count budget.
	DefaultUploadMaxExtractEntries = 10000
	// DefaultUploadMinFreeMiB is the default minimum free disk space required before extraction (1 GiB).
	DefaultUploadMinFreeMiB int64 = 1024
	// DefaultUploadExtractIdleTimeout is the default stall timeout with no progress during extraction.
	DefaultUploadExtractIdleTimeout = 5 * time.Minute
	// DefaultUploadImportTrackTimeout is the default per-track timeout during import.
	DefaultUploadImportTrackTimeout = 60 * time.Second
)

// UploadPipelineConfig holds configurable limits for durable upload extraction and import.
type UploadPipelineConfig struct {
	MaxExtractBytes    int64
	MaxExtractEntries  int
	MinFreeMiB         int64
	ProbeWorkers       int
	ExtractIdleTimeout time.Duration
	ImportTrackTimeout time.Duration
}

// DefaultUploadPipelineConfig returns the default upload pipeline configuration.
func DefaultUploadPipelineConfig() UploadPipelineConfig {
	return UploadPipelineConfig{
		MaxExtractBytes:    DefaultUploadMaxExtractBytes,
		MaxExtractEntries:  DefaultUploadMaxExtractEntries,
		MinFreeMiB:         DefaultUploadMinFreeMiB,
		ProbeWorkers:       min(max(runtime.GOMAXPROCS(0), 1), 4),
		ExtractIdleTimeout: DefaultUploadExtractIdleTimeout,
		ImportTrackTimeout: DefaultUploadImportTrackTimeout,
	}
}

// SetUploadPipelineConfig configures upload extraction/import budgets and worker concurrency.
func (b *StoreBackend) SetUploadPipelineConfig(cfg UploadPipelineConfig) {
	b.mu.Lock()
	b.uploadCfg = cfg
	b.mu.Unlock()
}

func (b *StoreBackend) effectiveUploadConfig() UploadPipelineConfig {
	def := DefaultUploadPipelineConfig()
	if b == nil {
		return def
	}
	b.mu.RLock()
	cfg := b.uploadCfg
	b.mu.RUnlock()
	if cfg.MaxExtractBytes <= 0 {
		cfg.MaxExtractBytes = def.MaxExtractBytes
	}
	if cfg.MaxExtractEntries <= 0 {
		cfg.MaxExtractEntries = def.MaxExtractEntries
	}
	if cfg.MinFreeMiB <= 0 {
		cfg.MinFreeMiB = def.MinFreeMiB
	}
	if cfg.ProbeWorkers <= 0 {
		cfg.ProbeWorkers = def.ProbeWorkers
	}
	if cfg.ExtractIdleTimeout <= 0 {
		cfg.ExtractIdleTimeout = def.ExtractIdleTimeout
	}
	if cfg.ImportTrackTimeout <= 0 {
		cfg.ImportTrackTimeout = def.ImportTrackTimeout
	}
	return cfg
}

// StartUploadExtract enqueues a durable upload_extract job when a queue is attached,
// falling back to a tracked goroutine only when running without a job queue.
func (b *StoreBackend) StartUploadExtract(id string) {
	if b.queue != nil {
		payload := worker.UploadJobPayload{SessionID: id}
		_, err := b.queue.EnqueueIdempotent(b.bgCtxOr(context.Background()), worker.JobKindUploadExtract, payload, "session_id", id, time.Now().UTC())
		if err == nil {
			return
		}
		log.Printf("WARN upload[%s] enqueue upload_extract failed, falling back to tracked goroutine: %v", id, err)
	}
	b.goTracked(context.Background(), func(ctx context.Context) {
		domain.RunSafe("upload extract", func() { b.runUploadExtract(ctx, id) })
	})
}

// RunUploadExtract implements RunUploadExtract.
func (b *StoreBackend) RunUploadExtract(id string) {
	b.runUploadExtract(b.bgCtxOr(context.Background()), id)
}

// RunUploadExtractJob executes a durable upload_extract job.
func (b *StoreBackend) RunUploadExtractJob(ctx context.Context, id string) error {
	return b.runUploadExtractErr(ctx, id)
}

type idleWatchdog struct {
	timeout time.Duration
	timer   *time.Timer
	cancel  context.CancelFunc
	mu      sync.Mutex
	stopped bool
}

func newIdleWatchdog(parent context.Context, timeout time.Duration) (context.Context, *idleWatchdog) {
	ctx, cancel := context.WithCancel(parent)
	w := &idleWatchdog{timeout: timeout, cancel: cancel}
	w.timer = time.AfterFunc(timeout, func() {
		w.mu.Lock()
		stopped := w.stopped
		w.mu.Unlock()
		if !stopped {
			cancel()
		}
	})
	return ctx, w
}

func (w *idleWatchdog) Touch() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.stopped && w.timer != nil {
		w.timer.Reset(w.timeout)
	}
}

func (w *idleWatchdog) Stop() {
	w.mu.Lock()
	w.stopped = true
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	w.cancel()
}

func (b *StoreBackend) runUploadExtract(parent context.Context, id string) {
	_ = b.runUploadExtractErr(parent, id)
}

func (b *StoreBackend) runUploadExtractErr(parent context.Context, id string) error {
	cfg := b.effectiveUploadConfig()
	ctx, dog := newIdleWatchdog(b.bgCtxOr(parent), cfg.ExtractIdleTimeout)
	unreg := b.registerUploadCancel(id, dog.Stop)
	defer unreg()
	defer dog.Stop()

	sessDir := filepath.Join(b.UploadRoot(ctx), id)
	rawDir := filepath.Join(sessDir, "raw")
	extDir := filepath.Join(sessDir, "extracted")
	_ = os.MkdirAll(extDir, 0o755)

	if cfg.MinFreeMiB > 0 {
		if err := tagger.CheckMinFreeSpace(extDir, uint64(cfg.MinFreeMiB)<<20); err != nil {
			b.handleUploadExtractErr(ctx, id, err)
			return err
		}
	}

	b.updateUploadProgressDurable(ctx, id, "extracting", "extracting", "Extracting archive...", 0, 0, 0)
	// Extract any archives found in rawDir using configurable budget; keep raw archive until extraction succeeds.
	budget := &archiveBudget{
		remainingBytes:   cfg.MaxExtractBytes,
		remainingEntries: cfg.MaxExtractEntries,
	}
	if extractErr := extractUploadArchivesWithBudget(rawDir, extDir, budget, dog.Touch); extractErr != nil {
		b.handleUploadExtractErr(ctx, id, extractErr)
		return extractErr
	}
	dog.Touch()

	candidates := collectUploadExtractCandidates(ctx, rawDir, extDir)
	tracks := b.probeUploadCandidatesParallel(ctx, id, candidates, cfg.ProbeWorkers, dog)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	sort.Slice(tracks, func(i, j int) bool {
		if tracks[i].Disc != tracks[j].Disc {
			return tracks[i].Disc < tracks[j].Disc
		}
		if tracks[i].Track != tracks[j].Track {
			return tracks[i].Track < tracks[j].Track
		}
		return tracks[i].RelPath < tracks[j].RelPath
	})

	// Local-only duplicate pre-check against library_tracks (zero MusicBrainz calls).
	b.markUploadDuplicatesLocal(ctx, tracks)

	groups := GroupUploadTracksByAlbum(tracks)
	b.persistExtractedUploadToDB(ctx, id, tracks, groups)

	unlock := LockUploadSession(id)
	if sess, err := b.LoadUploadSession(ctx, id); err == nil {
		sess.Tracks = tracks
		sess.TotalTracks = len(tracks)
		sess.Done = len(tracks)
		sess.Total = len(tracks)
		sess.ETASec = 0
		if len(tracks) == 0 {
			log.Printf("ERROR upload[%s] stage=probe: no supported audio files found", id)
			sess.Status = "error"
			sess.Phase = "error"
			sess.Message = "Probe failed"
			sess.Error = "No supported audio files (.flac, .mp3, .opus, .ogg, .m4a, .wav) found."
		} else {
			sess.AlbumGroups = groups
			sess.Status = "ready"
			sess.Phase = "ready_for_review"
			sess.Message = fmt.Sprintf("Uploaded — ready for review (%d track(s) across %d album(s))", len(tracks), len(sess.AlbumGroups))
			log.Printf("upload[%s] stage=ready_for_review: %s", id, sess.Message)
		}
		_ = b.SaveUploadSession(ctx, sess)
		if b.st != nil && b.st.HasDB() {
			_ = b.st.Uploads().UpsertSession(ctx, uploadSessionToRow(sess, ""))
		}
	}
	unlock()
	return nil
}

type uploadAudioCandidate struct {
	path string
	root string
	rel  string
}

func collectUploadExtractCandidates(ctx context.Context, rawDir, extDir string) []uploadAudioCandidate {
	var cuePaths, rawAudioPaths []string
	for _, root := range []string{rawDir, extDir} {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d == nil {
				return nil //nolint:nilerr // best-effort directory walk
			}
			if d.IsDir() {
				if d.Name() == "__MACOSX" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			if strings.EqualFold(filepath.Ext(p), ".cue") {
				cuePaths = append(cuePaths, p)
			} else if matcher.IsAudioFile(p) {
				rawAudioPaths = append(rawAudioPaths, p)
			}
			return nil
		})
	}
	if len(rawAudioPaths) == 1 && len(cuePaths) >= 1 {
		splitDir := filepath.Join(extDir, "cue-split")
		if split, sErr := worker.SplitCueImage(ctx, "", cuePaths[0], rawAudioPaths[0], splitDir); sErr == nil && len(split) > 0 {
			rawAudioPaths = split
		}
	}
	candidates := make([]uploadAudioCandidate, 0, len(rawAudioPaths))
	for _, p := range rawAudioPaths {
		root := extDir
		rel, err := filepath.Rel(extDir, p)
		if err != nil || !isSubpathRel(rel) {
			root = rawDir
			rel, _ = filepath.Rel(rawDir, p)
		}
		candidates = append(candidates, uploadAudioCandidate{path: p, root: root, rel: filepath.ToSlash(rel)})
	}
	return candidates
}

func (b *StoreBackend) probeUploadCandidatesParallel(ctx context.Context, id string, candidates []uploadAudioCandidate, maxWorkers int, dog *idleWatchdog) []UploadTrackPreview {
	totalCand := len(candidates)
	tracks := make([]UploadTrackPreview, totalCand)
	if totalCand == 0 {
		return tracks
	}
	workers := min(max(1, maxWorkers), totalCand)
	jobs := make(chan int, totalCand)
	var doneCnt, lastCheckpoint atomic.Int64
	startTime := time.Now()
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				c := candidates[idx]
				tracks[idx] = b.InspectUploadedAudio(ctx, c.path, c.root, c.rel)
				done := int(doneCnt.Add(1))
				dog.Touch()
				b.checkpointUploadProbeProgress(ctx, id, done, totalCand, startTime, &lastCheckpoint)
			}
		}()
	}
	for i := range candidates {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return tracks
}

func (b *StoreBackend) checkpointUploadProbeProgress(ctx context.Context, id string, done, total int, startTime time.Time, lastCheckpoint *atomic.Int64) {
	nowNs := time.Now().UnixNano()
	prevNs := lastCheckpoint.Load()
	if done != 1 && done%10 != 0 && done != total && nowNs-prevNs < int64(250*time.Millisecond) {
		return
	}
	if !lastCheckpoint.CompareAndSwap(prevNs, nowNs) && done != total {
		return
	}
	eta := 0
	if elapsed := time.Since(startTime).Seconds(); elapsed > 0 && done > 0 && done < total {
		eta = int((elapsed / float64(done)) * float64(total-done))
	}
	b.updateUploadProgressDurable(ctx, id, "extracting", "probing", fmt.Sprintf("Probing tags (%d/%d)...", done, total), done, total, eta)
}

func (b *StoreBackend) updateUploadProgressDurable(ctx context.Context, id, status, phase, msg string, done, total, etaSec int) {
	b.UpdateUploadSessionProgress(ctx, id, status, msg, done, total)
	if b.st != nil && b.st.HasDB() {
		_ = b.st.Uploads().UpdateSessionProgress(ctx, id, status, phase, msg, done, total, etaSec)
	}
}

func (b *StoreBackend) markUploadDuplicatesLocal(ctx context.Context, tracks []UploadTrackPreview) {
	if b.st == nil || !b.st.HasDB() || len(tracks) == 0 {
		return
	}
	for i := range tracks {
		if domain.IsValidMBID(tracks[i].RecordingMBID) {
			if _, ok, err := b.st.Tracks().FindOwnedByRecording(ctx, tracks[i].RecordingMBID); err == nil && ok {
				tracks[i].Duplicate = true
			}
		}
	}
}

func (b *StoreBackend) persistExtractedUploadToDB(ctx context.Context, id string, tracks []UploadTrackPreview, groups []UploadAlbumGroup) {
	if b.st == nil || !b.st.HasDB() {
		return
	}
	_ = b.st.Uploads().UpsertSession(ctx, store.UploadSessionRow{
		ID:          id,
		Status:      "extracting",
		Phase:       "grouping",
		TotalTracks: len(tracks),
		Total:       len(tracks),
		Done:        len(tracks),
	})
	groupRows := make([]store.UploadAlbumGroupRow, 0, len(groups))
	trackToGroup := make(map[string]string, len(tracks))
	for _, g := range groups {
		groupRows = append(groupRows, store.UploadAlbumGroupRow{
			SessionID:      id,
			GroupKey:       g.Key,
			AlbumTitle:     g.AlbumTitle,
			AlbumArtist:    g.AlbumArtist,
			Year:           g.Year,
			Genres:         g.Genres,
			MultiDisc:      g.MultiDisc,
			ReleaseMBID:    g.ReleaseMBID,
			DuplicateCount: g.DuplicateCount,
			MatchPhase:     g.MatchPhase,
		})
		for _, tr := range g.Tracks {
			trackToGroup[tr.RelPath] = g.Key
		}
	}
	_ = b.st.Uploads().ReplaceAlbumGroups(ctx, id, groupRows)
	trackRows := make([]store.UploadSessionTrackRow, 0, len(tracks))
	for _, tr := range tracks {
		trackRows = append(trackRows, store.UploadSessionTrackRow{
			SessionID:         id,
			GroupKey:          trackToGroup[tr.RelPath],
			RelPath:           tr.RelPath,
			SrcPath:           tr.FullPath,
			Title:             tr.Title,
			Artist:            tr.Artist,
			Album:             tr.Album,
			AlbumArtist:       tr.AlbumArtist,
			DiscNumber:        tr.Disc,
			TrackNumber:       tr.Track,
			Year:              tr.Year,
			Genres:            tr.Genres,
			DurationMS:        tr.DurationMS,
			BitrateKbps:       tr.BitrateKbps,
			BitDepth:          tr.BitDepth,
			SampleRate:        tr.SampleRate,
			SizeBytes:         tr.SizeBytes,
			MtimeNs:           tr.MtimeNs,
			Quality:           tr.Quality,
			ISRC:              tr.ISRC,
			ReleaseMBID:       tr.ReleaseMBID,
			RecordingMBID:     tr.RecordingMBID,
			ReleaseGroupMBID:  tr.ReleaseGroupMBID,
			ReleaseTrackMBID:  tr.ReleaseTrackMBID,
			ArtistMBIDs:       tr.ArtistMBIDs,
			AlbumArtistMBIDs:  tr.AlbumArtistMBIDs,
			DuplicateExisting: tr.Duplicate,
			ImportState:       "pending",
		})
	}
	_ = b.st.Uploads().UpsertSessionTracks(ctx, id, trackRows)
}

func uploadSessionToRow(sess *UploadSession, mode string) store.UploadSessionRow {
	if mode == "" {
		mode = "library"
	}
	source := sess.Source
	if source == "" {
		source = "browser"
	}
	return store.UploadSessionRow{
		ID:                 sess.ID,
		Status:             sess.Status,
		Phase:              sess.Phase,
		Message:            sess.Message,
		LastError:          sess.Error,
		Mode:               mode,
		Source:             source,
		SourcePath:         sess.SourcePath,
		TotalBytes:         sess.TotalBytes,
		ReceivedBytes:      sess.ReceivedBytes,
		Done:               sess.Done,
		Total:              sess.Total,
		ETASec:             sess.ETASec,
		ImportedCount:      sess.ImportedCount,
		TotalTracks:        sess.TotalTracks,
		ResultURL:          sess.ResultURL,
		ResultLabel:        sess.ResultLabel,
		CanRetry:           sess.CanRetry,
		CanImportUnmatched: sess.CanImportUnmatched,
		RetryAt:            sess.RetryAt,
	}
}

// InspectUploadedAudio inspects an uploaded audio file and builds an UploadTrackPreview.
func (b *StoreBackend) InspectUploadedAudio(ctx context.Context, fullPath, _, rel string) UploadTrackPreview {
	var tags tagger.AudioTags
	if b.tagBackend != nil {
		tags, _ = b.tagBackend.ReadTags(ctx, fullPath)
	}
	title := strings.TrimSpace(tags.Title)
	artist := strings.TrimSpace(tags.Artist)
	album := strings.TrimSpace(tags.Album)
	albumArtist := strings.TrimSpace(tags.AlbumArtist)
	trkNum := tags.TrackNumber
	pTrk, pArt, pTit := tagger.ParseAudioFilename(filepath.Base(fullPath))
	pRelArt, pRelAlb, pRelYr, pRelDisc := inferMetadataFromUploadRelPath(rel)
	if trkNum <= 0 && pTrk > 0 {
		trkNum = pTrk
	}
	if title == "" {
		if pTit != "" {
			title = pTit
		} else {
			title = strings.TrimSuffix(filepath.Base(fullPath), filepath.Ext(fullPath))
		}
	}
	if artist == "" && pArt != "" {
		artist = pArt
	}
	if artist == "" && pRelArt != "" {
		artist = pRelArt
	}
	if artist == "" {
		artist = albumArtist
	}
	if albumArtist == "" {
		albumArtist = pRelArt
	}
	if albumArtist == "" {
		albumArtist = artist
	}
	if album == "" {
		if pRelAlb != "" {
			album = pRelAlb
		} else {
			album = "Uploaded Album"
		}
	}
	if artist == "" {
		artist = "Unknown Artist"
	}
	if albumArtist == "" {
		albumArtist = artist
	}
	disc := max(1, tags.DiscNumber)
	if tags.DiscNumber <= 0 && pRelDisc > 0 {
		disc = pRelDisc
	}
	yr := tags.Year
	if yr == 0 && len(tags.Date) >= 4 {
		_, _ = fmt.Sscanf(tags.Date[:4], "%d", &yr)
	}
	if yr == 0 && pRelYr > 0 {
		yr = pRelYr
	}
	qual := string(judge.ClassifyAdvertisedQuality(fullPath, tags.BitrateKbps, tags.BitDepth, tags.SampleRate))
	var sizeBytes, mtimeNs int64
	if info, err := os.Stat(fullPath); err == nil {
		sizeBytes = info.Size()
		mtimeNs = info.ModTime().UnixNano()
	}
	return UploadTrackPreview{
		RelPath:          rel,
		Title:            title,
		Artist:           artist,
		Album:            album,
		AlbumArtist:      albumArtist,
		Disc:             disc,
		Track:            trkNum,
		Year:             yr,
		Genres:           strings.Join(tags.Genres, "; "),
		DurationMS:       tags.DurationMS,
		Quality:          qual,
		ISRC:             strings.TrimSpace(tags.ISRC),
		ReleaseMBID:      domain.NormalizeMBID(tags.ReleaseMBID),
		RecordingMBID:    domain.NormalizeMBID(tags.RecordingMBID),
		ReleaseGroupMBID: domain.NormalizeMBID(tags.ReleaseGroupMBID),
		ReleaseTrackMBID: domain.NormalizeMBID(tags.ReleaseTrackMBID),
		ArtistMBIDs:      normalizeMBIDSlice(tags.ArtistMBIDs),
		AlbumArtistMBIDs: normalizeMBIDSlice(tags.AlbumArtistMBIDs),
		FullPath:         fullPath,
		BitrateKbps:      tags.BitrateKbps,
		BitDepth:         tags.BitDepth,
		SampleRate:       tags.SampleRate,
		SizeBytes:        sizeBytes,
		MtimeNs:          mtimeNs,
	}
}

func normalizeMBIDSlice(vals []string) []string {
	var out []string
	for _, raw := range vals {
		if norm := domain.NormalizeMBID(raw); domain.IsValidMBID(norm) {
			out = append(out, norm)
		}
	}
	return out
}

type archiveBudget struct {
	remainingBytes   int64
	remainingEntries int
}

func newDefaultArchiveBudget() *archiveBudget {
	return &archiveBudget{
		remainingBytes:   DefaultUploadMaxExtractBytes,
		remainingEntries: DefaultUploadMaxExtractEntries,
	}
}

func extractUploadArchivesWithBudget(rawDir, extDir string, budget *archiveBudget, onProgress func()) error {
	if budget == nil {
		budget = newDefaultArchiveBudget()
	}
	var errs []error
	_ = filepath.WalkDir(rawDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr == nil && d != nil {
			if onProgress != nil {
				onProgress()
			}
			return visitUploadArchiveEntry(p, d, extDir, budget, &errs)
		}
		return nil
	})
	return errors.Join(errs...)
}

func stripUploadDiscFolder(dir string) string {
	dir = strings.TrimSpace(filepath.ToSlash(dir))
	if dir == "" || dir == "." {
		return dir
	}
	segs := strings.Split(dir, "/")
	if len(segs) > 0 && reUploadDiscFolder.MatchString(strings.TrimSpace(segs[len(segs)-1])) {
		segs = segs[:len(segs)-1]
	}
	if len(segs) == 0 {
		return "root"
	}
	return strings.Join(segs, "/")
}

func extractZipSafe(zipPath, dstDir string) error {
	return extractZipSafeWithBudget(zipPath, dstDir, newDefaultArchiveBudget())
}

func extractZipSafeWithBudget(zipPath, dstDir string, budget *archiveBudget) error {
	if budget == nil {
		budget = newDefaultArchiveBudget()
	}
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	defer r.Close()
	cleanDst := filepath.Clean(dstDir) + string(os.PathSeparator)
	for _, f := range r.File {
		budget.remainingEntries--
		if budget.remainingEntries < 0 {
			return fmt.Errorf("archive exceeds max entry count")
		}
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		target := filepath.Join(dstDir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanDst) && filepath.Clean(target) != filepath.Clean(dstDir) {
			return fmt.Errorf("illegal zip entry path: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0o755)
			continue
		}
		if budget.remainingBytes <= 0 || f.UncompressedSize64 > uint64(budget.remainingBytes) {
			return fmt.Errorf("archive exceeds max extracted size")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("mkdir zip target: %w", err)
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("open zip entry: %w", err)
		}
		out, err := os.Create(target)
		if err != nil {
			_ = rc.Close()
			return fmt.Errorf("create extracted file: %w", err)
		}
		n, err := io.Copy(out, io.LimitReader(rc, budget.remainingBytes+1))
		closeErr := out.Close()
		_ = rc.Close()
		if err != nil {
			logRemoveErr("upload zip remove", target, os.Remove(target))
			return fmt.Errorf("extract zip entry: %w", err)
		}
		if closeErr != nil {
			logRemoveErr("upload zip remove", target, os.Remove(target))
			return fmt.Errorf("close zip entry: %w", closeErr)
		}
		if n > budget.remainingBytes {
			logRemoveErr("upload zip remove", target, os.Remove(target))
			return fmt.Errorf("archive exceeds max extracted size")
		}
		budget.remainingBytes -= n
	}
	return nil
}

// ExtractTarSafe safely extracts a tar or tar.gz archive into dstDir.
func ExtractTarSafe(tarPath, dstDir string, gz bool) error {
	return ExtractTarSafeWithBudget(tarPath, dstDir, gz, newDefaultArchiveBudget())
}

// ExtractTarSafeWithBudget safely extracts a tar or tar.gz archive into dstDir under a shared byte/entry budget.
func ExtractTarSafeWithBudget(tarPath, dstDir string, gz bool, budget *archiveBudget) error {
	if budget == nil {
		budget = newDefaultArchiveBudget()
	}
	f, err := os.Open(tarPath)
	if err != nil {
		return fmt.Errorf("open tar archive: %w", err)
	}
	defer f.Close()
	var rd io.Reader = f
	if gz {
		gr, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("open gzip reader: %w", err)
		}
		defer gr.Close()
		rd = io.LimitReader(gr, budget.remainingBytes+1)
	}
	tr := tar.NewReader(rd)
	cleanDst := filepath.Clean(dstDir) + string(os.PathSeparator)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}
		budget.remainingEntries--
		if budget.remainingEntries < 0 {
			return fmt.Errorf("archive exceeds max entry count")
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			continue
		}
		target := filepath.Join(dstDir, filepath.FromSlash(hdr.Name))
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanDst) && filepath.Clean(target) != filepath.Clean(dstDir) {
			return fmt.Errorf("illegal tar entry path: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			_ = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			n, err := extractTarRegEntry(tr, target, budget.remainingBytes)
			if err != nil {
				return err
			}
			budget.remainingBytes -= n
		}
	}
	return nil
}

func extractTarRegEntry(tr *tar.Reader, target string, remaining int64) (int64, error) {
	if remaining <= 0 {
		return 0, fmt.Errorf("archive exceeds max extracted size")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, fmt.Errorf("mkdir tar target: %w", err)
	}
	out, err := os.Create(target)
	if err != nil {
		return 0, fmt.Errorf("create extracted tar file: %w", err)
	}
	n, err := io.Copy(out, io.LimitReader(tr, remaining+1))
	closeErr := out.Close()
	if err != nil {
		logRemoveErr("upload tar remove", target, os.Remove(target))
		return 0, fmt.Errorf("extract tar entry: %w", err)
	}
	if closeErr != nil {
		logRemoveErr("upload tar remove", target, os.Remove(target))
		return 0, fmt.Errorf("close tar entry: %w", closeErr)
	}
	if n > remaining {
		logRemoveErr("upload tar remove", target, os.Remove(target))
		return 0, fmt.Errorf("archive exceeds max extracted size")
	}
	return n, nil
}

func logRemoveErr(op, path string, err error) {
	if err != nil && !os.IsNotExist(err) {
		domain.Debugf("%s %s: %v", op, path, err)
	}
}

func (b *StoreBackend) handleUploadExtractErr(ctx context.Context, id string, extractErr error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		log.Printf("ERROR upload[%s] stage=extract: timed out: %v", id, extractErr)
		saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer saveCancel()
		unlock := LockUploadSession(id)
		if sess, err := b.LoadUploadSession(saveCtx, id); err == nil {
			sess.Status = "error"
			sess.Message = "Extract timed out"
			sess.Error = "Extract timed out: please split large archives and retry"
			_ = b.SaveUploadSession(saveCtx, sess)
		}
		unlock()
		return
	}
	if ctx.Err() != nil {
		return
	}
	log.Printf("ERROR upload[%s] stage=extract: %v", id, extractErr)
	unlock := LockUploadSession(id)
	if sess, err := b.LoadUploadSession(ctx, id); err == nil {
		sess.Status = "error"
		sess.Message = "Extract failed"
		sess.Error = fmt.Sprintf("Extract failed: %v", extractErr)
		_ = b.SaveUploadSession(ctx, sess)
	}
	unlock()
}

func extractUploadArchives(rawDir, extDir string) error {
	budget := newDefaultArchiveBudget()
	var errs []error
	_ = filepath.WalkDir(rawDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr == nil && d != nil {
			return visitUploadArchiveEntry(p, d, extDir, budget, &errs)
		}
		return nil
	})
	return errors.Join(errs...)
}

func visitUploadArchiveEntry(p string, d os.DirEntry, extDir string, budget *archiveBudget, errs *[]error) error {
	if d.IsDir() {
		if d.Name() == "__MACOSX" {
			return filepath.SkipDir
		}
		return nil
	}
	if strings.HasPrefix(d.Name(), ".") {
		return nil
	}
	if e := extractSingleUploadArchive(p, extDir, budget); e != nil {
		*errs = append(*errs, e)
	}
	return nil
}

func extractSingleUploadArchive(p, extDir string, budget *archiveBudget) error {
	low := strings.ToLower(p)
	switch {
	case strings.HasSuffix(low, ".zip"):
		return extractZipSafeWithBudget(p, extDir, budget)
	case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz"):
		return ExtractTarSafeWithBudget(p, extDir, true, budget)
	case strings.HasSuffix(low, ".tar"):
		return ExtractTarSafeWithBudget(p, extDir, false, budget)
	case strings.HasSuffix(low, ".rar") || strings.HasSuffix(low, ".7z"):
		return fmt.Errorf("unsupported archive %s: .rar and .7z are not supported directly; please extract locally or re-pack as .zip, .tar, or .tar.gz", filepath.Base(p))
	default:
		return nil
	}
}

var (
	reUploadDiscFolder = regexp.MustCompile(`(?i)^(?:disc|cd|disk)[\s._-]*(\d{1,2})$`)
	reUploadYearToken  = regexp.MustCompile(`(?:^|[\s._-])[\(\[]?((?:19|20)\d{2})[\)\]]?(?:$|[\s._-])`)
)

func inferMetadataFromUploadRelPath(rel string) (artist, album string, year, disc int) {
	dir := filepath.ToSlash(filepath.Dir(filepath.ToSlash(strings.TrimSpace(rel))))
	if dir == "" || dir == "." {
		return "", "", 0, 0
	}
	var segs []string
	for _, seg := range strings.Split(dir, "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == "raw" || seg == "extracted" {
			continue
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return "", "", 0, 0
	}
	if m := reUploadDiscFolder.FindStringSubmatch(segs[len(segs)-1]); len(m) == 2 {
		if d, err := strconv.Atoi(m[1]); err == nil && d > 0 {
			disc = d
		}
		segs = segs[:len(segs)-1]
	}
	if len(segs) == 0 {
		return "", "", 0, disc
	}
	alb := segs[len(segs)-1]
	if len(segs) >= 2 {
		artist = segs[len(segs)-2]
	}
	if m := reUploadYearToken.FindStringSubmatchIndex(alb); len(m) >= 4 {
		if y, err := strconv.Atoi(alb[m[2]:m[3]]); err == nil && y >= 1900 && y <= 2099 {
			year = y
			cleaned := strings.TrimSpace(alb[:m[0]] + " " + alb[m[1]:])
			cleaned = strings.Trim(cleaned, " -._[]()")
			if cleaned != "" {
				alb = cleaned
			}
		}
	}
	if artist == "" {
		if parts := strings.SplitN(alb, " - ", 2); len(parts) == 2 {
			a, b := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			if a != "" && b != "" {
				artist = a
				alb = b
			}
		}
	}
	return artist, alb, year, disc
}
