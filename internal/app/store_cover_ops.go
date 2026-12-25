package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// UpdateLocalAlbumCover implements UpdateLocalAlbumCover.
func (b *StoreBackend) UpdateLocalAlbumCover(ctx context.Context, trackID int64, data []byte, ext string, embed bool) error {
	paths, err := b.localAlbumPaths(ctx, trackID)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("no local tracks found for album %d", trackID)
	}
	return b.UpdateAlbumCoverForPaths(ctx, paths, data, ext, embed)
}

// UpdateAlbumCover implements UpdateAlbumCover.
func (b *StoreBackend) UpdateAlbumCover(ctx context.Context, releaseMBID string, data []byte, ext string, embed bool) error {
	paths, err := b.releaseTrackPaths(ctx, releaseMBID)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("no local tracks found for release %s", releaseMBID)
	}
	return b.UpdateAlbumCoverForPaths(ctx, paths, data, ext, embed)
}

// UpdateAlbumCoverForPaths updates cover art files and optional embedded tags for album paths.
func (b *StoreBackend) UpdateAlbumCoverForPaths(ctx context.Context, paths []string, data []byte, ext string, embed bool) error {
	for _, p := range paths {
		if _, err := b.guard.AssertWritablePath(p); err != nil {
			return err
		}
	}
	if ext == "" {
		ext = ".jpg"
	}
	dirsSeen := make(map[string]bool)
	var writablePaths []string
	for _, p := range paths {
		resolvedTrack, wErr := b.writeAlbumCoverForSinglePath(ctx, p, ext, data, dirsSeen)
		if wErr != nil {
			if errors.Is(wErr, tagger.ErrReadOnlyPath) || errors.Is(wErr, tagger.ErrOutsideWritableRoot) {
				continue
			}
			return wErr
		}
		if resolvedTrack != "" {
			writablePaths = append(writablePaths, resolvedTrack)
		}
	}
	if len(writablePaths) == 0 {
		return tagger.ErrReadOnlyPath
	}
	if embed {
		if cw, ok := b.tagBackend.(tagger.CoverArtWriter); ok {
			for _, p := range writablePaths {
				if err := cw.WriteCoverArt(ctx, p, data, ext); err != nil {
					return err
				}
			}
		}
	}
	b.coverMu.Lock()
	for d := range dirsSeen {
		delete(b.coverCache, d)
	}
	b.coverMu.Unlock()
	b.triggerSubsonicScan(ctx)
	return nil
}

func (b *StoreBackend) writeAlbumCoverForSinglePath(ctx context.Context, p, ext string, data []byte, dirsSeen map[string]bool) (string, error) {
	if b.guard != nil {
		if ro, rErr := b.guard.IsReadOnlyPath(p); rErr == nil && ro {
			return "", tagger.ErrReadOnlyPath
		}
	}
	resolvedTrack, rErr := b.guard.AssertWritablePath(p)
	if rErr != nil {
		return "", rErr
	}
	if tagger.IsLoosiePath(resolvedTrack) {
		sidecarDst := tagger.LoosieSidecarCoverPath(resolvedTrack, ext)
		if err := b.WriteCoverWithAudit(ctx, sidecarDst, data, "loosie cover updated"); err != nil {
			return "", err
		}
		dirsSeen[filepath.Dir(resolvedTrack)] = true
		return resolvedTrack, nil
	}
	d := filepath.Dir(resolvedTrack)
	if dirsSeen[d] {
		return resolvedTrack, nil
	}
	dirsSeen[d] = true
	coverDst := filepath.Join(d, "cover"+ext)
	if _, err := b.guard.AssertWritablePath(coverDst); err != nil {
		return "", err
	}
	if err := b.WriteCoverWithAudit(ctx, coverDst, data, "album cover updated"); err != nil {
		return "", err
	}
	return resolvedTrack, nil
}

// UpdateTrackCover implements UpdateTrackCover.
func (b *StoreBackend) UpdateTrackCover(ctx context.Context, trackID int64, data []byte, ext string) error {
	path, err := b.trackPathByID(ctx, trackID)
	if err != nil {
		return err
	}
	resolved, err := b.guard.AssertWritablePath(path)
	if err != nil {
		return err
	}
	if tagger.IsLoosiePath(resolved) {
		sidecarDst := tagger.LoosieSidecarCoverPath(resolved, ext)
		if wErr := b.WriteCoverWithAudit(ctx, sidecarDst, data, "loosie track cover updated"); wErr != nil {
			return wErr
		}
	}
	if cw, ok := b.tagBackend.(tagger.CoverArtWriter); ok {
		if err := cw.WriteCoverArt(ctx, resolved, data, ext); err != nil {
			return err
		}
	} else if !tagger.IsLoosiePath(resolved) {
		return fmt.Errorf("cover writer backend unavailable")
	}
	b.triggerSubsonicScan(ctx)
	return nil
}

