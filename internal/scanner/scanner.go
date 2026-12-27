// Package scanner walks writable (/music) and read-only (/vg-ost) library trees,
// extracts normalized track metadata, ranks duplicate copies without deleting them,
// and optionally persists indexed rows to PostgreSQL.
package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

var (
	excludedDirs = map[string]bool{
		".git":               true,
		".AppleDouble":       true,
		".Trashes":           true,
		"@eaDir":             true,
		"__MACOSX":           true,
		"#recycle":           true,
		"_fallback":          true,
		"_flows":             true,
		"_playlists":         true,
		"_staging":           true,
		"aurral-weekly-flow": true,
	}
	discTrackRe = regexp.MustCompile(`^(?:[dD](?:isc|isk)?\s*)?([1-9]\d?)-(\d{2,3})(?:[. _-]+|$)`)
	trackOnlyRe = regexp.MustCompile(`^(\d+)(?:[. _-]+|$)`)
	discDirRe   = regexp.MustCompile(`(?i)^(?:(?:disc|disk|cd|part|pt|lp|ディスク)\s*0*(\d{1,2})|side\s*(\d+))$`)
)

// TagReader reads embedded metadata from an audio file on disk.
type TagReader interface {
	ReadTags(ctx context.Context, path string) (tagger.AudioTags, error)
}

// RootConfig defines the writable and read-only directory trees to index.
type RootConfig struct {
	WritableRoots []string
	ReadOnlyRoots []string
}

// ScannedTrack represents one indexed audio file ready for DB upsert or duplicate ranking.
type ScannedTrack struct {
	Path             string
	Filename         string
	ReleaseMBID      string
	RecordingMBID    string
	ArtistCredit     string
	AlbumArtist      string
	AlbumTitle       string
	TrackTitle       string
	DiscNumber       int
	TrackNumber      int
	DurationMS       int
	ReadOnly         bool
	Tier             judge.QualityTier
	BitrateKbps      int
	BitDepth         int
	SampleRate       int
	SizeBytes        int64
	MtimeNs          int64
	Genres           []string
	Year             int
	ReleaseGroupMBID string
	ReleaseTrackMBID string
	CreditedArtists  []string
	FromSnapshot     bool `json:"-"`
}

// ListingFile builds a judge.ListingFile with Path and Filename always populated
// so duplicate quality ranking never hits the empty-path fallback.
func (t ScannedTrack) ListingFile() judge.ListingFile {
	name := t.Filename
	if name == "" {
		name = filepath.Base(t.Path)
	}
	return judge.ListingFile{
		Path:        t.Path,
		Filename:    name,
		BitrateKbps: t.BitrateKbps,
		BitDepth:    t.BitDepth,
		SampleRate:  t.SampleRate,
	}
}

// DuplicateCopy describes one lower-ranked duplicate copy of a track.
// Scans never delete files automatically; Removable is false for read-only (/vg-ost) files.
type DuplicateCopy struct {
	Track     ScannedTrack
	Tier      judge.QualityTier
	Removable bool
	Reason    string
}

// DuplicateGroup groups all copies sharing a RecordingMBID or {Album, Disc, Track} key.
type DuplicateGroup struct {
	Key        string
	Keep       ScannedTrack
	KeepTier   judge.QualityTier
	Duplicates []DuplicateCopy
}

// ScanError records a non-fatal per-file error encountered during a library walk.
type ScanError struct {
	Path   string
	Err    error
	IsWalk bool
}

// ScanResult holds the complete output of a library scan.
type ScanResult struct {
	Tracks                 []ScannedTrack
	Duplicates             []DuplicateGroup
	CrossReleaseDuplicates []DuplicateGroup
	SkippedNonAudio        int
	SkippedDirs            int
	Errors                 []ScanError
}

// DefaultScanConcurrency is the default worker count for ffprobe/metadata inspection.
const (
	DefaultScanConcurrency = 2
	defaultInterBatchPause = 50 * time.Millisecond
	defaultAutoBatchSize   = 100
)

// Scanner walks library trees and detects duplicate copies without mutating files.
type Scanner struct {
	mu           sync.RWMutex
	scanRunMu    sync.RWMutex
	roots        RootConfig
	guard        *tagger.PathGuard
	reader       TagReader
	profile      judge.QualityProfile
	artistLookup matcher.ArtistLookup
	existing     map[string]store.TrackFileSnapshot
	dirCache     map[string]dirCacheEntry
	concurrency  int
	batchPause   time.Duration
}

type dirCacheEntry struct {
	mtimeNs    int64
	hasSubdirs bool
}

type dirWalkState struct {
	dirSnaps      map[string][]store.TrackFileSnapshot
	prevDirCache  map[string]dirCacheEntry
	nextDirCache  map[string]dirCacheEntry
	dirHasSubdirs map[string]bool
}

type scanCandidate struct {
	absPath   string
	root      string
	readOnly  bool
	sizeBytes int64
	mtimeNs   int64
}

// LockScan serializes full/incremental library scan runs across UI and worker callers.
func (s *Scanner) LockScan() { s.scanRunMu.Lock() }

// UnlockScan releases the scan serialization lock.
func (s *Scanner) UnlockScan() { s.scanRunMu.Unlock() }

// RLockMutation acquires a shared read lock so filesystem mutations (promote, organize,
// upload, delete) can run concurrently with each other but never overlap with a scan.
func (s *Scanner) RLockMutation() func() {
	if s == nil {
		return func() {}
	}
	s.scanRunMu.RLock()
	return s.scanRunMu.RUnlock
}

// SetRoots updates the writable and read-only library roots on the scanner.
func (s *Scanner) SetRoots(roots RootConfig) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.roots = roots
	s.guard = tagger.NewPathGuard(roots.WritableRoots, roots.ReadOnlyRoots)
	s.dirCache = nil
	s.mu.Unlock()
}

