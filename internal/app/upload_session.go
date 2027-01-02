package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// UploadByteRange represents UploadByteRange data.
type UploadByteRange struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// UploadFileEntry represents UploadFileEntry data.
type UploadFileEntry struct {
	RelPath       string            `json:"relpath"`
	Size          int64             `json:"size"`
	ReceivedBytes int64             `json:"received_bytes"`
	Ranges        []UploadByteRange `json:"ranges,omitempty"`
	Done          bool              `json:"done"`
}

var uploadSessionIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// IsValidUploadSessionID reports whether id is a valid upload session identifier.
func IsValidUploadSessionID(id string) bool {
	return uploadSessionIDRe.MatchString(id)
}

// MergeUploadByteRange merges a newly uploaded byte range into a sorted range list.
func MergeUploadByteRange(ranges []UploadByteRange, start, end int64) ([]UploadByteRange, int64) {
	if end > start {
		ranges = append(ranges, UploadByteRange{Start: start, End: end})
	}
	if len(ranges) == 0 {
		return nil, 0
	}
	sort.Slice(ranges, func(i, j int) bool {
		if ranges[i].Start == ranges[j].Start {
			return ranges[i].End < ranges[j].End
		}
		return ranges[i].Start < ranges[j].Start
	})
	merged := make([]UploadByteRange, 0, len(ranges))
	var covered int64
	for _, r := range ranges {
		if r.End <= r.Start {
			continue
		}
		if len(merged) == 0 || r.Start > merged[len(merged)-1].End {
			merged = append(merged, r)
		} else if r.End > merged[len(merged)-1].End {
			merged[len(merged)-1].End = r.End
		}
	}
	for _, r := range merged {
		covered += r.End - r.Start
	}
	return merged, covered
}

// UploadTrackPreview represents UploadTrackPreview data.
type UploadTrackPreview struct {
	RelPath          string   `json:"relpath"`
	Title            string   `json:"title"`
	Artist           string   `json:"artist"`
	Album            string   `json:"album"`
	AlbumArtist      string   `json:"album_artist"`
	Disc             int      `json:"disc"`
	Track            int      `json:"track"`
	Year             int      `json:"year"`
	Genres           string   `json:"genres"`
	DurationMS       int      `json:"duration_ms"`
	Quality          string   `json:"quality"`
	ISRC             string   `json:"isrc,omitempty"`
	ReleaseMBID      string   `json:"release_mbid,omitempty"`
	RecordingMBID    string   `json:"recording_mbid,omitempty"`
	ReleaseGroupMBID string   `json:"release_group_mbid,omitempty"`
	ReleaseTrackMBID string   `json:"release_track_mbid,omitempty"`
	ArtistMBIDs      []string `json:"artist_mbids,omitempty"`
	AlbumArtistMBIDs []string `json:"album_artist_mbids,omitempty"`
	AcoustIDScore    float64  `json:"acoustid_score,omitempty"`
	FPCalcHash       string   `json:"fpcalc_hash,omitempty"`
	FPCalcDone       bool     `json:"fpcalc_done,omitempty"`
	AcoustIDDone     bool     `json:"acoustid_done,omitempty"`
	MatchDone        bool     `json:"match_done,omitempty"`
	Duplicate        bool     `json:"duplicate_existing,omitempty"`
	ImportState      string   `json:"import_state,omitempty"`
	LastError        string   `json:"last_error,omitempty"`
	FullPath         string   `json:"-"`
	BitrateKbps      int      `json:"bitrate_kbps,omitempty"`
	BitDepth         int      `json:"bit_depth,omitempty"`
	SampleRate       int      `json:"sample_rate,omitempty"`
	SizeBytes        int64    `json:"size_bytes,omitempty"`
	MtimeNs          int64    `json:"mtime_ns,omitempty"`
}

// UploadAlbumGroup represents UploadAlbumGroup data.
type UploadAlbumGroup struct {
	Key                string               `json:"key"`
	AlbumTitle         string               `json:"album_title"`
	AlbumArtist        string               `json:"album_artist"`
	Year               int                  `json:"year"`
	Genres             string               `json:"genres"`
	MultiDisc          bool                 `json:"multi_disc,omitempty"`
	DuplicateCount     int                  `json:"duplicate_count,omitempty"`
	ReleaseMBID        string               `json:"release_mbid,omitempty"`
	MatchPhase         string               `json:"match_phase,omitempty"`
	CanRetry           bool                 `json:"can_retry,omitempty"`
	CanImportUnmatched bool                 `json:"can_import_unmatched,omitempty"`
	LastError          string               `json:"last_error,omitempty"`
	RetryAt            *time.Time           `json:"retry_at,omitempty"`
	Tracks             []UploadTrackPreview `json:"tracks"`
}