type cachedCover struct {
	data      []byte
	ext       string
	ct        string
	etag      string
	checkedAt time.Time
}

func newCachedCover(data []byte, extOrCT string) cachedCover {
	c := cachedCover{
		data:      data,
		ext:       extOrCT,
		checkedAt: time.Now(),
	}
	if len(data) > 0 {
		if strings.Contains(extOrCT, "/") {
			c.ct = extOrCT
		} else {
			c.ct = http.DetectContentType(data)
		}
		sum := sha256.Sum256(data)
		c.etag = fmt.Sprintf(`"%x"`, sum[:16])
	}
	return c
}

func findSidecarCover(dir string) (string, string) {
	for _, name := range []string{"cover.jpg", "cover.png", "folder.jpg", "folder.png", "front.jpg", "Cover.jpg", "Cover.png", "Folder.jpg"} {
		cand := filepath.Join(dir, name)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, filepath.Ext(cand)
		}
	}
	return "", ""
}

func (b *StoreBackend) extractEmbeddedCoverCached(ctx context.Context, audioPath string) ([]byte, string) {
	dir := filepath.Dir(audioPath)
	b.coverMu.Lock()
	if b.coverCache == nil {
		b.coverCache = make(map[string]cachedCover)
	}
	if c, ok := b.coverCache[dir]; ok && time.Since(c.checkedAt) < 24*time.Hour {
		b.coverMu.Unlock()
		return c.data, c.ext
	}
	b.coverMu.Unlock()

	probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, "ffmpeg", "-v", "error", "-i", audioPath, "-an", "-vcodec", "copy", "-f", "image2pipe", "-")
	raw, err := cmd.Output()
	var data []byte
	var ext string
	if err == nil && len(raw) > 0 {
		data = raw
		ext = ".jpg"
		if len(raw) >= 8 && string(raw[:4]) == "\x89PNG" {
			ext = ".png"
		}
	}
	b.coverMu.Lock()
	b.putCoverCacheLocked(dir, newCachedCover(data, ext))
	b.coverMu.Unlock()
	return data, ext
}

const maxCoverCacheEntries = 2048

func (b *StoreBackend) putCoverCacheLocked(key string, entry cachedCover) {
	if b.coverCache == nil {
		b.coverCache = make(map[string]cachedCover)
	}
	if len(b.coverCache) >= maxCoverCacheEntries {
		b.evictCoverCacheEntriesLocked(key)
	}
	b.coverCache[key] = entry
}

func (b *StoreBackend) evictCoverCacheEntriesLocked(keepKey string) {
	now := time.Now()
	deleted := 0
	for k, v := range b.coverCache {
		ttl := 24 * time.Hour
		if len(v.data) == 0 {
			ttl = 2 * time.Hour
		}
		if now.Sub(v.checkedAt) >= ttl {
			delete(b.coverCache, k)
			deleted++
		}
	}
	if len(b.coverCache) < maxCoverCacheEntries {
		return
	}
	for k := range b.coverCache {
		if k == keepKey {
			continue
		}
		delete(b.coverCache, k)
		deleted++
		if deleted >= 128 || len(b.coverCache) < maxCoverCacheEntries {
			break
		}
	}
}

const (
	remoteCoverTimeout     = 15 * time.Second
	remoteCoverConcurrency = 4
	defaultCAABaseURL      = "https://coverartarchive.org"
)

type remoteCoverResult struct {
	data     []byte
	ct       string
	notFound bool
}

func (b *StoreBackend) ensureCoverHTTP() (*http.Client, chan struct{}, string) {
	b.coverMu.Lock()
	defer b.coverMu.Unlock()
	if b.coverClient == nil {
		b.coverClient = httpclient.NewClient(remoteCoverTimeout)
	}
	if b.coverSem == nil {
		b.coverSem = make(chan struct{}, remoteCoverConcurrency)
	}
	base := strings.TrimRight(strings.TrimSpace(b.coverBaseURL), "/")
	if base == "" {
		base = defaultCAABaseURL
	}
	return b.coverClient, b.coverSem, base
}