// Roots returns a copy of the configured writable and read-only roots.
func (s *Scanner) Roots() RootConfig {
	if s == nil {
		return RootConfig{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return RootConfig{
		WritableRoots: append([]string(nil), s.roots.WritableRoots...),
		ReadOnlyRoots: append([]string(nil), s.roots.ReadOnlyRoots...),
	}
}

// New constructs a Scanner for roots using reader for metadata extraction.
func New(roots RootConfig, reader TagReader) *Scanner {
	return &Scanner{
		roots:   roots,
		guard:   tagger.NewPathGuard(roots.WritableRoots, roots.ReadOnlyRoots),
		reader:  reader,
		profile: judge.DefaultQualityProfile(),
	}
}

// WithQualityProfile overrides the quality profile used when ranking duplicate copies.
func (s *Scanner) WithQualityProfile(profile judge.QualityProfile) *Scanner {
	s.mu.Lock()
	s.profile = profile
	s.mu.Unlock()
	return s
}

// WithArtistLookup configures a canonical local/MusicBrainz artist lookup used by
// multi-artist splitting during scans.
func (s *Scanner) WithArtistLookup(lookup matcher.ArtistLookup) *Scanner {
	s.mu.Lock()
	s.artistLookup = lookup
	s.mu.Unlock()
	return s
}

// WithExistingTracks configures cached DB file size/mtime snapshots for incremental rescans.
func (s *Scanner) WithExistingTracks(snapshots map[string]store.TrackFileSnapshot) *Scanner {
	s.mu.Lock()
	s.existing = snapshots
	if len(snapshots) == 0 {
		s.dirCache = nil
	}
	s.mu.Unlock()
	return s
}

// InvalidateDirCache clears cached folder-mtime entries so the next scan walks all directories.
func (s *Scanner) InvalidateDirCache() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.dirCache = nil
	s.mu.Unlock()
}

// WithConcurrency overrides the worker concurrency for metadata inspection (default 2, max 16).
func (s *Scanner) WithConcurrency(n int) *Scanner {
	s.mu.Lock()
	s.concurrency = n
	s.mu.Unlock()
	return s
}

// Concurrency returns the effective scan worker concurrency.
func (s *Scanner) Concurrency() int {
	if s == nil {
		return DefaultScanConcurrency
	}
	s.mu.RLock()
	n := s.concurrency
	s.mu.RUnlock()
	if n <= 0 {
		return DefaultScanConcurrency
	}
	if n > 16 {
		return 16
	}
	return n
}

// WithBatchPause overrides the inter-batch pacing delay during progressive scans.
func (s *Scanner) WithBatchPause(d time.Duration) *Scanner {
	s.mu.Lock()
	s.batchPause = d
	s.mu.Unlock()
	return s
}

// Scan walks all configured writable and read-only roots, indexes audio files
// matching matcher.IsAudioFile, and flags duplicate copies for explicit user review.
func (s *Scanner) Scan(ctx context.Context) (ScanResult, error) {
	return s.ScanProgressive(ctx, 0, nil)
}

// ScanProgressive walks all configured roots and inspects candidates in bounded chunks,
// invoking onBatch after each chunk so large libraries can be persisted incrementally.
func (s *Scanner) ScanProgressive(ctx context.Context, batchSize int, onBatch func(context.Context, []ScannedTrack) error) (ScanResult, error) {
	s.mu.RLock()
	roots := s.roots
	guard := s.guard
	profile := s.profile
	artistLookup := s.artistLookup
	existing := s.existing
	prevDirCache := make(map[string]dirCacheEntry, len(s.dirCache))
	for k, v := range s.dirCache {
		prevDirCache[k] = v
	}
	batchPause := s.batchPause
	s.mu.RUnlock()
	if batchPause == 0 {
		batchPause = defaultInterBatchPause
	}

	ws := &dirWalkState{
		dirSnaps:      groupSnapshotsByDir(existing),
		prevDirCache:  prevDirCache,
		nextDirCache:  make(map[string]dirCacheEntry, len(prevDirCache)),
		dirHasSubdirs: make(map[string]bool),
	}

	var res ScanResult
	seenPaths := make(map[string]bool)
	var candidates []scanCandidate
	for _, root := range roots.WritableRoots {
		if err := s.scanRoot(ctx, root, false, guard, seenPaths, ws, &candidates, &res); err != nil {
			return res, err
		}
	}
	for _, root := range roots.ReadOnlyRoots {
		if err := s.scanRoot(ctx, root, true, guard, seenPaths, ws, &candidates, &res); err != nil {
			return res, err
		}
	}

	for dir, has := range ws.dirHasSubdirs {
		if entry, ok := ws.nextDirCache[dir]; ok {
			entry.hasSubdirs = has
			ws.nextDirCache[dir] = entry
		}
	}
	s.mu.Lock()
	s.dirCache = ws.nextDirCache
	s.mu.Unlock()

	if batchSize <= 0 {
		batchSize = defaultAutoBatchSize
	}
	if err := s.scanCandidateBatches(ctx, candidates, batchSize, existing, artistLookup, batchPause, onBatch, &res); err != nil {
		return res, err
	}

	res.Duplicates = findDuplicates(res.Tracks, profile)
	res.CrossReleaseDuplicates = findCrossReleaseDuplicates(res.Tracks, profile)
	domain.Debugf("scanner: walk complete rw_roots=%d ro_roots=%d candidates=%d skipped_dirs=%d tracks=%d errs=%d dupes=%d cross_dupes=%d", len(roots.WritableRoots), len(roots.ReadOnlyRoots), len(candidates), res.SkippedDirs, len(res.Tracks), len(res.Errors), len(res.Duplicates), len(res.CrossReleaseDuplicates))
	return res, nil
}

func (s *Scanner) scanCandidateBatches(
	ctx context.Context,
	candidates []scanCandidate,
	batchSize int,
	existing map[string]store.TrackFileSnapshot,
	artistLookup matcher.ArtistLookup,
	batchPause time.Duration,
	onBatch func(context.Context, []ScannedTrack) error,
	res *ScanResult,
) error {
	if len(candidates) == 0 {
		return nil
	}
	res.Tracks = make([]ScannedTrack, 0, len(candidates))
	for start := 0; start < len(candidates); start += batchSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(start+batchSize, len(candidates))
		chunkTracks, chunkErrs := s.inspectCandidatesParallel(ctx, candidates[start:end], existing, artistLookup)
		res.Tracks = append(res.Tracks, chunkTracks...)
		res.Errors = append(res.Errors, chunkErrs...)
		if err := ctx.Err(); err != nil {
			return err
		}
		if onBatch != nil && len(chunkTracks) > 0 {
			if err := onBatch(ctx, chunkTracks); err != nil {
				return err
			}
		}
		if end < len(candidates) && batchPause > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(batchPause):
			}
		}
	}
	return nil
}