// UploadSession represents UploadSession data.
type UploadSession struct {
	ID                 string               `json:"id"`
	Status             string               `json:"status"` // uploading, paused, extracting, ready, importing, partial_failed, done, error
	Phase              string               `json:"phase,omitempty"`
	Source             string               `json:"source,omitempty"`      // "browser" | "inbox"
	SourcePath         string               `json:"source_path,omitempty"` // original inbox/folder path when applicable
	Message            string               `json:"message,omitempty"`
	Error              string               `json:"error,omitempty"`
	Files              []UploadFileEntry    `json:"files"`
	Tracks             []UploadTrackPreview `json:"tracks,omitempty"`
	AlbumGroups        []UploadAlbumGroup   `json:"album_groups,omitempty"`
	TotalBytes         int64                `json:"total_bytes"`
	ReceivedBytes      int64                `json:"received_bytes"`
	Done               int                  `json:"done,omitempty"`
	Total              int                  `json:"total,omitempty"`
	ETASec             int                  `json:"eta_sec,omitempty"`
	ImportedCount      int                  `json:"imported_count"`
	TotalTracks        int                  `json:"total_tracks"`
	CanRetry           bool                 `json:"can_retry,omitempty"`
	CanImportUnmatched bool                 `json:"can_import_unmatched,omitempty"`
	RetryAt            *time.Time           `json:"retry_at,omitempty"`
	ResultURL          string               `json:"result_url,omitempty"`
	ResultLabel        string               `json:"result_label,omitempty"`
	CreatedAt          time.Time            `json:"created_at"`
	UpdatedAt          time.Time            `json:"updated_at"`
}

// UploadTrackOverride holds per-track tag overrides during upload import.
type UploadTrackOverride struct {
	RelPath          string `json:"relpath"`
	Title            string `json:"title"`
	Artist           string `json:"artist"`
	Disc             int    `json:"disc"`
	Track            int    `json:"track"`
	RecordingMBID    string `json:"recording_mbid,omitempty"`
	ReleaseGroupMBID string `json:"release_group_mbid,omitempty"`
	ReleaseTrackMBID string `json:"release_track_mbid,omitempty"`
}

// UploadAlbumImportTarget specifies import targets and overrides for an uploaded album.
type UploadAlbumImportTarget struct {
	Key                 string                `json:"key,omitempty"`
	AlbumTitle          string                `json:"album_title"`
	AlbumArtist         string                `json:"album_artist"`
	Year                int                   `json:"year"`
	Genres              string                `json:"genres"`
	ReleaseMBID         string                `json:"release_mbid"`
	ReleaseMBIDExplicit bool                  `json:"release_mbid_explicit,omitempty"`
	RelPaths            []string              `json:"relpaths,omitempty"`
	Tracks              []UploadTrackOverride `json:"tracks,omitempty"`
}

// UploadImportRequest holds the parameters for importing an upload session.
type UploadImportRequest struct {
	AlbumTitle  string                    `json:"album_title"`
	AlbumArtist string                    `json:"album_artist"`
	Year        int                       `json:"year"`
	Genres      string                    `json:"genres"`
	ReleaseMBID string                    `json:"release_mbid"`
	Mode        string                    `json:"mode"` // promote or staging
	CoverURL    string                    `json:"cover_url"`
	Actor       string                    `json:"-"`
	Tracks      []UploadTrackOverride     `json:"tracks,omitempty"`
	Albums      []UploadAlbumImportTarget `json:"albums,omitempty"`
}

const (
	uploadCompletedRetention = 48 * time.Hour
	uploadCacheFlushInterval = 2500 * time.Millisecond
	uploadCacheFlushBytes    = 32 << 20
	// DefaultUploadMaxDiskBytes is the default cap on upload session disk usage (20 GiB).
	DefaultUploadMaxDiskBytes int64 = 20 << 30
	// UploadIdleEvictAge is the minimum idle age before an uploading session can be evicted for disk pressure.
	UploadIdleEvictAge = time.Hour
	// UploadCleanupInterval is the background ticker interval for expired upload session cleanup.
	UploadCleanupInterval = 15 * time.Minute
)

type uploadCacheEntry struct {
	sess       *UploadSession
	dirty      bool
	dirtyBytes int64
	lastFlush  time.Time
}

type uploadSessionCache struct {
	mu         sync.Mutex
	entries    map[string]*uploadCacheEntry
	flushCount atomic.Int64
}

func cloneUploadSession(src *UploadSession) *UploadSession {
	if src == nil {
		return nil
	}
	cp := *src
	if src.Files != nil {
		cp.Files = make([]UploadFileEntry, len(src.Files))
		for i, f := range src.Files {
			fcp := f
			if f.Ranges != nil {
				fcp.Ranges = make([]UploadByteRange, len(f.Ranges))
				copy(fcp.Ranges, f.Ranges)
			}
			cp.Files[i] = fcp
		}
	}
	if src.Tracks != nil {
		cp.Tracks = make([]UploadTrackPreview, len(src.Tracks))
		copy(cp.Tracks, src.Tracks)
	}
	if src.AlbumGroups != nil {
		cp.AlbumGroups = make([]UploadAlbumGroup, len(src.AlbumGroups))
		for i, g := range src.AlbumGroups {
			gcp := g
			if g.Tracks != nil {
				gcp.Tracks = make([]UploadTrackPreview, len(g.Tracks))
				copy(gcp.Tracks, g.Tracks)
			}
			cp.AlbumGroups[i] = gcp
		}
	}
	return &cp
}