func (b *StoreBackend) getCachedRemoteCover(key string) ([]byte, string, bool) {
	b.coverMu.Lock()
	defer b.coverMu.Unlock()
	c, ok := b.coverCache[key]
	if !ok {
		return nil, "", false
	}
	ttl := 24 * time.Hour
	if len(c.data) == 0 && !strings.HasPrefix(key, "artist_neg:") {
		ttl = 2 * time.Hour
	}
	if time.Since(c.checkedAt) >= ttl {
		return nil, "", false
	}
	if c.ct != "" {
		return c.data, c.ct, true
	}
	return c.data, c.ext, true
}

func (b *StoreBackend) diskCoverCacheDir(ctx context.Context) string {
	dirs := b.loadDirectoryConfig(ctx)
	root := strings.TrimSpace(dirs.StagingRoot)
	if root == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(root), ".cover-cache")
}

func (b *StoreBackend) readDiskCachedCover(ctx context.Context, stem string) (string, string) {
	dir := b.diskCoverCacheDir(ctx)
	if dir == "" || stem == "" {
		return "", ""
	}
	for _, ext := range []string{".jpg", ".png", ".webp"} {
		cand := filepath.Join(dir, stem+ext)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Size() > 0 {
			return cand, ext
		}
	}
	return "", ""
}

func (b *StoreBackend) writeDiskCachedCover(ctx context.Context, stem string, raw []byte, extOrCT string) {
	dir := b.diskCoverCacheDir(ctx)
	if dir == "" || stem == "" || len(raw) == 0 {
		return
	}
	ext := ".jpg"
	lower := strings.ToLower(extOrCT)
	switch {
	case strings.Contains(lower, "png"):
		ext = ".png"
	case strings.Contains(lower, "webp"):
		ext = ".webp"
	}
	dst := filepath.Join(dir, stem+ext)
	_ = tagger.AtomicWriteFile(ctx, dst, raw, 0o644, nil)
	pruneDiskCoverCache(dir, 14*24*time.Hour, 256<<20)
}

func pruneDiskCoverCache(dir string, maxAge time.Duration, maxBytes int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type cacheFile struct {
		path string
		size int64
		mod  time.Time
	}
	cutoff := time.Now().Add(-maxAge)
	var kept []cacheFile
	var total int64
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, iErr := ent.Info()
		if iErr != nil {
			continue
		}
		full := filepath.Join(dir, ent.Name())
		if maxAge > 0 && info.ModTime().Before(cutoff) {
			_ = os.Remove(full)
			continue
		}
		kept = append(kept, cacheFile{path: full, size: info.Size(), mod: info.ModTime()})
		total += info.Size()
	}
	if maxBytes <= 0 || total <= maxBytes {
		return
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].mod.Before(kept[j].mod) })
	for _, f := range kept {
		if total <= maxBytes {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
		}
	}
}

func (b *StoreBackend) isCAAKnownMissing(ctx context.Context, mbid string) bool {
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return false
	}
	if _, _, negHit := b.getCachedRemoteCover("caa:" + norm); negHit {
		return true
	}
	var missing bool
	if ok, _ := b.getCachedStateJSON(ctx, "caa_missing:"+norm, 7*24*time.Hour, &missing); ok && missing {
		return true
	}
	return false
}

func fetchCAACoverURL(ctx context.Context, cli *http.Client, budget httpclient.ProviderBudget, targetURL string) (data []byte, ct string, status int, err error) {
	raw, err := httpclient.DoBytes(ctx, cli, httpclient.JSONRequest{
		URL:      targetURL,
		MaxBytes: 4 << 20,
		Budget:   budget,
		Provider: "caa",
		Spacing:  500 * time.Millisecond,
		Headers:  map[string]string{"User-Agent": httpclient.DefaultUserAgent},
	})
	if err != nil {
		var se *httpclient.HTTPStatusError
		if errors.As(err, &se) {
			if se.StatusCode == http.StatusNotFound {
				domain.Debugf("coverart: caa 404 for %s", targetURL)
			}
			return nil, "", se.StatusCode, nil
		}
		return nil, "", 0, err
	}
	if len(raw) == 0 {
		return nil, "", http.StatusOK, nil
	}
	return raw, http.DetectContentType(raw), http.StatusOK, nil
}

func (b *StoreBackend) isCAACooldownActive() bool {
	b.coverMu.Lock()
	defer b.coverMu.Unlock()
	return time.Now().Before(b.caaCooldownUntil)
}