func (s *Scanner) scanRoot(ctx context.Context, root string, defaultReadOnly bool, guard *tagger.PathGuard, seenPaths map[string]bool, ws *dirWalkState, candidates *[]scanCandidate, res *ScanResult) error {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return nil
	}
	info, err := os.Stat(trimmed)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat root %s: %w", trimmed, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("library root %s is not a directory", trimmed)
	}
	walkRoot := trimmed
	if resolved, rErr := filepath.EvalSymlinks(trimmed); rErr == nil {
		walkRoot = resolved
	}

	if err := filepath.WalkDir(walkRoot, func(entryPath string, d fs.DirEntry, walkErr error) error {
		return s.visitScanEntry(ctx, walkRoot, entryPath, d, walkErr, defaultReadOnly, guard, seenPaths, ws, candidates, res)
	}); err != nil {
		return fmt.Errorf("walk %s: %w", trimmed, err)
	}
	return nil
}

func (s *Scanner) visitScanEntry(
	ctx context.Context,
	root string,
	entryPath string,
	d fs.DirEntry,
	walkErr error,
	defaultReadOnly bool,
	guard *tagger.PathGuard,
	seenPaths map[string]bool,
	ws *dirWalkState,
	candidates *[]scanCandidate,
	res *ScanResult,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch {
	case walkErr != nil:
		res.Errors = append(res.Errors, ScanError{Path: entryPath, Err: walkErr, IsWalk: true})
	case d.IsDir():
		return visitScanDir(root, entryPath, d, defaultReadOnly, guard, seenPaths, ws, candidates, res)
	case isRegularAudioTarget(entryPath, d):
		s.recordScannedAudio(entryPath, root, d, defaultReadOnly, guard, seenPaths, candidates)
	case isRegularEntry(entryPath, d):
		res.SkippedNonAudio++
	}
	return nil
}

func visitScanDir(
	root, entryPath string,
	d fs.DirEntry,
	defaultReadOnly bool,
	guard *tagger.PathGuard,
	seenPaths map[string]bool,
	ws *dirWalkState,
	candidates *[]scanCandidate,
	res *ScanResult,
) error {
	if entryPath != root && isExcludedDir(d.Name()) {
		return filepath.SkipDir
	}
	if ws == nil || entryPath == root {
		return nil
	}
	absDir, err := filepath.Abs(entryPath)
	if err != nil {
		absDir = filepath.Clean(entryPath)
	}
	ws.dirHasSubdirs[filepath.Dir(absDir)] = true
	if info, iErr := d.Info(); iErr == nil {
		dirMtime := info.ModTime().UnixNano()
		if prev, ok := ws.prevDirCache[absDir]; ok && !prev.hasSubdirs && prev.mtimeNs == dirMtime {
			if snaps := ws.dirSnaps[absDir]; len(snaps) > 0 && dirSnapshotsUnchanged(snaps) {
				appendCachedDirCandidates(snaps, root, defaultReadOnly, guard, seenPaths, candidates)
				ws.nextDirCache[absDir] = prev
				res.SkippedDirs++
				return filepath.SkipDir
			}
		}
		ws.nextDirCache[absDir] = dirCacheEntry{mtimeNs: dirMtime}
	}
	return nil
}

func dirSnapshotsUnchanged(snaps []store.TrackFileSnapshot) bool {
	for _, snap := range snaps {
		info, err := os.Stat(snap.Path)
		if err != nil || info.IsDir() {
			return false
		}
		if info.Size() != snap.SizeBytes || info.ModTime().UnixNano() != snap.MtimeNs {
			return false
		}
	}
	return true
}

func groupSnapshotsByDir(existing map[string]store.TrackFileSnapshot) map[string][]store.TrackFileSnapshot {
	if len(existing) == 0 {
		return nil
	}
	out := make(map[string][]store.TrackFileSnapshot)
	for path, snap := range existing {
		dir := filepath.Dir(filepath.Clean(path))
		out[dir] = append(out[dir], snap)
	}
	return out
}

func appendCachedDirCandidates(
	snaps []store.TrackFileSnapshot,
	root string,
	defaultReadOnly bool,
	guard *tagger.PathGuard,
	seenPaths map[string]bool,
	candidates *[]scanCandidate,
) {
	for _, snap := range snaps {
		absPath := filepath.Clean(snap.Path)
		if seenPaths[absPath] {
			continue
		}
		seenPaths[absPath] = true
		readOnly := defaultReadOnly
		if !readOnly && guard != nil {
			if ro, err := guard.IsReadOnlyPath(absPath); err == nil && ro {
				readOnly = true
			}
		}
		*candidates = append(*candidates, scanCandidate{
			absPath:   absPath,
			root:      root,
			readOnly:  readOnly,
			sizeBytes: snap.SizeBytes,
			mtimeNs:   snap.MtimeNs,
		})
	}
}