func (c *uploadSessionCache) get(id string) (*UploadSession, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.entries[id]
	if !ok || ent == nil || ent.sess == nil {
		return nil, false
	}
	return cloneUploadSession(ent.sess), true
}

func (c *uploadSessionCache) getDirty(id string) (*UploadSession, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.entries[id]
	if !ok || ent == nil || !ent.dirty || ent.sess == nil {
		return nil, false
	}
	return cloneUploadSession(ent.sess), true
}

func (c *uploadSessionCache) putClean(sess *UploadSession) {
	if sess == nil || sess.ID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*uploadCacheEntry)
	}
	c.entries[sess.ID] = &uploadCacheEntry{
		sess:      cloneUploadSession(sess),
		dirty:     false,
		lastFlush: sess.UpdatedAt,
	}
}

func (c *uploadSessionCache) putDirty(sess *UploadSession, deltaBytes int64, now time.Time) bool {
	if sess == nil || sess.ID == "" {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*uploadCacheEntry)
	}
	ent := c.entries[sess.ID]
	if ent == nil {
		ent = &uploadCacheEntry{lastFlush: now}
		c.entries[sess.ID] = ent
	}
	ent.sess = cloneUploadSession(sess)
	ent.dirty = true
	if deltaBytes > 0 {
		ent.dirtyBytes += deltaBytes
	}
	return ent.dirtyBytes >= uploadCacheFlushBytes ||
		ent.lastFlush.IsZero() ||
		now.Sub(ent.lastFlush) >= uploadCacheFlushInterval
}

func (c *uploadSessionCache) dirtyIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for id, ent := range c.entries {
		if ent != nil && ent.dirty {
			ids = append(ids, id)
		}
	}
	return ids
}

func (c *uploadSessionCache) delete(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, id)
}

// UploadSessionFlushCount returns the number of session.json atomic flushes performed by this backend.
func (b *StoreBackend) UploadSessionFlushCount() int64 {
	if b == nil {
		return 0
	}
	return b.uploadCache.flushCount.Load()
}

// EvictUploadSessionCache removes id from the in-memory upload session cache.
func (b *StoreBackend) EvictUploadSessionCache(id string) {
	if b == nil {
		return
	}
	b.uploadCache.delete(id)
}

// FlushUploadSessionCache persists all dirty cached upload sessions to session.json.
func (b *StoreBackend) FlushUploadSessionCache(ctx context.Context) {
	if b == nil {
		return
	}
	for _, id := range b.uploadCache.dirtyIDs() {
		unlock := LockUploadSession(id)
		if sess, ok := b.uploadCache.getDirty(id); ok {
			if err := b.writeUploadSessionDisk(ctx, sess); err != nil {
				log.Printf("WARN upload[%s] flush session cache: %v", id, err)
			}
		}
		unlock()
	}
}

var (
	// UploadMu guards active upload sessions.
	UploadMu sync.Mutex
	// UploadSessionTTL is the retention window for incomplete upload sessions.
	UploadSessionTTL = 24 * time.Hour
	// UploadNowFn returns the current UTC time for upload session timestamps.
	UploadNowFn = func() time.Time { return time.Now().UTC() }

	uploadSessionLocksMu sync.Mutex
	uploadSessionLocks   = make(map[string]*uploadLockEntry)
)

type uploadLockEntry struct {
	mu   sync.Mutex
	refs int
}

// LockUploadSession acquires a per-session mutex with refcount cleanup and returns an unlock func.
func LockUploadSession(id string) func() {
	uploadSessionLocksMu.Lock()
	ent, ok := uploadSessionLocks[id]
	if !ok {
		ent = &uploadLockEntry{}
		uploadSessionLocks[id] = ent
	}
	ent.refs++
	uploadSessionLocksMu.Unlock()
	ent.mu.Lock()
	return func() {
		ent.mu.Unlock()
		uploadSessionLocksMu.Lock()
		ent.refs--
		if ent.refs <= 0 {
			delete(uploadSessionLocks, id)
		}
		uploadSessionLocksMu.Unlock()
	}
}

// UploadRoot implements UploadRoot.
func (b *StoreBackend) UploadRoot(ctx context.Context) string {
	dirs := b.loadDirectoryConfig(ctx)
	base := strings.TrimSpace(dirs.StagingRoot)
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, ".uploads")
}

// NewUploadSessionID generates a new random upload session identifier.
func NewUploadSessionID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// SanitizeUploadRelPath validates and normalizes a relative upload file path.
func SanitizeUploadRelPath(rel string) (string, error) {
	rel = strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/")
	rel = strings.TrimLeft(rel, "/")
	if rel == "" {
		return "", fmt.Errorf("empty relative path")
	}
	cleaned := filepath.ToSlash(filepath.Clean(rel))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("invalid relative path: %s", rel)
	}
	return cleaned, nil
}