func (b *StoreBackend) setCAACooldown(d time.Duration) {
	b.coverMu.Lock()
	b.caaCooldownUntil = time.Now().Add(d)
	b.coverMu.Unlock()
}

func (b *StoreBackend) fetchRemoteCoverFromCAA(ctx context.Context, norm string) remoteCoverResult {
	// Detach from a single caller's cancellation so shared singleflight waiters finish cleanly.
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), remoteCoverTimeout)
	defer cancel()

	cli, sem, base := b.ensureCoverHTTP()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-fetchCtx.Done():
		return remoteCoverResult{}
	}

	urls := []string{
		base + "/release-group/" + norm + "/front-250",
		base + "/release/" + norm + "/front-250",
	}
	for idx, u := range urls {
		raw, ct, status, err := fetchCAACoverURL(fetchCtx, cli, b.budget, u)
		if err != nil {
			return remoteCoverResult{}
		}
		if len(raw) > 0 {
			return remoteCoverResult{data: raw, ct: ct}
		}
		if status == http.StatusForbidden || status == http.StatusTooManyRequests {
			b.setCAACooldown(30 * time.Second)
			return remoteCoverResult{}
		}
		if status != http.StatusNotFound {
			return remoteCoverResult{}
		}
		if idx == len(urls)-1 {
			return remoteCoverResult{notFound: true}
		}
	}
	return remoteCoverResult{}
}

func (b *StoreBackend) lookupRemoteCoverCache(ctx context.Context, norm string) ([]byte, string, bool) {
	key := "caa:" + norm
	if data, ct, ok := b.getCachedRemoteCover(key); ok {
		return data, ct, true
	}
	if lp, _ := b.readDiskCachedCover(ctx, "cover-"+norm); lp != "" {
		if raw, err := os.ReadFile(lp); err == nil && len(raw) > 0 {
			entry := newCachedCover(raw, "")
			b.coverMu.Lock()
			b.putCoverCacheLocked(key, entry)
			b.coverMu.Unlock()
			return raw, entry.ct, true
		}
	}
	if b.isCAAKnownMissing(ctx, norm) || b.isCAACooldownActive() {
		return nil, "", true
	}
	return nil, "", false
}

// FetchRemoteCoverCachedAsync returns a cached/disk remote cover immediately or queues a
// coalesced background CAA lookup without blocking HTTP requests on uncached 404s.
func (b *StoreBackend) FetchRemoteCoverCachedAsync(ctx context.Context, mbid string) ([]byte, string) {
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return nil, ""
	}
	if data, ct, skipRemote := b.lookupRemoteCoverCache(ctx, norm); skipRemote {
		return data, ct
	}
	syncKey := "cover:" + norm
	b.cat.mu.Lock()
	if b.cat.relSyncRunning == nil {
		b.cat.relSyncRunning = make(map[string]bool)
	}
	if b.cat.relSyncRunning[syncKey] {
		b.cat.mu.Unlock()
		return nil, ""
	}
	b.cat.relSyncRunning[syncKey] = true
	b.cat.mu.Unlock()

	b.goTracked(ctx, func(bgCtx context.Context) {
		defer func() {
			b.cat.mu.Lock()
			delete(b.cat.relSyncRunning, syncKey)
			b.cat.mu.Unlock()
		}()
		fetchCtx, cancel := context.WithTimeout(httpclient.WithInteractivePriority(bgCtx), remoteCoverTimeout)
		defer cancel()
		_, _ = b.FetchRemoteCover(fetchCtx, norm)
	})
	return nil, ""
}

// FetchRemoteCover implements FetchRemoteCover.
func (b *StoreBackend) FetchRemoteCover(ctx context.Context, mbid string) ([]byte, string) {
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return nil, ""
	}
	if data, ct, skipRemote := b.lookupRemoteCoverCache(ctx, norm); skipRemote {
		return data, ct
	}
	key := "caa:" + norm

	ch := b.coverSF.DoChan(key, func() (any, error) {
		return b.fetchRemoteCoverFromCAA(ctx, norm), nil
	})
	var res remoteCoverResult
	select {
	case <-ctx.Done():
		return nil, ""
	case sfRes := <-ch:
		res, _ = sfRes.Val.(remoteCoverResult)
	}
	if len(res.data) == 0 && !res.notFound {
		return nil, ""
	}

	b.coverMu.Lock()
	b.putCoverCacheLocked(key, newCachedCover(res.data, res.ct))
	b.coverMu.Unlock()
	if res.notFound {
		if b.st != nil && b.st.HasDB() {
			_ = b.st.State().SetJSON(ctx, "caa_missing:"+norm, true)
		}
	}
	if len(res.data) > 0 {
		b.writeDiskCachedCover(ctx, "cover-"+norm, res.data, res.ct)
	}
	return res.data, res.ct
}