func (s *Scanner) recordScannedAudio(
	entryPath, root string,
	d fs.DirEntry,
	defaultReadOnly bool,
	guard *tagger.PathGuard,
	seenPaths map[string]bool,
	candidates *[]scanCandidate,
) {
	absPath, err := filepath.Abs(entryPath)
	if err != nil {
		absPath = filepath.Clean(entryPath)
	}
	if seenPaths[absPath] {
		return
	}
	seenPaths[absPath] = true

	readOnly := defaultReadOnly
	if !readOnly && guard != nil {
		if ro, err := guard.IsReadOnlyPath(absPath); err == nil && ro {
			readOnly = true
		}
	}
	var sz, mt int64
	if d != nil && d.Type()&fs.ModeSymlink == 0 {
		if info, iErr := d.Info(); iErr == nil {
			sz = info.Size()
			mt = info.ModTime().UnixNano()
		}
	}
	*candidates = append(*candidates, scanCandidate{
		absPath: absPath, root: root, readOnly: readOnly, sizeBytes: sz, mtimeNs: mt,
	})
}

func (s *Scanner) inspectCandidatesParallel(
	ctx context.Context,
	candidates []scanCandidate,
	existing map[string]store.TrackFileSnapshot,
	artistLookup matcher.ArtistLookup,
) ([]ScannedTrack, []ScanError) {
	if len(candidates) == 0 {
		return nil, nil
	}
	tracks := make([]ScannedTrack, len(candidates))
	scanErrs := make([]*ScanError, len(candidates))
	workers := min(s.Concurrency(), len(candidates))

	jobs := make(chan int, len(candidates))
	for i := range candidates {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				cand := candidates[idx]
				tr, sErr := s.inspectCandidate(ctx, cand, existing, artistLookup)
				tracks[idx] = tr
				scanErrs[idx] = sErr
			}
		}()
	}
	wg.Wait()

	var nonEmpty []ScannedTrack
	for _, tr := range tracks {
		if strings.TrimSpace(tr.Path) != "" {
			nonEmpty = append(nonEmpty, tr)
		}
	}
	var errs []ScanError
	for _, se := range scanErrs {
		if se != nil {
			errs = append(errs, *se)
		}
	}
	return nonEmpty, errs
}

func (s *Scanner) inspectCandidate(
	ctx context.Context,
	cand scanCandidate,
	existing map[string]store.TrackFileSnapshot,
	artistLookup matcher.ArtistLookup,
) (ScannedTrack, *ScanError) {
	sizeBytes, mtimeNs := cand.sizeBytes, cand.mtimeNs
	if sizeBytes == 0 && mtimeNs == 0 {
		if info, err := os.Stat(cand.absPath); err == nil {
			sizeBytes = info.Size()
			mtimeNs = info.ModTime().UnixNano()
		}
	}
	if sizeBytes > 0 && mtimeNs > 0 {
		if snap, ok := existing[cand.absPath]; ok && snap.SizeBytes == sizeBytes && snap.MtimeNs == mtimeNs {
			return scannedTrackFromSnapshot(ctx, snap, cand.readOnly, artistLookup), nil
		}
	}
	return s.inspectFile(ctx, cand.absPath, cand.root, cand.readOnly, sizeBytes, mtimeNs, artistLookup)
}

func scannedTrackFromSnapshot(ctx context.Context, snap store.TrackFileSnapshot, readOnly bool, artistLookup matcher.ArtistLookup) ScannedTrack {
	filename := filepath.Base(snap.Path)
	tier := judge.ClassifyAdvertisedQuality(snap.Path, snap.BitrateKbps, snap.BitDepth, snap.SampleRate)
	var genres []string
	for _, g := range strings.Split(snap.Genres, ";") {
		if t := strings.TrimSpace(g); t != "" {
			genres = append(genres, t)
		}
	}
	var credited []string
	if strings.TrimSpace(snap.ArtistCredit) != "" {
		credited = matcher.SplitCreditedArtists(matcher.WithSplitterDebugLog(ctx), snap.ArtistCredit, nil, nil, artistLookup)
	}
	return ScannedTrack{
		Path:             snap.Path,
		Filename:         filename,
		ReleaseMBID:      snap.ReleaseMBID,
		RecordingMBID:    snap.RecordingMBID,
		ArtistCredit:     snap.ArtistCredit,
		AlbumArtist:      snap.AlbumArtist,
		AlbumTitle:       snap.AlbumTitle,
		TrackTitle:       snap.TrackTitle,
		DiscNumber:       snap.DiscNumber,
		TrackNumber:      snap.TrackNumber,
		DurationMS:       snap.DurationMS,
		ReadOnly:         readOnly,
		Tier:             tier,
		BitrateKbps:      snap.BitrateKbps,
		BitDepth:         snap.BitDepth,
		SampleRate:       snap.SampleRate,
		SizeBytes:        snap.SizeBytes,
		MtimeNs:          snap.MtimeNs,
		Genres:           genres,
		Year:             snap.Year,
		ReleaseGroupMBID: snap.ReleaseGroupMBID,
		ReleaseTrackMBID: snap.ReleaseTrackMBID,
		CreditedArtists:  credited,
		FromSnapshot:     true,
	}
}

func isRegularEntry(entryPath string, d fs.DirEntry) bool {
	if d.Type()&fs.ModeSymlink != 0 {
		targetInfo, statErr := os.Stat(entryPath)
		return statErr == nil && targetInfo.Mode().IsRegular()
	}
	return d.Type().IsRegular()
}

func isRegularAudioTarget(entryPath string, d fs.DirEntry) bool {
	if strings.HasPrefix(d.Name(), ".") {
		return false
	}
	return isRegularEntry(entryPath, d) && matcher.IsAudioFile(entryPath)
}