// UpdateUploadSessionProgress updates status and progress counters for an upload session.
func (b *StoreBackend) UpdateUploadSessionProgress(ctx context.Context, id, status, message string, importedCount, totalTracks int) {
	if !IsValidUploadSessionID(id) {
		return
	}
	domain.Debugf("upload[%s] %s: %s", id, status, message)
	unlock := LockUploadSession(id)
	defer unlock()
	sess, err := b.LoadUploadSession(ctx, id)
	if err != nil {
		return
	}
	if status != "" {
		sess.Status = status
	}
	if message != "" {
		sess.Message = message
	}
	if importedCount >= 0 {
		sess.ImportedCount = importedCount
	}
	if totalTracks > 0 {
		sess.TotalTracks = totalTracks
	}
	_ = b.SaveUploadSession(ctx, sess)
}

func (b *StoreBackend) writeUploadSessionDisk(ctx context.Context, sess *UploadSession) error {
	dir := filepath.Join(b.UploadRoot(ctx), sess.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir session dir: %w", err)
	}
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal upload session: %w", err)
	}
	if err := tagger.AtomicWriteFile(ctx, filepath.Join(dir, "session.json"), data, 0o644, nil); err != nil {
		return fmt.Errorf("commit upload session: %w", err)
	}
	b.uploadCache.flushCount.Add(1)
	b.uploadCache.putClean(sess)
	return nil
}

// SaveUploadSession persists sess atomically to session.json and refreshes the in-memory cache.
func (b *StoreBackend) SaveUploadSession(ctx context.Context, sess *UploadSession) error {
	sess.UpdatedAt = UploadNowFn()
	return b.writeUploadSessionDisk(ctx, sess)
}

func (b *StoreBackend) applyChunkProgressToFile(ctx context.Context, sess *UploadSession, idx int, offset, newEnd, total, maxSessionBytes int64) (deltaBytes int64, shouldFlush bool, status int, msg string) {
	fe := &sess.Files[idx]
	if total > 0 && fe.Size == 0 {
		if sess.TotalBytes+total > maxSessionBytes {
			return 0, false, 413, "upload session exceeds maximum allowed size"
		}
		needSpace := uint64(64<<20) + uint64(sess.TotalBytes+total)
		if spaceErr := CheckFreeDiskSpace(b.UploadRoot(ctx), needSpace); spaceErr != nil {
			return 0, false, 507, spaceErr.Error()
		}
		fe.Size = total
		sess.TotalBytes += total
		shouldFlush = true
	}
	prevCovered := fe.ReceivedBytes
	merged, covered := MergeUploadByteRange(fe.Ranges, offset, newEnd)
	fe.Ranges = merged
	fe.ReceivedBytes = covered
	if covered > prevCovered {
		deltaBytes = covered - prevCovered
	}
	fe.Done = fe.Size == 0 || (len(merged) == 1 && merged[0].Start == 0 && merged[0].End >= fe.Size)
	if fe.Done {
		shouldFlush = true
	}
	return deltaBytes, shouldFlush, 0, ""
}

// RecordUploadChunkProgress updates byte ranges in memory and batches session.json flushes
// (at most every 2.5s, every 32 MiB, on file Done, or on manifest size changes).
func (b *StoreBackend) RecordUploadChunkProgress(ctx context.Context, id, rel string, offset, newEnd, total, maxSessionBytes int64) (int64, int, string) {
	unlock := LockUploadSession(id)
	defer unlock()
	sess, err := b.LoadUploadSession(ctx, id)
	if err != nil || sess == nil {
		return 0, 404, "session not found"
	}
	if sess.Status != "uploading" {
		return 0, 409, "upload session is not accepting chunks"
	}
	var sumRecv, deltaBytes int64
	found := false
	shouldFlush := false
	for i := range sess.Files {
		if sess.Files[i].RelPath == rel {
			found = true
			d, flush, st, msg := b.applyChunkProgressToFile(ctx, sess, i, offset, newEnd, total, maxSessionBytes)
			if st != 0 {
				return 0, st, msg
			}
			deltaBytes = d
			shouldFlush = shouldFlush || flush
		}
		sumRecv += sess.Files[i].ReceivedBytes
	}
	if !found {
		return 0, 400, "file is not part of this upload session"
	}
	now := UploadNowFn()
	sess.ReceivedBytes = sumRecv
	sess.UpdatedAt = now
	if b.uploadCache.putDirty(sess, deltaBytes, now) {
		shouldFlush = true
	}
	if shouldFlush {
		if err := b.writeUploadSessionDisk(ctx, sess); err != nil {
			log.Printf("ERROR upload[%s] save chunk progress: %v", id, err)
			return 0, 500, err.Error()
		}
	}
	return sumRecv, 0, ""
}