// ResolveCover implements ResolveCover.
func (b *StoreBackend) ResolveCover(ctx context.Context, mbid string) (string, []byte, string) {
	paths, _ := b.releaseTrackPaths(ctx, mbid)
	seenDirs := make(map[string]struct{}, 4)
	for _, p := range paths {
		dir := filepath.Dir(p)
		if _, seen := seenDirs[dir]; seen {
			continue
		}
		seenDirs[dir] = struct{}{}
		if cand, ext := findSidecarCover(dir); cand != "" {
			domain.Debugf("covers: resolved sidecar mbid=%s path=%s", mbid, cand)
			return cand, nil, ext
		}
	}
	if len(paths) > 0 {
		if data, ext := b.extractEmbeddedCoverCached(ctx, paths[0]); len(data) > 0 {
			return "", data, ext
		}
	}
	return "", nil, ""
}

// ResolveTrackCover implements ResolveTrackCover.
func (b *StoreBackend) ResolveTrackCover(ctx context.Context, trackID int64) (string, []byte, string) {
	if b.st == nil || !b.st.HasDB() || trackID <= 0 {
		return "", nil, ""
	}
	p, err := b.st.Tracks().GetTrackPathByID(ctx, trackID)
	if err != nil || p == "" {
		return "", nil, ""
	}
	if cand, ext := tagger.FindLoosieSidecarCover(p); cand != "" {
		return cand, nil, ext
	}
	if tagger.IsLoosiePath(p) {
		if data, ext := b.extractEmbeddedCoverCached(ctx, p); len(data) > 0 {
			return "", data, ext
		}
		return "", nil, ""
	}
	if cand, ext := findSidecarCover(filepath.Dir(p)); cand != "" {
		return cand, nil, ext
	}
	if data, ext := b.extractEmbeddedCoverCached(ctx, p); len(data) > 0 {
		return "", data, ext
	}
	return "", nil, ""
}

func (b *StoreBackend) ensureCoverRegistry() *coverart.Registry {
	b.coverMu.Lock()
	defer b.coverMu.Unlock()
	if b.coverRegistry == nil {
		b.coverRegistry = coverart.NewDefaultRegistry(httpclient.NewClient(8 * time.Second))
	}
	b.coverRegistry.SetProviderBudget(b.budget)
	return b.coverRegistry
}

func (b *StoreBackend) preferredCoverMBIDs(ctx context.Context, rgMBID string) []string {
	if !domain.IsValidMBID(rgMBID) {
		return nil
	}
	b.mu.RLock()
	cat := b.catalog
	b.mu.RUnlock()
	if cat == nil {
		return nil
	}
	rgCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	rels, err := cat.GetReleaseGroupReleases(rgCtx, rgMBID)
	cancel()
	if err != nil {
		return nil
	}
	var ids []string
	for _, r := range mb.SortReleasesForCoverArt(rels) {
		if id := domain.NormalizeMBID(r.MBID); domain.IsValidMBID(id) {
			ids = append(ids, id)
			if len(ids) >= 5 {
				break
			}
		}
	}
	return ids
}

func (b *StoreBackend) populateReleaseCoverQuery(ctx context.Context, mbid string, q *coverart.Query) {
	if rel, ok, err := b.st.Artists().GetRelease(ctx, mbid); err == nil && ok {
		q.ReleaseGroupMBID = rel.ReleaseGroupMBID
		q.Artist = rel.ArtistCredit
		q.Album = rel.Title
	}
	if tracks, err := b.st.Tracks().ListTracksByReleaseMBID(ctx, mbid); err == nil && len(tracks) > 0 {
		q.TrackPath = tracks[0].Path
		if q.Artist == "" {
			q.Artist = domain.FirstNonEmpty(tracks[0].AlbumArtist, tracks[0].ArtistCredit)
		}
		if q.Album == "" {
			q.Album = tracks[0].AlbumTitle
		}
		if q.ReleaseGroupMBID == "" {
			q.ReleaseGroupMBID = tracks[0].ReleaseGroupMBID
		}
	}
	q.PreferredReleaseMBIDs = b.preferredCoverMBIDs(ctx, q.ReleaseGroupMBID)
}