func (s *Scanner) inspectFile(ctx context.Context, filePath, rootPath string, readOnly bool, sizeBytes, mtimeNs int64, artistLookup matcher.ArtistLookup) (ScannedTrack, *ScanError) {
	var tags tagger.AudioTags
	var scanErr *ScanError
	if s.reader != nil {
		var err error
		tags, err = s.reader.ReadTags(ctx, filePath)
		if err != nil {
			scanErr = &ScanError{Path: filePath, Err: err}
		}
	}

	fbArtist, fbAlbum, fbTitle, fbDisc, fbTrack := readPathFallback(filePath, rootPath)

	artist := strings.TrimSpace(tags.Artist)
	if tagger.IsMissingTagValue("artist", artist) {
		artist = strings.TrimSpace(tags.AlbumArtist)
	}
	if tagger.IsMissingTagValue("artist", artist) {
		artist = fbArtist
	}

	rawAlbumArtist := strings.TrimSpace(tags.AlbumArtist)
	albumArtist := rawAlbumArtist
	var creditedArtists []string
	if tagger.IsMissingTagValue("albumArtist", albumArtist) {
		creditedArtists = matcher.SplitCreditedArtists(ctx, tags.Artist, tags.Artists, nil, artistLookup)
		if len(creditedArtists) > 0 {
			albumArtist = creditedArtists[0]
		} else {
			albumArtist = artist
		}
	} else if len(tags.Artists) > 1 {
		creditedArtists = matcher.SplitCreditedArtists(ctx, tags.Artist, tags.Artists, nil, artistLookup)
	}

	album := strings.TrimSpace(tags.Album)
	if tagger.IsMissingTagValue("album", album) {
		album = fbAlbum
	}

	title := strings.TrimSpace(tags.Title)
	if title == "" {
		title = fbTitle
	}

	disc := tags.DiscNumber
	if disc <= 0 {
		disc = fbDisc
	}
	if disc <= 0 {
		disc = 1
	}

	trackNum := tags.TrackNumber
	if trackNum <= 0 {
		trackNum = fbTrack
	}

	filename := filepath.Base(filePath)
	lf := judge.ListingFile{
		Path:        filePath,
		Filename:    filename,
		BitrateKbps: tags.BitrateKbps,
		BitDepth:    tags.BitDepth,
		SampleRate:  tags.SampleRate,
	}
	tier := judge.ClassifyAdvertisedQuality(lf.Path, lf.BitrateKbps, lf.BitDepth, lf.SampleRate)

	return ScannedTrack{
		Path:             filePath,
		Filename:         filename,
		ReleaseMBID:      domain.NormalizeMBID(tags.ReleaseMBID),
		RecordingMBID:    domain.NormalizeMBID(tags.RecordingMBID),
		ArtistCredit:     artist,
		AlbumArtist:      albumArtist,
		AlbumTitle:       album,
		TrackTitle:       title,
		DiscNumber:       disc,
		TrackNumber:      trackNum,
		DurationMS:       tags.DurationMS,
		ReadOnly:         readOnly,
		Tier:             tier,
		BitrateKbps:      tags.BitrateKbps,
		BitDepth:         tags.BitDepth,
		SampleRate:       tags.SampleRate,
		SizeBytes:        sizeBytes,
		MtimeNs:          mtimeNs,
		Genres:           append([]string(nil), tags.Genres...),
		Year:             parseTagYear(tags.Year, tags.Date),
		ReleaseGroupMBID: domain.NormalizeMBID(tags.ReleaseGroupMBID),
		ReleaseTrackMBID: domain.NormalizeMBID(tags.ReleaseTrackMBID),
		CreditedArtists:  creditedArtists,
	}, scanErr
}

func toStoreScannedTracks(tracks []ScannedTrack) []store.ScannedTrackInput {
	out := make([]store.ScannedTrackInput, 0, len(tracks))
	for _, tr := range tracks {
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(tr.Path)), ".")
		sz := tr.SizeBytes
		mt := tr.MtimeNs
		if sz == 0 || mt == 0 {
			if info, err := os.Stat(tr.Path); err == nil {
				sz = info.Size()
				mt = info.ModTime().UnixNano()
			}
		}
		out = append(out, store.ScannedTrackInput{
			Path:             tr.Path,
			ReleaseMBID:      tr.ReleaseMBID,
			RecordingMBID:    tr.RecordingMBID,
			ArtistCredit:     tr.ArtistCredit,
			AlbumArtist:      tr.AlbumArtist,
			AlbumTitle:       tr.AlbumTitle,
			TrackTitle:       tr.TrackTitle,
			DiscNumber:       tr.DiscNumber,
			TrackNumber:      tr.TrackNumber,
			DurationMS:       tr.DurationMS,
			ReadOnly:         tr.ReadOnly,
			Format:           ext,
			BitrateKbps:      tr.BitrateKbps,
			BitDepth:         tr.BitDepth,
			SampleRate:       tr.SampleRate,
			SizeBytes:        sz,
			MtimeNs:          mt,
			Genres:           strings.Join(tr.Genres, "; "),
			ReleaseGroupMBID: tr.ReleaseGroupMBID,
			ReleaseTrackMBID: tr.ReleaseTrackMBID,
			Year:             tr.Year,
		})
	}
	return out
}

// PersistTracks upserts scanned tracks into library_tracks, preserving read_only status.
func filterDirtyTracks(tracks []ScannedTrack) []ScannedTrack {
	dirty := make([]ScannedTrack, 0, len(tracks))
	for _, tr := range tracks {
		if !tr.FromSnapshot {
			dirty = append(dirty, tr)
		}
	}
	return dirty
}