func (b *StoreBackend) loadUploadSessionDisk(ctx context.Context, id string) (*UploadSession, error) {
	if !isSafeSessionID(id) {
		return nil, fmt.Errorf("invalid session id")
	}
	p := filepath.Join(b.UploadRoot(ctx), id, "session.json")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read upload session: %w", err)
	}
	var sess UploadSession
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("decode upload session: %w", err)
	}
	return &sess, nil
}

// LoadUploadSession returns a snapshot of the session from the in-memory cache or disk.
func (b *StoreBackend) LoadUploadSession(ctx context.Context, id string) (*UploadSession, error) {
	if !isSafeSessionID(id) {
		return nil, fmt.Errorf("invalid session id")
	}
	if sess, ok := b.uploadCache.get(id); ok {
		return sess, nil
	}
	sess, err := b.loadUploadSessionDisk(ctx, id)
	if err != nil {
		return nil, err
	}
	b.uploadCache.putClean(sess)
	return cloneUploadSession(sess), nil
}

func (b *StoreBackend) registerUploadCancel(id string, cancel context.CancelFunc) func() {
	if b == nil || id == "" || cancel == nil {
		return func() {}
	}
	b.uploadCancelsMu.Lock()
	if b.uploadCancels == nil {
		b.uploadCancels = make(map[string]context.CancelFunc)
	}
	b.uploadCancels[id] = cancel
	b.uploadCancelsMu.Unlock()
	return func() {
		b.uploadCancelsMu.Lock()
		delete(b.uploadCancels, id)
		b.uploadCancelsMu.Unlock()
	}
}

// CancelUploadSession cancels any in-flight extract or import job for session id.
func (b *StoreBackend) CancelUploadSession(id string) {
	if b == nil || id == "" {
		return
	}
	b.uploadCancelsMu.Lock()
	cancel := b.uploadCancels[id]
	b.uploadCancelsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (b *StoreBackend) hasActiveUploadJob(id string) bool {
	if b == nil || id == "" {
		return false
	}
	b.uploadCancelsMu.Lock()
	_, ok := b.uploadCancels[id]
	b.uploadCancelsMu.Unlock()
	return ok
}

// CleanupExpiredUploadSessions removes abandoned incomplete upload sessions older than UploadSessionTTL.
func (b *StoreBackend) CleanupExpiredUploadSessions(ctx context.Context) int {
	root := b.UploadRoot(ctx)
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	now := UploadNowFn()
	cutoff := now.Add(-UploadSessionTTL)
	doneCutoff := now.Add(-uploadCompletedRetention)
	removed := 0
	for _, e := range entries {
		if !e.IsDir() || !isSafeSessionID(e.Name()) {
			continue
		}
		if b.cleanupOneUploadSession(ctx, root, e, cutoff, doneCutoff) {
			removed++
		}
	}
	return removed
}

func (b *StoreBackend) cleanupOneUploadSession(ctx context.Context, root string, e os.DirEntry, cutoff, doneCutoff time.Time) bool {
	dir := filepath.Join(root, e.Name())
	if b.guard != nil {
		if ro, rErr := b.guard.IsReadOnlyPath(dir); rErr != nil || ro {
			return false
		}
	}
	if b.hasActiveUploadJob(e.Name()) {
		return false
	}
	unlock := LockUploadSession(e.Name())
	defer unlock()
	if b.hasActiveUploadJob(e.Name()) {
		return false
	}
	sess, err := b.uploadCacheGetDirtyOrDisk(ctx, e.Name())
	if err != nil {
		if info, serr := e.Info(); serr == nil && info.ModTime().Before(cutoff) {
			b.CancelUploadSession(e.Name())
			b.uploadCache.delete(e.Name())
			return os.RemoveAll(dir) == nil
		}
		return false
	}
	ts := sess.UpdatedAt
	if ts.IsZero() {
		ts = sess.CreatedAt
	}
	expCutoff := cutoff
	switch sess.Status {
	case "importing", "extracting":
		expCutoff = doneCutoff
	case "done":
		expCutoff = doneCutoff
	}
	if !ts.IsZero() && ts.Before(expCutoff) {
		b.CancelUploadSession(e.Name())
		b.uploadCache.delete(e.Name())
		return os.RemoveAll(dir) == nil
	}
	return false
}

func (b *StoreBackend) uploadCacheGetDirtyOrDisk(ctx context.Context, id string) (*UploadSession, error) {
	if sess, ok := b.uploadCache.getDirty(id); ok {
		return sess, nil
	}
	return b.loadUploadSessionDisk(ctx, id)
}

// ListUploadSessions lists upload sessions without a hardcoded 15-item cap.
func (b *StoreBackend) ListUploadSessions(ctx context.Context) []UploadSession {
	items, _, err := b.ListUploadSessionsPage(ctx, 200, 0)
	if err == nil && len(items) > 0 {
		return items
	}
	root := b.UploadRoot(ctx)
	entries, rErr := os.ReadDir(root)
	if rErr != nil {
		return nil
	}
	var out []UploadSession
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if sess, lErr := b.LoadUploadSession(ctx, e.Name()); lErr == nil {
			out = append(out, *sess)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}

// ListUploadSessionsPage returns a paginated list of upload sessions from Postgres
// (or from disk when the database is unavailable).
func (b *StoreBackend) ListUploadSessionsPage(ctx context.Context, limit, offset int) ([]UploadSession, int, error) {
	if limit <= 0 {
		limit = 25
	}
	if offset < 0 {
		offset = 0
	}
	if b.st != nil && b.st.HasDB() {
		rows, total, err := b.st.Uploads().ListSessionsPage(ctx, limit, offset)
		if err != nil {
			return nil, 0, err
		}
		out := make([]UploadSession, 0, len(rows))
		for _, r := range rows {
			var files []UploadFileEntry
			if len(r.FilesJSON) > 0 {
				_ = json.Unmarshal(r.FilesJSON, &files)
			}
			out = append(out, UploadSession{
				ID:                 r.ID,
				Status:             r.Status,
				Phase:              r.Phase,
				Source:             r.Source,
				SourcePath:         r.SourcePath,
				Message:            r.Message,
				Error:              r.LastError,
				Files:              files,
				TotalBytes:         r.TotalBytes,
				ReceivedBytes:      r.ReceivedBytes,
				Done:               r.Done,
				Total:              r.Total,
				ETASec:             r.ETASec,
				ImportedCount:      r.ImportedCount,
				TotalTracks:        r.TotalTracks,
				CanRetry:           r.CanRetry,
				CanImportUnmatched: r.CanImportUnmatched,
				RetryAt:            r.RetryAt,
				ResultURL:          r.ResultURL,
				ResultLabel:        r.ResultLabel,
				CreatedAt:          r.CreatedAt,
				UpdatedAt:          r.UpdatedAt,
			})
		}
		return out, total, nil
	}
	root := b.UploadRoot(ctx)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, 0, nil //nolint:nilerr // treat missing upload root as empty session list
	}
	var all []UploadSession
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if sess, lErr := b.LoadUploadSession(ctx, e.Name()); lErr == nil {
			all = append(all, *sess)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].UpdatedAt.After(all[j].UpdatedAt) })
	total := len(all)
	if offset >= total {
		return nil, total, nil
	}
	end := min(offset+limit, total)
	return all[offset:end], total, nil
}