func (b *StoreBackend) populateCoverQuery(ctx context.Context, mbid string, trackID int64, q *coverart.Query) (string, bool) {
	if b.st == nil || !b.st.HasDB() {
		return "", false
	}
	if domain.IsValidMBID(mbid) {
		b.populateReleaseCoverQuery(ctx, mbid, q)
		return "", false
	}
	if trackID <= 0 {
		return "", false
	}
	tr, ok, err := b.st.Tracks().GetTrackByID(ctx, trackID)
	if err != nil || !ok {
		return "", false
	}
	q.Artist = tr.ArtistCredit
	q.Album = tr.AlbumTitle
	q.TrackPath = tr.Path
	if domain.IsValidMBID(tr.ReleaseMBID) {
		return tr.ReleaseMBID, true
	}
	return "", false
}

// ProposeAlbumCovers implements ProposeAlbumCovers.
func (b *StoreBackend) ProposeAlbumCovers(ctx context.Context, releaseMBID string, trackID int64) []CoverCandidate {
	mbid := domain.NormalizeMBID(releaseMBID)
	var q coverart.Query
	q.ReleaseMBID = mbid
	if redirectMBID, ok := b.populateCoverQuery(ctx, mbid, trackID, &q); ok {
		return b.ProposeAlbumCovers(ctx, redirectMBID, 0)
	}
	cacheKey := "cover_proposals_remote:" + mbid
	if mbid == "" && trackID > 0 {
		cacheKey = fmt.Sprintf("cover_proposals_remote:track:%d", trackID)
	}
	var cached []CoverCandidate
	if ok, _ := b.getCachedStateJSON(ctx, cacheKey, releaseCacheTTL, &cached); ok && len(cached) > 0 {
		localCands := b.localCoverProposalsForQuery(ctx, q, mbid, trackID)
		return append(localCands, cached...)
	}
	cfg := b.GetCoverArtConfig(ctx)
	start := time.Now()
	found := b.ensureCoverRegistry().Search(ctx, q, cfg)
	domain.Debugf("covers: candidates mbid=%s track_id=%d found=%d dur=%s", mbid, trackID, len(found), time.Since(start).Round(time.Millisecond))
	var localOut, remoteOut []CoverCandidate
	for _, c := range found {
		cand := CoverCandidate{
			URL:      c.URL,
			Thumb:    c.Thumb,
			Source:   c.Source,
			Label:    c.Label,
			Width:    c.Width,
			Height:   c.Height,
			Provider: c.Provider,
		}
		if strings.EqualFold(c.Provider, "local") {
			localOut = append(localOut, cand)
		} else {
			remoteOut = append(remoteOut, cand)
		}
	}
	sort.SliceStable(remoteOut, func(i, j int) bool {
		return (remoteOut[i].Width * remoteOut[i].Height) > (remoteOut[j].Width * remoteOut[j].Height)
	})
	RewriteLocalCoverProposals(localOut, mbid, trackID)
	if len(remoteOut) > 0 {
		_ = b.setStateJSON(ctx, cacheKey, remoteOut)
	} else if domain.IsValidMBID(mbid) {
		_ = b.setStateJSON(ctx, "caa_missing:"+mbid, true)
	}
	return append(localOut, remoteOut...)
}

func (b *StoreBackend) localCoverProposalsForQuery(ctx context.Context, q coverart.Query, mbid string, trackID int64) []CoverCandidate {
	if strings.TrimSpace(q.TrackPath) == "" {
		return nil
	}
	found, _ := (&coverart.LocalSidecarProvider{}).Search(ctx, q, coverart.DefaultConfig())
	if len(found) == 0 {
		return nil
	}
	out := make([]CoverCandidate, 0, len(found))
	for _, c := range found {
		out = append(out, CoverCandidate{
			URL: c.URL, Thumb: c.Thumb, Source: c.Source, Label: c.Label,
			Width: c.Width, Height: c.Height, Provider: c.Provider,
		})
	}
	RewriteLocalCoverProposals(out, mbid, trackID)
	return out
}

// RewriteLocalCoverProposals rewrites local cover candidate paths to HTTP URLs.
func RewriteLocalCoverProposals(cands []CoverCandidate, mbid string, trackID int64) {
	var serveURL string
	switch {
	case domain.IsValidMBID(mbid):
		serveURL = "/covers/" + mbid
	case trackID > 0:
		serveURL = "/covers/track/" + strconv.FormatInt(trackID, 10)
	}
	for i := range cands {
		if strings.EqualFold(cands[i].Provider, "local") && (strings.HasPrefix(cands[i].Thumb, "file://") || strings.HasPrefix(cands[i].URL, "file://")) {
			cands[i].Thumb = serveURL
			cands[i].URL = serveURL
		}
	}
}