// PersistTracks upserts new or modified scanned tracks into PostgreSQL, skipping unchanged snapshots.
func PersistTracks(ctx context.Context, st *store.Store, tracks []ScannedTrack) error {
	if !st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	dirty := filterDirtyTracks(tracks)
	if len(dirty) == 0 {
		return nil
	}
	return st.Tracks().PersistScannedTracks(ctx, toStoreScannedTracks(dirty))
}

// PruneMissingTracksForRoots scopes pruning per-root and skips any root that yielded
// 0 tracks during the scan, preventing an unmounted secondary root from wiping its DB rows.
func PruneMissingTracksForRoots(ctx context.Context, st *store.Store, roots []string, scanned []ScannedTrack) (int64, error) {
	return PruneMissingTracksForRootsExcluding(ctx, st, roots, scanned, nil)
}

// PruneMissingTracksForRootsExcluding scopes pruning per-root while skipping any
// subdirectory prefixes that experienced transient walk errors during the scan.
func PruneMissingTracksForRootsExcluding(ctx context.Context, st *store.Store, roots []string, scanned []ScannedTrack, skipPrefixes []string) (int64, error) {
	if !st.HasDB() {
		return 0, fmt.Errorf("store is nil")
	}
	if len(scanned) == 0 {
		return 0, nil
	}
	if len(roots) == 0 {
		return PruneMissingTracks(ctx, st, scanned)
	}
	var total int64
	for _, rawRoot := range roots {
		trimmedRoot := strings.TrimSpace(rawRoot)
		if trimmedRoot == "" {
			continue
		}
		root := filepath.Clean(trimmedRoot)
		if absRoot, err := filepath.Abs(root); err == nil {
			root = absRoot
		}
		if resolvedRoot, err := filepath.EvalSymlinks(root); err == nil {
			root = filepath.Clean(resolvedRoot)
		}
		if root == "" || root == "." {
			continue
		}
		prefix := root + string(filepath.Separator)
		var rootPaths []string
		seen := make(map[string]bool)
		for _, tr := range scanned {
			if tr.Path == "" || seen[tr.Path] {
				continue
			}
			if tr.Path == root || strings.HasPrefix(tr.Path, prefix) {
				seen[tr.Path] = true
				rootPaths = append(rootPaths, tr.Path)
			}
		}
		if len(rootPaths) == 0 {
			continue
		}
		var rootSkips []string
		for _, sp := range skipPrefixes {
			cleanSP := filepath.Clean(strings.TrimSpace(sp))
			if cleanSP == root || strings.HasPrefix(cleanSP, prefix) {
				rootSkips = append(rootSkips, cleanSP)
			}
		}
		n, err := st.Tracks().PruneMissingTracksForRootExcluding(ctx, root, rootPaths, rootSkips)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// PruneMissingTracks removes library_tracks and library_track_meta rows whose paths
// were not observed in a full scan.
func PruneMissingTracks(ctx context.Context, st *store.Store, scanned []ScannedTrack) (int64, error) {
	if !st.HasDB() {
		return 0, fmt.Errorf("store is nil")
	}
	if len(scanned) == 0 {
		return 0, nil
	}
	paths := make([]string, 0, len(scanned))
	seen := make(map[string]bool, len(scanned))
	for _, tr := range scanned {
		if tr.Path == "" || seen[tr.Path] {
			continue
		}
		seen[tr.Path] = true
		paths = append(paths, tr.Path)
	}
	return st.Tracks().PruneMissingTracks(ctx, paths)
}

// PersistTrackMeta upserts extended metadata (format, quality, genres, album_artist, year, MBIDs).
func PersistTrackMeta(ctx context.Context, st *store.Store, tracks []ScannedTrack) error {
	if !st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	dirty := filterDirtyTracks(tracks)
	if len(dirty) == 0 {
		return nil
	}
	return st.Tracks().PersistScannedTrackMeta(ctx, toStoreScannedTracks(dirty))
}

// findDuplicates groups tracks strictly by RecordingMBID or {AlbumKey, DiscNumber, TrackNumber}
// (never by title alone) and ranks copies via judge.ListingFile quality tiers.
func findDuplicates(tracks []ScannedTrack, profile judge.QualityProfile) []DuplicateGroup {
	groups := make(map[string][]ScannedTrack)
	var keys []string

	for _, tr := range tracks {
		key := duplicateKey(tr)
		if key == "" {
			continue
		}
		if _, exists := groups[key]; !exists {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], tr)
	}
	return buildDuplicateGroups(keys, groups, profile, false)
}

func findCrossReleaseDuplicates(tracks []ScannedTrack, profile judge.QualityProfile) []DuplicateGroup {
	groups := make(map[string][]ScannedTrack)
	scopes := make(map[string]map[string]bool)
	var keys []string

	for _, tr := range tracks {
		if !domain.IsValidMBID(tr.RecordingMBID) {
			continue
		}
		key := "shared:" + tr.RecordingMBID
		sc := withinReleaseScope(tr)
		if sc == "" {
			sc = tr.Path
		}
		if _, exists := groups[key]; !exists {
			keys = append(keys, key)
			scopes[key] = make(map[string]bool)
		}
		scopes[key][sc] = true
		groups[key] = append(groups[key], tr)
	}
	filteredKeys := keys[:0]
	for _, k := range keys {
		if len(scopes[k]) > 1 {
			filteredKeys = append(filteredKeys, k)
		}
	}
	return buildDuplicateGroups(filteredKeys, groups, profile, true)
}

func buildDuplicateGroups(keys []string, groups map[string][]ScannedTrack, profile judge.QualityProfile, crossRelease bool) []DuplicateGroup {
	sort.Strings(keys)
	var result []DuplicateGroup
	for _, key := range keys {
		copies := append([]ScannedTrack(nil), groups[key]...)
		if len(copies) < 2 {
			continue
		}

		sort.SliceStable(copies, func(i, j int) bool {
			li := copies[i].ListingFile()
			lj := copies[j].ListingFile()
			ti := judge.ClassifyAdvertisedQuality(li.Path, li.BitrateKbps, li.BitDepth, li.SampleRate)
			tj := judge.ClassifyAdvertisedQuality(lj.Path, lj.BitrateKbps, lj.BitDepth, lj.SampleRate)
			if cmp := judge.CompareQuality(ti, tj, profile); cmp != 0 {
				return cmp < 0
			}
			// Prefer keeping read-only /vg-ost copies when quality is tied so writable copies are flagged instead.
			if copies[i].ReadOnly != copies[j].ReadOnly {
				return copies[i].ReadOnly
			}
			return copies[i].Path < copies[j].Path
		})

		keep := copies[0]
		keepLF := keep.ListingFile()
		keepTier := judge.ClassifyAdvertisedQuality(keepLF.Path, keepLF.BitrateKbps, keepLF.BitDepth, keepLF.SampleRate)

		dups := make([]DuplicateCopy, 0, len(copies)-1)
		for _, extra := range copies[1:] {
			extraLF := extra.ListingFile()
			extraTier := judge.ClassifyAdvertisedQuality(extraLF.Path, extraLF.BitrateKbps, extraLF.BitDepth, extraLF.SampleRate)
			reason := duplicateCopyReason(extra, crossRelease)
			dups = append(dups, DuplicateCopy{
				Track:     extra,
				Tier:      extraTier,
				Removable: !extra.ReadOnly,
				Reason:    reason,
			})
		}

		result = append(result, DuplicateGroup{
			Key:        key,
			Keep:       keep,
			KeepTier:   keepTier,
			Duplicates: dups,
		})
	}
	return result
}

func duplicateCopyReason(extra ScannedTrack, crossRelease bool) string {
	if extra.ReadOnly {
		return "Duplicate inside read-only root; never auto-deleted or modified."
	}
	if crossRelease {
		alb := strings.TrimSpace(extra.AlbumTitle)
		if alb != "" {
			return fmt.Sprintf("Cross-release shared recording (on %s); keep if maintaining separate releases.", alb)
		}
		return "Cross-release shared recording; keep if maintaining separate releases."
	}
	return "Lower or equal quality duplicate within release; flagged for manual review."
}

func withinReleaseScope(tr ScannedTrack) string {
	if domain.IsValidMBID(tr.ReleaseMBID) {
		return "rel:" + domain.NormalizeMBID(tr.ReleaseMBID)
	}
	artist := domain.FirstNonEmpty(tr.AlbumArtist, tr.ArtistCredit)
	if artist == "" && tr.AlbumTitle == "" {
		return "dir:" + filepath.Clean(filepath.Dir(tr.Path))
	}
	if matcher.IsVariousArtists(artist) {
		dirKey := matcher.NormalizeText(filepath.Base(filepath.Dir(tr.Path)))
		return "va:" + matcher.NormalizeText(tr.AlbumTitle) + "|" + dirKey
	}
	key := matcher.IdentityKey(artist, tr.AlbumTitle)
	if key == "|" {
		return "dir:" + filepath.Clean(filepath.Dir(tr.Path))
	}
	return "alb:" + key
}

func duplicateKey(tr ScannedTrack) string {
	disc := tr.DiscNumber
	if disc <= 0 {
		disc = 1
	}
	scope := withinReleaseScope(tr)
	if domain.IsValidMBID(tr.RecordingMBID) {
		// Scope recording duplicates to their release/album so distinct releases
		// that share a recording at the same disc/track slot do not collide here.
		prefix := "rec:" + tr.RecordingMBID
		if scope != "" {
			prefix = scope + ":rec:" + tr.RecordingMBID
		}
		if tr.TrackNumber > 0 {
			return fmt.Sprintf("%s:d%d:t%d", prefix, disc, tr.TrackNumber)
		}
		return prefix
	}
	if tr.TrackNumber <= 0 {
		a := matcher.NormalizeText(tr.ArtistCredit)
		if a == "" {
			a = matcher.NormalizeText(tr.AlbumArtist)
		}
		t := matcher.NormalizeText(tr.TrackTitle)
		if a != "" && t != "" {
			return "loosie:" + a + "|" + t
		}
		return ""
	}
	if scope != "" {
		if !domain.IsValidMBID(tr.ReleaseMBID) {
			if dirEd := matcher.NormalizeText(filepath.Base(filepath.Dir(tr.Path))); dirEd != "" {
				return fmt.Sprintf("%s|%s:d%d:t%d", scope, dirEd, disc, tr.TrackNumber)
			}
		}
		return fmt.Sprintf("%s:d%d:t%d", scope, disc, tr.TrackNumber)
	}
	return ""
}

func isExcludedDir(name string) bool {
	return strings.HasPrefix(name, ".") || excludedDirs[name]
}

func readPathFallback(filePath, rootPath string) (artist, album, title string, disc, track int) {
	rel, err := filepath.Rel(rootPath, filePath)
	if err != nil {
		rel = filePath
	}
	var cleanParts []string
	for _, p := range strings.Split(filepath.Clean(rel), string(filepath.Separator)) {
		if p != "" && p != "." && p != ".." {
			cleanParts = append(cleanParts, p)
		}
	}

	base := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	disc = 1
	// Strip trailing disc subfolder (e.g. Disc 1, CD 2) so multi-disc folders do not hijack album/artist names.
	if len(cleanParts) >= 3 {
		if dm := discDirRe.FindStringSubmatch(cleanParts[len(cleanParts)-2]); len(dm) >= 2 {
			rawDisc := dm[1]
			if rawDisc == "" && len(dm) >= 3 {
				rawDisc = dm[2]
			}
			if d, err := strconv.Atoi(rawDisc); err == nil && d > 0 {
				disc = d
			}
			cleanParts = append(cleanParts[:len(cleanParts)-2], cleanParts[len(cleanParts)-1])
		}
	}
	artist, album = inferPathArtistAlbum(cleanParts)
	disc, track, title = parseFilenameTrackNumbers(base, disc)
	if pTrk, pArt, pTit := tagger.ParseAudioFilename(base); pTit != "" {
		if track == 0 && pTrk > 0 {
			track = pTrk
		}
		if artist == "Unknown Artist" && pArt != "" {
			artist = pArt
			title = pTit
		}
	}
	return artist, album, title, disc, track
}

func inferPathArtistAlbum(cleanParts []string) (artist, album string) {
	if len(cleanParts) >= 3 {
		return cleanParts[len(cleanParts)-3], cleanParts[len(cleanParts)-2]
	}
	if len(cleanParts) == 2 {
		return "Unknown Artist", cleanParts[0]
	}
	return "Unknown Artist", "Unknown Album"
}

func parseFilenameTrackNumbers(base string, curDisc int) (disc, track int, title string) {
	disc = curDisc
	title = base
	if m := discTrackRe.FindStringSubmatchIndex(base); m != nil {
		if d, err := strconv.Atoi(base[m[2]:m[3]]); err == nil && d > 0 {
			disc = d
		}
		if t, err := strconv.Atoi(base[m[4]:m[5]]); err == nil && t > 0 {
			track = t
		}
		if rest := strings.TrimSpace(base[m[1]:]); rest != "" {
			title = rest
		}
		return disc, track, title
	}
	if m := trackOnlyRe.FindStringSubmatchIndex(base); m != nil {
		if t, err := strconv.Atoi(base[m[2]:m[3]]); err == nil && t > 0 {
			track = t
		}
		if rest := strings.TrimSpace(base[m[1]:]); rest != "" {
			title = rest
		}
	}
	return disc, track, title
}

func parseTagYear(year int, date string) int {
	if year > 0 {
		return year
	}
	if len(date) >= 4 {
		var y int
		if _, err := fmt.Sscanf(date[:4], "%d", &y); err == nil && y > 0 {
			return y
		}
	}
	return 0
}

// ErroredSubdirPrefixes returns cleaned directory prefixes from walk errors
// so pruning skips subtrees that could not be walked cleanly.
func ErroredSubdirPrefixes(errs []ScanError) []string {
	if len(errs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(errs))
	var out []string
	add := func(p string) {
		c := filepath.Clean(strings.TrimSpace(p))
		if c == "" || c == "." {
			return
		}
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	for _, se := range errs {
		if !se.IsWalk {
			continue
		}
		add(se.Path)
		if resolved, err := filepath.EvalSymlinks(se.Path); err == nil {
			add(resolved)
		}
	}
	return out
}

// FilterHealthyRoots returns roots whose directory walk did not itself fail, so
// unrelated per-file tag errors do not block pruning deleted tracks on healthy roots.
func FilterHealthyRoots(roots []string, errs []ScanError) []string {
	if len(roots) == 0 {
		return nil
	}
	if len(errs) == 0 {
		return append([]string(nil), roots...)
	}
	errPaths := make(map[string]struct{}, len(errs))
	for _, se := range errs {
		clean := filepath.Clean(strings.TrimSpace(se.Path))
		if clean != "" && clean != "." {
			errPaths[clean] = struct{}{}
		}
	}
	healthy := make([]string, 0, len(roots))
	for _, raw := range roots {
		clean := filepath.Clean(strings.TrimSpace(raw))
		if clean == "" || clean == "." {
			continue
		}
		if _, bad := errPaths[clean]; bad {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			if _, bad := errPaths[filepath.Clean(resolved)]; bad {
				continue
			}
		}
		healthy = append(healthy, raw)
	}
	return healthy
}

// UpdateScannedAlbumCoverPresence marks has_cover=true for scanned album directories
// containing a non-empty sidecar cover image.
func UpdateScannedAlbumCoverPresence(ctx context.Context, st *store.Store, tracks []ScannedTrack) error {
	if st == nil || !st.HasDB() || len(tracks) == 0 {
		return nil
	}
	dirHasChanges := make(map[string]bool)
	for _, tr := range tracks {
		dir := filepath.Dir(tr.Path)
		if dir == "" || dir == "." {
			continue
		}
		if !tr.FromSnapshot {
			dirHasChanges[dir] = true
		} else if _, seen := dirHasChanges[dir]; !seen {
			dirHasChanges[dir] = false
		}
	}
	var coveredDirs, uncoveredDirs []string
	sidecarSet := map[string]bool{
		"cover.jpg": true, "cover.jpeg": true, "cover.png": true, "cover.webp": true,
		"folder.jpg": true, "folder.jpeg": true, "folder.png": true, "folder.webp": true,
		"front.jpg": true, "front.jpeg": true, "front.png": true, "front.webp": true,
		"album.jpg": true, "album.jpeg": true, "album.png": true, "album.webp": true,
	}
	for dir, changed := range dirHasChanges {
		if !changed {
			continue
		}
		des, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		found := false
		for _, de := range des {
			if de.IsDir() || !sidecarSet[strings.ToLower(de.Name())] {
				continue
			}
			if info, sErr := de.Info(); sErr == nil && info.Size() > 0 {
				coveredDirs = append(coveredDirs, dir)
				found = true
				break
			}
		}
		if !found {
			uncoveredDirs = append(uncoveredDirs, dir)
		}
	}
	if err := st.Tracks().SetAlbumCoverPresenceByDirs(ctx, coveredDirs); err != nil {
		return err
	}
	return st.Tracks().ClearAlbumCoverPresenceByDirs(ctx, uncoveredDirs)
}