func isSafeSessionID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// ResolveUploadTrackPath implements ResolveUploadTrackPath.
func (b *StoreBackend) ResolveUploadTrackPath(sessDir, relPath string) string {
	cleanRel := filepath.FromSlash(strings.TrimLeft(filepath.ToSlash(relPath), "/"))
	for _, sub := range []string{"raw", "extracted"} {
		base := filepath.Join(sessDir, sub)
		cand := filepath.Join(base, cleanRel)
		if strings.HasPrefix(cand, base+string(os.PathSeparator)) {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				return cand
			}
		}
	}
	return ""
}

// GroupUploadTracksByAlbum groups uploaded track previews into album groups,
// stripping Disc/CD/Disk folder suffixes so multi-disc uploads stay together.
func GroupUploadTracksByAlbum(tracks []UploadTrackPreview) []UploadAlbumGroup {
	if len(tracks) == 0 {
		return nil
	}
	groupOrder := make([]string, 0)
	byKey := make(map[string]*UploadAlbumGroup)
	for _, t := range tracks {
		parent := stripUploadDiscFolder(filepath.ToSlash(filepath.Dir(filepath.ToSlash(t.RelPath))))
		if parent == "." || parent == "" {
			parent = "root"
		}
		key := parent
		if alb := strings.TrimSpace(t.Album); alb != "" && !strings.EqualFold(alb, "Uploaded Album") && !strings.EqualFold(alb, "Unknown Album") {
			art := strings.TrimSpace(t.AlbumArtist)
			if art == "" || strings.EqualFold(art, "Unknown Artist") {
				art = parent
			}
			key = strings.ToLower(art) + "||" + strings.ToLower(alb)
		}
		grp, ok := byKey[key]
		if !ok {
			grp = &UploadAlbumGroup{
				Key:         key,
				AlbumTitle:  t.Album,
				AlbumArtist: t.AlbumArtist,
				Year:        t.Year,
				Genres:      t.Genres,
			}
			byKey[key] = grp
			groupOrder = append(groupOrder, key)
		}
		if t.Disc > 1 {
			grp.MultiDisc = true
		}
		if t.Duplicate {
			grp.DuplicateCount++
		}
		mergeTrackIntoAlbumGroup(grp, t)
	}
	out := make([]UploadAlbumGroup, 0, len(groupOrder))
	for _, k := range groupOrder {
		g := byKey[k]
		sort.Slice(g.Tracks, func(i, j int) bool {
			if g.Tracks[i].Disc != g.Tracks[j].Disc {
				return g.Tracks[i].Disc < g.Tracks[j].Disc
			}
			if g.Tracks[i].Track != g.Tracks[j].Track {
				return g.Tracks[i].Track < g.Tracks[j].Track
			}
			return g.Tracks[i].RelPath < g.Tracks[j].RelPath
		})
		g.ReleaseMBID = commonUploadGroupReleaseMBID(g.Tracks)
		out = append(out, *g)
	}
	return out
}