func hasCoverSidecar(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	checkDir := func(d string) bool {
		for _, name := range []string{"cover.jpg", "cover.jpeg", "cover.png", "folder.jpg", "folder.png"} {
			if st, err := os.Stat(filepath.Join(d, name)); err == nil && st.Size() > 0 {
				return true
			}
		}
		return false
	}
	if checkDir(dir) {
		return true
	}
	base := strings.ToLower(strings.TrimSpace(filepath.Base(dir)))
	if strings.HasPrefix(base, "disc") || strings.HasPrefix(base, "disk") || strings.HasPrefix(base, "cd") {
		if parent := filepath.Dir(dir); parent != "" && parent != dir {
			return checkDir(parent)
		}
	}
	return false
}

func (b *StoreBackend) resolveCoverTargetDir(ctx context.Context, releaseMBID string, trackID int64) string {
	if b.st == nil || !b.st.HasDB() {
		return ""
	}
	mbid := domain.NormalizeMBID(releaseMBID)
	if trackID > 0 {
		if p, err := b.st.Tracks().GetTrackPathByID(ctx, trackID); err == nil && strings.TrimSpace(p) != "" {
			return filepath.Dir(p)
		}
	}
	if domain.IsValidMBID(mbid) {
		if paths, err := b.st.Tracks().ListPathsByReleaseMBID(ctx, mbid); err == nil && len(paths) > 0 && strings.TrimSpace(paths[0]) != "" {
			return filepath.Dir(paths[0])
		}
	}
	return ""
}

func isLocalImageFileName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return true
	default:
		return false
	}
}

// ListLocalDirectoryImages returns image filenames already stored in the target album/track directory.
func (b *StoreBackend) ListLocalDirectoryImages(ctx context.Context, releaseMBID string, trackID int64) []string {
	dir := b.resolveCoverTargetDir(ctx, releaseMBID, trackID)
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, ent := range entries {
		if !ent.IsDir() && isLocalImageFileName(ent.Name()) {
			out = append(out, ent.Name())
		}
	}
	sort.Strings(out)
	domain.Debugf("covers: scanned dir=%s local_images=%d", dir, len(out))
	return out
}

// ResolveLocalDirectoryImage validates and resolves a filename inside the album/track directory.
func (b *StoreBackend) ResolveLocalDirectoryImage(ctx context.Context, releaseMBID string, trackID int64, name string) (string, error) {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == ".." || base != strings.TrimSpace(name) || !isLocalImageFileName(base) {
		return "", fmt.Errorf("invalid image filename")
	}
	dir := b.resolveCoverTargetDir(ctx, releaseMBID, trackID)
	if dir == "" {
		return "", fmt.Errorf("target directory unavailable")
	}
	cand := filepath.Join(dir, base)
	info, err := os.Stat(cand)
	if err != nil || info.IsDir() || info.Size() <= 0 {
		return "", fmt.Errorf("local image not found")
	}
	return cand, nil
}

func (b *StoreBackend) artistNameAndAliases(ctx context.Context, mbid, name string) (string, []string) {
	var aliases []string
	if domain.IsValidMBID(mbid) {
		var cached ArtistDetailView
		if ok, _ := b.getStateJSON(ctx, "mb_artist_cache:"+domain.NormalizeMBID(mbid), &cached); ok {
			if name == "" {
				name = domain.FirstNonEmpty(cached.Artist.Name, cached.Profile.Name)
			}
			aliases = append(aliases, cached.Profile.Aliases...)
		}
	}
	return name, aliases
}