func commonUploadGroupReleaseMBID(tracks []UploadTrackPreview) string {
	common := ""
	for _, tr := range tracks {
		mbid := domain.NormalizeMBID(tr.ReleaseMBID)
		if mbid == "" {
			continue
		}
		if common == "" {
			common = mbid
		} else if common != mbid {
			return ""
		}
	}
	return common
}

func mergeTrackIntoAlbumGroup(grp *UploadAlbumGroup, t UploadTrackPreview) {
	if (grp.AlbumTitle == "" || strings.EqualFold(grp.AlbumTitle, "Uploaded Album") || strings.EqualFold(grp.AlbumTitle, "Unknown Album")) && t.Album != "" {
		grp.AlbumTitle = t.Album
	}
	if (grp.AlbumArtist == "" || strings.EqualFold(grp.AlbumArtist, "Unknown Artist")) && t.AlbumArtist != "" {
		grp.AlbumArtist = t.AlbumArtist
	}
	if grp.Year == 0 && t.Year > 0 {
		grp.Year = t.Year
	}
	if grp.Genres == "" && t.Genres != "" {
		grp.Genres = t.Genres
	}
	grp.Tracks = append(grp.Tracks, t)
}

func (b *StoreBackend) loadUploadSessionTrackMap(ctx context.Context, id string) map[string]UploadTrackPreview {
	unlock := LockUploadSession(id)
	sess, err := b.LoadUploadSession(ctx, id)
	unlock()
	if err != nil || len(sess.Tracks) == 0 {
		return nil
	}
	out := make(map[string]UploadTrackPreview, len(sess.Tracks))
	for _, tr := range sess.Tracks {
		if tr.RelPath != "" {
			out[filepath.ToSlash(tr.RelPath)] = tr
		}
	}
	return out
}

func (b *StoreBackend) failUploadSession(ctx context.Context, id, msg string) {
	log.Printf("ERROR upload[%s] stage=fail: %s", id, msg)
	unlock := LockUploadSession(id)
	defer unlock()
	if sess, err := b.LoadUploadSession(ctx, id); err == nil {
		sess.Status = "error"
		sess.Error = msg
		_ = b.SaveUploadSession(ctx, sess)
	}
}

func (b *StoreBackend) finishUploadSession(ctx context.Context, id string, imported, total int, lastImportErr string, partialTargets bool, importedRelSet map[string]bool, resultURL, resultLabel string) {
	unlock := LockUploadSession(id)
	defer unlock()
	if sess, err := b.LoadUploadSession(ctx, id); err == nil {
		sess.ImportedCount += imported
		if partialTargets && imported > 0 {
			var remaining []UploadTrackPreview
			for _, tr := range sess.Tracks {
				if !importedRelSet[tr.RelPath] {
					remaining = append(remaining, tr)
				}
			}
			sess.Tracks = remaining
			sess.TotalTracks = len(remaining)
			sess.AlbumGroups = GroupUploadTracksByAlbum(remaining)
		}
		if resultURL != "" {
			sess.ResultURL = resultURL
			sess.ResultLabel = resultLabel
		}
		switch {
		case imported == 0:
			sess.Status = "error"
			sess.Message = "Import failed"
			sess.Error = "No valid audio tracks could be imported (validation failed or files could not be moved)."
			if lastImportErr != "" {
				sess.Error = lastImportErr
			}
			log.Printf("ERROR upload[%s] stage=finish: %s", id, sess.Error)
		case partialTargets && len(sess.AlbumGroups) > 0:
			sess.Status = "ready"
			sess.Error = lastImportErr
			sess.Message = fmt.Sprintf("Imported %d of %d track(s); %d album(s) remaining", imported, total, len(sess.AlbumGroups))
			log.Printf("upload[%s] stage=partial_done: %s", id, sess.Message)
		default:
			sess.Status = "done"
			sess.Error = lastImportErr
			sess.Message = fmt.Sprintf("Imported %d of %d track(s)", imported, total)
			log.Printf("upload[%s] stage=done: %s", id, sess.Message)
		}
		_ = b.SaveUploadSession(ctx, sess)
	}
}

// SetUploadMaxDiskBytes sets the maximum total disk bytes allowed for upload sessions.
// A value <= 0 uses the default (min of 20 GiB or 25% of free disk space).
func (b *StoreBackend) SetUploadMaxDiskBytes(n int64) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.uploadMaxDiskBytes = n
	b.mu.Unlock()
}

func (b *StoreBackend) effectiveUploadMaxDiskBytes(root string) int64 {
	b.mu.RLock()
	configured := b.uploadMaxDiskBytes
	b.mu.RUnlock()
	if configured > 0 {
		return configured
	}
	if strings.TrimSpace(root) != "" {
		_ = os.MkdirAll(root, 0o755)
		var st syscall.Statfs_t
		if err := syscall.Statfs(root, &st); err == nil {
			avail25 := int64(st.Bavail * uint64(st.Bsize) / 4)
			if avail25 > 0 && avail25 < DefaultUploadMaxDiskBytes {
				return avail25
			}
		}
	}
	return DefaultUploadMaxDiskBytes
}

func uploadDirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		if info, iErr := d.Info(); iErr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

type uploadEvictCandidate struct {
	id   string
	dir  string
	size int64
	ts   time.Time
}

func (b *StoreBackend) classifyUploadEvictCandidate(ctx context.Context, root string, e os.DirEntry, idleCutoff time.Time) (size int64, tier int, cand uploadEvictCandidate) {
	dir := filepath.Join(root, e.Name())
	size = uploadDirSize(dir)
	if b.guard != nil {
		if ro, rErr := b.guard.IsReadOnlyPath(dir); rErr != nil || ro {
			return size, 0, uploadEvictCandidate{}
		}
	}
	if b.hasActiveUploadJob(e.Name()) {
		return size, 0, uploadEvictCandidate{}
	}
	sess, sErr := b.uploadCacheGetDirtyOrDisk(ctx, e.Name())
	var ts time.Time
	status := ""
	if sErr == nil && sess != nil {
		status = sess.Status
		ts = sess.UpdatedAt
		if ts.IsZero() {
			ts = sess.CreatedAt
		}
	}
	if ts.IsZero() {
		if info, iErr := e.Info(); iErr == nil {
			ts = info.ModTime()
		}
	}
	cand = uploadEvictCandidate{id: e.Name(), dir: dir, size: size, ts: ts}
	switch status {
	case "done", "error":
		return size, 1, cand
	case "uploading", "ready":
		if !ts.IsZero() && ts.Before(idleCutoff) {
			return size, 2, cand
		}
	}
	return size, 0, uploadEvictCandidate{}
}

func (b *StoreBackend) evictUploadCandidates(cands []uploadEvictCandidate, totalUsed, neededBytes, capBytes int64) int64 {
	sort.Slice(cands, func(i, j int) bool { return cands[i].ts.Before(cands[j].ts) })
	for _, c := range cands {
		if totalUsed+neededBytes <= capBytes {
			return totalUsed
		}
		if b.hasActiveUploadJob(c.id) {
			continue
		}
		unlock := LockUploadSession(c.id)
		if !b.hasActiveUploadJob(c.id) {
			b.CancelUploadSession(c.id)
			b.uploadCache.delete(c.id)
			if os.RemoveAll(c.dir) == nil {
				totalUsed = max(int64(0), totalUsed-c.size)
			}
		}
		unlock()
	}
	return totalUsed
}

// EnforceUploadDiskCap evicts oldest done/error sessions first, then oldest idle
// uploading/ready sessions (>1h), until total used + neededBytes fits within the cap.
// Returns an error only if active uploads still fill the disk cap.
func (b *StoreBackend) EnforceUploadDiskCap(ctx context.Context, neededBytes int64) error {
	root := b.UploadRoot(ctx)
	capBytes := b.effectiveUploadMaxDiskBytes(root)
	if capBytes <= 0 {
		return nil
	}
	entries, readErr := os.ReadDir(root)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return nil
		}
		return fmt.Errorf("read upload root %s: %w", root, readErr)
	}
	idleCutoff := UploadNowFn().Add(-UploadIdleEvictAge)
	var totalUsed int64
	var tier1, tier2 []uploadEvictCandidate
	for _, e := range entries {
		if !e.IsDir() || !isSafeSessionID(e.Name()) {
			continue
		}
		sz, tier, cand := b.classifyUploadEvictCandidate(ctx, root, e, idleCutoff)
		totalUsed += sz
		switch tier {
		case 1:
			tier1 = append(tier1, cand)
		case 2:
			tier2 = append(tier2, cand)
		}
	}
	if totalUsed+neededBytes <= capBytes {
		return nil
	}
	totalUsed = b.evictUploadCandidates(tier1, totalUsed, neededBytes, capBytes)
	if totalUsed+neededBytes > capBytes {
		totalUsed = b.evictUploadCandidates(tier2, totalUsed, neededBytes, capBytes)
	}
	if totalUsed+neededBytes > capBytes {
		return fmt.Errorf("upload storage limit reached (%d MiB used, cap %d MiB); active uploads fill the disk", totalUsed>>20, capBytes>>20)
	}
	return nil
}

// CheckFreeDiskSpace verifies that dir has at least minBytes of free disk space.
func CheckFreeDiskSpace(dir string, minBytes uint64) error {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	_ = os.MkdirAll(dir, 0o755)
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err == nil {
		avail := st.Bavail * uint64(st.Bsize)
		if avail < minBytes {
			return fmt.Errorf("insufficient free disk space in %s (%d MiB free, need %d MiB)", dir, avail>>20, minBytes>>20)
		}
	}
	return nil
}