// ResolveArtistCover locates `<MusicRoot>/<Artist>/folder.jpg`, checks disk/negative caches,
// fetches remote artist photos via Fanart.tv/Wikimedia/Deezer with singleflight coalescing,
// and falls back to a clean monogram SVG avatar (never random album covers).
func (b *StoreBackend) ResolveArtistCover(ctx context.Context, mbid, name string) (string, []byte, string) {
	cfg := b.loadDirectoryConfig(ctx)
	resolvedName, aliases := b.artistNameAndAliases(ctx, mbid, name)
	for _, root := range append([]string{cfg.MusicRoot}, cfg.ReadOnlyRoots...) {
		if strings.TrimSpace(root) == "" {
			continue
		}
		if lp, ext := tagger.FindArtistCover(root, resolvedName, aliases...); lp != "" {
			return lp, nil, ext
		}
	}

	normMBID := domain.NormalizeMBID(mbid)
	cacheStem := artistCoverCacheStem(normMBID, resolvedName)
	if lp, ext := b.readDiskCachedCover(ctx, cacheStem); lp != "" {
		return lp, nil, ext
	}
	negKey := "artist_neg:" + cacheStem
	_, _, negHit := b.getCachedRemoteCover(negKey)
	if !negHit && (domain.IsValidMBID(normMBID) || resolvedName != "") {
		if raw, ext := b.fetchRemoteArtistCoverCached(ctx, cacheStem, negKey, normMBID, resolvedName); len(raw) > 0 {
			return "", raw, ext
		}
	}

	if strings.TrimSpace(resolvedName) != "" {
		return "", renderArtistAvatarSVG(resolvedName), ".svg"
	}
	return "", nil, ""
}

func artistCoverCacheStem(normMBID, name string) string {
	if domain.IsValidMBID(normMBID) {
		return "artist-" + normMBID
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(name))))
	return "artist-" + hex.EncodeToString(sum[:8])
}

func (b *StoreBackend) fetchRemoteArtistCoverCached(ctx context.Context, cacheStem, negKey, normMBID, name string) ([]byte, string) {
	cli, _, _ := b.ensureCoverHTTP()
	var imgURLs []string
	if domain.IsValidMBID(normMBID) {
		var cached ArtistDetailView
		if ok, _ := b.getStateJSON(ctx, "mb_artist_cache:"+normMBID, &cached); ok {
			imgURLs = cached.Profile.ImageURLs
		}
	}
	coverCfg := b.GetCoverArtConfig(ctx)
	sfVal, _, _ := b.coverSF.Do("fetch:"+cacheStem, func() (any, error) {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
		defer cancel()
		raw, ext := coverart.FetchArtistPhoto(fetchCtx, cli, b.budget, normMBID, name, coverCfg, imgURLs)
		return remoteCoverResult{data: raw, ct: ext, notFound: len(raw) == 0}, nil
	})
	res, _ := sfVal.(remoteCoverResult)
	if len(res.data) > 0 {
		b.writeDiskCachedCover(ctx, cacheStem, res.data, res.ct)
		return res.data, res.ct
	}
	if negKey != "" {
		b.coverMu.Lock()
		b.putCoverCacheLocked(negKey, cachedCover{checkedAt: time.Now()})
		b.coverMu.Unlock()
	}
	return nil, ""
}

func renderArtistAvatarSVG(name string) []byte {
	initial := "♪"
	trimmed := strings.TrimSpace(name)
	if trimmed != "" {
		if r, _ := utf8.DecodeRuneInString(trimmed); r != utf8.RuneError {
			initial = strings.ToUpper(string(r))
		}
	}
	svg := fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 120"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0%%" stop-color="#1f2937"/><stop offset="100%%" stop-color="#312e81"/></linearGradient></defs><rect width="120" height="120" rx="12" fill="url(#g)"/><text x="60" y="72" text-anchor="middle" font-family="system-ui,sans-serif" font-size="48" font-weight="700" fill="#e5e7eb">%s</text></svg>`,
		html.EscapeString(initial),
	)
	return []byte(svg)
}

// SaveArtistCover persists an uploaded/fetched artist photo at `<MusicRoot>/<Artist>/folder<ext>` atomically.
func (b *StoreBackend) SaveArtistCover(ctx context.Context, mbid, name string, data []byte, ext string) error {
	cfg := b.loadDirectoryConfig(ctx)
	if strings.TrimSpace(cfg.MusicRoot) == "" {
		return fmt.Errorf("writable music_root not configured")
	}
	resolvedName, aliases := b.artistNameAndAliases(ctx, mbid, name)
	if strings.TrimSpace(resolvedName) == "" {
		return fmt.Errorf("artist name required")
	}
	existingCover, _ := tagger.FindArtistCover(cfg.MusicRoot, resolvedName, aliases...)
	backupPath, existed := b.stageFileBackup(ctx, existingCover)
	dst, err := tagger.SaveArtistCover(ctx, cfg.MusicRoot, resolvedName, data, ext, b.guard, aliases...)
	if err != nil {
		return err
	}
	b.recordFileOverwriteAudit(ctx, "cover_write", dst, backupPath, existed, "artist cover updated")
	return nil
}
