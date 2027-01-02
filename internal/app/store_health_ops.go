package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

// DeleteDuplicate implements DeleteDuplicate.
func (b *StoreBackend) DeleteDuplicate(ctx context.Context, targetPath string) error {
	_, err := b.DeleteDuplicatesBulk(ctx, []string{targetPath})
	return err
}

// DeleteDuplicatesBulk implements DeleteDuplicatesBulk.
func (b *StoreBackend) DeleteDuplicatesBulk(ctx context.Context, targetPaths []string) (int, error) {
	resolved := make([]string, 0, len(targetPaths))
	for _, p := range targetPaths {
		r, err := b.guard.AssertWritablePath(p)
		if err != nil {
			return 0, err
		}
		resolved = append(resolved, r)
	}
	deleted := 0
	defer func() {
		if deleted > 0 {
			b.diag.invalidateDups()
			b.triggerSubsonicScan(ctx)
		}
	}()
	for _, r := range resolved {
		if err := b.deleteTrackFileWithAudit(ctx, 0, r, "delete_duplicate", "deleted duplicate track"); err != nil {
			return deleted, fmt.Errorf("remove duplicate %s: %w", r, err)
		}
		deleted++
	}
	return deleted, nil
}

// TrackStreamPath implements TrackStreamPath.
func (b *StoreBackend) TrackStreamPath(ctx context.Context, trackID int64) (string, DownloaderConfig, string, error) {
	path, err := b.trackPathByID(ctx, trackID)
	dc := b.loadDownloaderConfig(ctx)
	var artist, title string
	if b.st != nil && b.st.HasDB() {
		if tr, ok, qErr := b.st.Tracks().GetTrackByID(ctx, trackID); qErr != nil {
			log.Printf("web: TrackStreamPath query track %d: %v", trackID, qErr)
		} else if ok {
			artist = tr.ArtistCredit
			title = tr.TrackTitle
		}
	}
	if err == nil && path != "" {
		if _, stErr := os.Stat(path); stErr == nil {
			return path, dc, title, nil
		}
	}
	query := strings.TrimSpace(strings.TrimSpace(artist) + " " + strings.TrimSpace(title))
	return "", dc, query, err
}

// QuarantineStreamPath implements QuarantineStreamPath.
func (b *StoreBackend) QuarantineStreamPath(path string) (string, error) {
	return b.AssertInQuarantineDir(b.bgCtxOr(context.Background()), path)
}

func (b *StoreBackend) acoustIDClient(ctx context.Context) *worker.AcoustIDClient {
	dc := b.loadDownloaderConfig(ctx)
	key := strings.TrimSpace(dc.AcoustIDAPIKey)

	b.mu.Lock()
	defer b.mu.Unlock()
	baseURL := b.acoustIDBaseURL
	if b.acoustIDInst != nil && b.acoustIDKey == key && b.acoustIDURL == baseURL {
		return b.acoustIDInst
	}
	cli := worker.NewAcoustIDClient(key, "fpcalc")
	if baseURL != "" {
		cli.BaseURL = baseURL
	}
	if b.budget != nil {
		cli.Budget = b.budget
	}
	b.acoustIDInst = cli
	b.acoustIDKey = key
	b.acoustIDURL = baseURL
	return cli
}

// LookupAcoustIDFile fingerprints a local audio file and queries AcoustID.
func (b *StoreBackend) LookupAcoustIDFile(ctx context.Context, path string) ([]worker.AcoustIDMatch, error) {
	return b.acoustIDClient(ctx).LookupFile(ctx, path)
}

// FingerprintQuarantine implements FingerprintQuarantine.
func (b *StoreBackend) FingerprintQuarantine(ctx context.Context, path string) ([]worker.AcoustIDMatch, error) {
	resolved, err := b.AssertInQuarantineDir(ctx, path)
	if err != nil {
		return nil, err
	}
	return b.acoustIDClient(ctx).LookupFile(ctx, resolved)
}

// FingerprintTrack fingerprints a library track by ID and queries AcoustID.
func (b *StoreBackend) FingerprintTrack(ctx context.Context, trackID int64) ([]worker.AcoustIDMatch, error) {
	if trackID <= 0 {
		return nil, fmt.Errorf("invalid track id")
	}
	p, err := b.trackPathByID(ctx, trackID)
	if err != nil {
		return nil, err
	}
	return b.acoustIDClient(ctx).LookupFile(ctx, p)
}

type acoustidReleaseVote struct {
	match worker.AcoustIDMatch
	hits  int
}

func dedupePositiveTrackIDs(trackIDs []int64, limit int) []int64 {
	var unique []int64
	seen := make(map[int64]bool, limit)
	for _, id := range trackIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
		if len(unique) >= limit {
			break
		}
	}
	return unique
}

func accumulateReleaseVotes(matches []worker.AcoustIDMatch, votes map[string]*acoustidReleaseVote) {
	seenInTrack := make(map[string]bool)
	for _, m := range matches {
		for _, rel := range m.Releases {
			relID := domain.NormalizeMBID(rel.ID)
			if !domain.IsValidMBID(relID) || seenInTrack[relID] {
				continue
			}
			seenInTrack[relID] = true
			if v, ok := votes[relID]; ok {
				v.hits++
				if m.Score > v.match.Score {
					v.match.Score = m.Score
				}
				continue
			}
			copyM := m
			copyM.ReleaseMBID = relID
			copyM.ReleaseTitle = domain.FirstNonEmpty(rel.Title, m.Album, m.Title)
			copyM.ReleaseCountry = rel.Country
			copyM.TrackCount = rel.TrackCount
			votes[relID] = &acoustidReleaseVote{match: copyM, hits: 1}
		}
	}
}

// FingerprintAlbumTracks fingerprints up to 3 library tracks and ranks candidate releases by consensus.
func (b *StoreBackend) FingerprintAlbumTracks(ctx context.Context, trackIDs []int64) ([]worker.AcoustIDMatch, error) {
	unique := dedupePositiveTrackIDs(trackIDs, 3)
	if len(unique) == 0 {
		return nil, fmt.Errorf("no library tracks available to fingerprint")
	}
	cli := b.acoustIDClient(ctx)
	votes := make(map[string]*acoustidReleaseVote)
	var fallback []worker.AcoustIDMatch
	var lastErr error
	for _, tid := range unique {
		p, err := b.trackPathByID(ctx, tid)
		if err != nil {
			lastErr = err
			continue
		}
		matches, err := cli.LookupFile(ctx, p)
		if err != nil {
			lastErr = err
			continue
		}
		fallback = append(fallback, matches...)
		accumulateReleaseVotes(matches, votes)
	}
	if len(votes) == 0 {
		if len(fallback) == 0 && lastErr != nil {
			return nil, lastErr
		}
		return fallback, nil
	}
	ranked := make([]*acoustidReleaseVote, 0, len(votes))
	for _, v := range votes {
		ranked = append(ranked, v)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].hits != ranked[j].hits {
			return ranked[i].hits > ranked[j].hits
		}
		return ranked[i].match.Score > ranked[j].match.Score
	})
	out := make([]worker.AcoustIDMatch, 0, len(ranked))
	for _, r := range ranked {
		out = append(out, r.match)
		if len(out) >= 12 {
			break
		}
	}
	return out, nil
}

// TrackSpectrogramPNG implements TrackSpectrogramPNG.
func (b *StoreBackend) TrackSpectrogramPNG(ctx context.Context, trackID int64) ([]byte, error) {
	p, err := b.trackPathByID(ctx, trackID)
	if err != nil {
		return nil, err
	}
	cacheDir := b.diskCoverCacheDir(ctx)
	var cachePath string
	if cacheDir != "" {
		cachePath = filepath.Join(cacheDir, fmt.Sprintf("spec-%d.png", trackID))
		if info, sErr := os.Stat(cachePath); sErr == nil && info.Size() > 0 && time.Since(info.ModTime()) < 7*24*time.Hour {
			if raw, rErr := os.ReadFile(cachePath); rErr == nil && len(raw) > 0 {
				return raw, nil
			}
		}
	}
	tmp, err := os.CreateTemp("", "md-spec-*.png")
	if err != nil {
		return nil, fmt.Errorf("create temp spectrogram: %w", err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-y", "-i", p, "-t", "90", "-lavfi", "showspectrumpic=s=640x240:legend=1", tmpPath)
	if _, err := cmd.CombinedOutput(); err != nil {
		cmd2 := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-y", "-i", p, "-t", "90", "-lavfi", "showspectrumpic=s=640x240:legend=0", tmpPath)
		if out2, err2 := cmd2.CombinedOutput(); err2 != nil {
			msg := compactFFmpegStderr(out2)
			if isCorruptFFmpegError(err2, out2) {
				return nil, fmt.Errorf("%w: %s", ErrCorruptAudioInput, msg)
			}
			return nil, fmt.Errorf("ffmpeg spectrogram: %w (%s)", err2, msg)
		}
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("read spectrogram png: %w", err)
	}
	if cachePath != "" && len(data) > 0 {
		ro := false
		if b.guard != nil {
			var rErr error
			ro, rErr = b.guard.IsReadOnlyPath(cachePath)
			if rErr != nil {
				ro = true
			}
		}
		if !ro {
			_ = tagger.AtomicWriteFile(ctx, cachePath, data, 0o644, nil)
			pruneDiskCoverCache(cacheDir, 14*24*time.Hour, 256<<20)
		}
	}
	return data, nil
}

// ErrCorruptAudioInput indicates an audio file is corrupt or unreadable by ffmpeg.
var ErrCorruptAudioInput = errors.New("corrupt or unreadable audio input")

func compactFFmpegStderr(raw []byte) string {
	s := strings.Join(strings.Fields(string(raw)), " ")
	if len(s) > 240 {
		return s[:237] + "..."
	}
	return s
}

func isCorruptFFmpegError(err error, out []byte) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(string(out))
	for _, tok := range []string{
		"invalid data found when processing input",
		"moov atom not found",
		"error reading header",
		"could not find codec parameters",
		"end of file",
		"truncated",
	} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == 183
}

// TranscodeCheckResult represents TranscodeCheckResult data.
type TranscodeCheckResult struct {
	Status      string  `json:"status"`
	LowBandDB   float64 `json:"low_band_db"`
	HighBandDB  float64 `json:"high_band_db"`
	ShelfDropDB float64 `json:"shelf_drop_db"`
	Note        string  `json:"note"`
}

// CheckTrackTranscode implements CheckTrackTranscode.
func (b *StoreBackend) CheckTrackTranscode(ctx context.Context, trackID int64) (TranscodeCheckResult, error) {
	p, err := b.trackPathByID(ctx, trackID)
	if err != nil {
		return TranscodeCheckResult{}, err
	}
	if strings.ToLower(filepath.Ext(p)) != ".flac" {
		return TranscodeCheckResult{Status: "not_flac", Note: "Only lossless FLAC files are checked for lossy transcode shelves."}, nil
	}
	measureRMS := func(filter string) (float64, bool) {
		cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-nostats", "-i", p, "-t", "60", "-af", filter+",astats=metadata=0:reset=0", "-f", "null", "-")
		out, _ := cmd.CombinedOutput()
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "RMS level dB:") {
				parts := strings.Split(line, "RMS level dB:")
				if len(parts) > 1 {
					if v, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64); err == nil {
						return v, true
					}
				}
			}
		}
		return -90, false
	}
	lowDB, ok1 := measureRMS("lowpass=f=15000")
	highDB, ok2 := measureRMS("highpass=f=16500")
	if !ok1 || !ok2 {
		return TranscodeCheckResult{Status: "unknown", Note: "Could not measure spectral bands via ffmpeg."}, nil
	}
	drop := lowDB - highDB
	res := TranscodeCheckResult{
		LowBandDB:   lowDB,
		HighBandDB:  highDB,
		ShelfDropDB: drop,
	}
	if drop > 45.0 && highDB < -72.0 {
		res.Status = "suspect_transcode"
		res.Note = fmt.Sprintf("Sharp >16.5kHz drop (%.1f dB cliff). Inspect spectrogram — lo-fi or vintage masters can also trigger this.", drop)
	} else {
		res.Status = "clean"
		res.Note = fmt.Sprintf("Natural high-frequency rolloff (%.1f dB delta).", drop)
	}
	return res, nil
}

// GetLibraryHealth loads only the fast badge counts plus the active health tab's paginated data.
func (b *StoreBackend) GetLibraryHealth(ctx context.Context, tab string, page, limit int) (LibraryHealthView, error) {
	var out LibraryHealthView
	switch strings.ToLower(strings.TrimSpace(tab)) {
	case "jobs", "corrupt", "missing_tags", "missing_covers", "missing_mbids", "missing_mbids_dismissed":
		tab = strings.ToLower(strings.TrimSpace(tab))
	default:
		tab = "overview"
	}
	if page < 1 {
		page = 1
	}
	if limit <= 0 {
		limit = 50
	}
	offset := (page - 1) * limit

	var wg sync.WaitGroup
	var dbErr error
	if snap := b.peekLibrarySnapshot(); snap != nil {
		b.collectHealthFromSnapshotTab(ctx, snap, tab, page, limit, &out)
	} else if b.st != nil && b.st.HasDB() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dbErr = b.collectHealthFromDBTab(ctx, tab, page, limit, offset, &out)
		}()
	}

	if b.st != nil && b.st.HasDB() && tab == "jobs" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.populateHealthJobsPage(ctx, &out, limit, offset)
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		out.Diagnostics = b.collectHealthDiagnostics(ctx)
	}()
	wg.Wait()
	if dbErr != nil {
		return out, dbErr
	}
	if out.JobsTotal == 0 {
		out.JobsTotal = out.Diagnostics.FailedJobs + out.Diagnostics.StaleJobs
	}

	if tab != "missing_covers" {
		b.lib.mu.RLock()
		if total, ok := b.lib.missingCovers.get(5*time.Minute, time.Now()); ok {
			out.MissingCoversTotal = total
		}
		b.lib.mu.RUnlock()
	}

	return out, nil
}

func (b *StoreBackend) loadPersistedHealthCounts(ctx context.Context, seq uint64, ttl time.Duration) (healthTabCounts, bool) {
	var saved struct {
		Seq           uint64 `json:"seq"`
		Corrupt       int    `json:"corrupt"`
		MissingTags   int    `json:"missing_tags"`
		MissingMBIDs  int    `json:"missing_mbids"`
		MissingCovers int    `json:"missing_covers"`
	}
	if ok, _ := b.getCachedStateJSON(ctx, store.StateKeyHealthCounts, ttl, &saved); !ok {
		return healthTabCounts{}, false
	}
	if saved.Seq != seq {
		return healthTabCounts{}, false
	}
	return healthTabCounts{
		corrupt:       saved.Corrupt,
		missingTags:   saved.MissingTags,
		missingMBIDs:  saved.MissingMBIDs,
		missingCovers: saved.MissingCovers,
	}, true
}

func (b *StoreBackend) collectHealthFromSnapshotTab(ctx context.Context, snap *librarySnapshot, tab string, page, limit int, out *LibraryHealthView) {
	var corruptAll, missingTagsAll, missingMBIDsAll []LibraryTrackRow
	var dirRep map[string]LibraryTrackRow
	var dirCounts map[string]int
	var dirs []string
	if tab == "missing_covers" {
		dirRep = make(map[string]LibraryTrackRow)
		dirCounts = make(map[string]int)
	}

	for _, tr := range snap.allTracks {
		if tr.DurationMS <= 0 {
			out.CorruptTotal++
			if tab == "corrupt" {
				corruptAll = append(corruptAll, tr)
			}
		}
		if tr.ArtistCredit == "Unknown Artist" || tr.AlbumTitle == "Unknown Album" || tr.TrackNumber <= 0 {
			out.MissingTagsTotal++
			if tab == "missing_tags" {
				missingTagsAll = append(missingTagsAll, tr)
			}
		}
		if tr.ReleaseMBID == "" && !tr.IgnoreMBMatching {
			out.MissingMBIDsTotal++
			if tab == "missing_mbids" {
				missingMBIDsAll = append(missingMBIDsAll, tr)
			}
		}
		if tr.ReleaseMBID == "" && tr.IgnoreMBMatching && tab == "missing_mbids_dismissed" {
			missingMBIDsAll = append(missingMBIDsAll, tr)
		}
		if tab == "missing_covers" {
			dir := filepath.Dir(tr.Path)
			dirCounts[dir]++
			if _, exists := dirRep[dir]; !exists {
				dirRep[dir] = tr
				dirs = append(dirs, dir)
			}
		}
	}

	switch tab {
	case "corrupt":
		out.CorruptTracks, _ = PaginateSlice(corruptAll, page, limit, 50)
	case "missing_tags":
		out.MissingTags, _ = PaginateSlice(missingTagsAll, page, limit, 50)
	case "missing_mbids", "missing_mbids_dismissed":
		out.MissingMBIDAlbums = GroupMissingMBIDTracksByAlbum(missingMBIDsAll)
		out.MissingMBIDs = missingMBIDsAll
	case "missing_covers":
		out.MissingCovers, out.MissingCoversTotal = b.collectMissingCoversAll(ctx, dirs, dirRep, dirCounts)
	}
}

func (b *StoreBackend) loadHealthCountsCached(qCtx context.Context) (healthTabCounts, error) {
	const healthCountsTTL = 30 * time.Minute
	seq := b.currentLibrarySeq()
	b.lib.mu.RLock()
	hc, countsWarm := b.lib.healthCounts.getWithSeq(healthCountsTTL, seq, time.Now())
	b.lib.mu.RUnlock()
	if countsWarm {
		return hc, nil
	}

	ch := b.lib.healthSF.DoChan(fmt.Sprintf("counts:%d", seq), func() (any, error) {
		countsCtx, countsCancel := store.WithStatementTimeout(context.WithoutCancel(qCtx), 20*time.Second)
		defer countsCancel()
		if persisted, ok := b.loadPersistedHealthCounts(countsCtx, seq, healthCountsTTL); ok {
			b.lib.mu.Lock()
			b.lib.healthCounts.setWithSeq(persisted, seq, time.Now())
			b.lib.mu.Unlock()
			return persisted, nil
		}
		var loaded healthTabCounts
		var err0, err1, err2, err3 error
		var wg sync.WaitGroup
		wg.Add(4)
		go func() { defer wg.Done(); loaded.corrupt, err0 = b.st.Tracks().CountTracksWithZeroDuration(countsCtx) }()
		go func() {
			defer wg.Done()
			loaded.missingTags, err1 = b.st.Tracks().CountTracksWithMissingTags(countsCtx)
		}()
		go func() {
			defer wg.Done()
			loaded.missingMBIDs, err2 = b.st.Tracks().CountTracksMissingReleaseMBID(countsCtx)
		}()
		go func() { defer wg.Done(); loaded.missingCovers, err3 = b.st.Tracks().CountAlbumsMissingCover(countsCtx) }()
		wg.Wait()
		for _, err := range []error{err0, err1, err2, err3} {
			if err != nil {
				return healthTabCounts{}, err
			}
		}
		b.lib.mu.Lock()
		b.lib.healthCounts.setWithSeq(loaded, seq, time.Now())
		b.lib.mu.Unlock()
		_ = stateSet(countsCtx, b, store.StateKeyHealthCounts, map[string]any{
			"seq":            seq,
			"corrupt":        loaded.corrupt,
			"missing_tags":   loaded.missingTags,
			"missing_mbids":  loaded.missingMBIDs,
			"missing_covers": loaded.missingCovers,
			"updated_at":     time.Now().UTC().Format(time.RFC3339),
		})
		return loaded, nil
	})
	select {
	case <-qCtx.Done():
		return healthTabCounts{}, fmt.Errorf("load health counts: %w", qCtx.Err())
	case sfRes := <-ch:
		if sfRes.Err != nil {
			return healthTabCounts{}, fmt.Errorf("load health counts: %w", sfRes.Err)
		}
		loaded, _ := sfRes.Val.(healthTabCounts)
		return loaded, nil
	}
}

func (b *StoreBackend) buildMissingCoverRows(ctx context.Context, albRows []store.AlbumPageRow) []LibraryAlbumRow {
	rows := make([]LibraryAlbumRow, len(albRows))
	if len(albRows) == 0 {
		return rows
	}
	const maxWorkers = 8
	idxCh := make(chan int, len(albRows))
	for i := range albRows {
		idxCh <- i
	}
	close(idxCh)
	var wg sync.WaitGroup
	workers := min(maxWorkers, len(albRows))
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idxCh {
				if ctx.Err() != nil {
					return
				}
				rows[i] = b.buildMissingCoverRow(ctx, albRows[i])
			}
		}()
	}
	wg.Wait()
	return DeduplicateMissingCoverAlbums(rows)
}

func missingCoverAlbumKey(r LibraryAlbumRow) string {
	if rel := domain.NormalizeMBID(r.ReleaseMBID); domain.IsValidMBID(rel) {
		return "rel:" + rel
	}
	if rg := domain.NormalizeMBID(r.ReleaseGroupMBID); domain.IsValidMBID(rg) {
		return "rg:" + rg
	}
	return "meta:" + strings.ToLower(strings.TrimSpace(r.AlbumArtist)) + "||" + strings.ToLower(strings.TrimSpace(r.Title))
}

// DeduplicateMissingCoverAlbums removes duplicate album rows by MBID or artist+title.
func DeduplicateMissingCoverAlbums(rows []LibraryAlbumRow) []LibraryAlbumRow {
	if len(rows) <= 1 {
		return rows
	}
	seen := make(map[string]bool, len(rows))
	out := make([]LibraryAlbumRow, 0, len(rows))
	for _, r := range rows {
		key := missingCoverAlbumKey(r)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}

// FilterMissingCoverAlbums filters albums for Health -> Missing Covers.
// By default it excludes albums that already have a local sidecar or embedded cover.
// CountMissingCoverStates tallies cover-state buckets for deduplicated rows without disk I/O.
func CountMissingCoverStates(rows []LibraryAlbumRow) MissingCoverCounts {
	var c MissingCoverCounts
	for _, r := range rows {
		switch {
		case r.HasLocalCover:
			c.SidecarOnly++
		case r.HasEmbeddedCover:
			c.EmbeddedOnly++
		case r.HasCachedCover:
			c.CachedOnly++
		default:
			c.NoCover++
		}
	}
	return c
}

// FilterMissingCoverAlbums filters deduplicated missing-cover rows by cover-state bucket.
func FilterMissingCoverAlbums(rows []LibraryAlbumRow, coverFilter string) []LibraryAlbumRow {
	out := make([]LibraryAlbumRow, 0, len(rows))
	mode := strings.ToLower(strings.TrimSpace(coverFilter))
	for _, r := range rows {
		switch mode {
		case "embedded_only":
			if !r.HasLocalCover && r.HasEmbeddedCover {
				out = append(out, r)
			}
		case "sidecar_only":
			if r.HasLocalCover {
				out = append(out, r)
			}
		case "cached_only":
			if !r.HasLocalCover && !r.HasEmbeddedCover && r.HasCachedCover {
				out = append(out, r)
			}
		default:
			if !r.HasLocalCover && !r.HasEmbeddedCover {
				out = append(out, r)
			}
		}
	}
	return out
}

// GroupMissingMBIDTracksByAlbum groups tracks missing a Release MBID by album.
func GroupMissingMBIDTracksByAlbum(tracks []LibraryTrackRow) []MissingMBIDAlbumGroup {
	if len(tracks) == 0 {
		return nil
	}
	byKey := make(map[string]int, len(tracks))
	groups := make([]MissingMBIDAlbumGroup, 0, len(tracks))
	for _, tr := range tracks {
		artist := domain.FirstNonEmpty(tr.AlbumArtist, tr.ArtistCredit, "Unknown Artist")
		album := domain.FirstNonEmpty(tr.AlbumTitle, tr.TrackRow.AlbumTitle, "Unknown Album")
		key := strings.ToLower(strings.TrimSpace(artist)) + "||" + strings.ToLower(strings.TrimSpace(album))
		idx, exists := byKey[key]
		if !exists {
			groups = append(groups, MissingMBIDAlbumGroup{
				Key:          key,
				ArtistName:   artist,
				AlbumTitle:   album,
				FirstTrackID: tr.ID,
				TrackCount:   1,
				ReadOnly:     tr.ReadOnly,
				TrackIDs:     []int64{tr.ID},
			})
			byKey[key] = len(groups) - 1
			continue
		}
		g := &groups[idx]
		g.TrackCount++
		g.TrackIDs = append(g.TrackIDs, tr.ID)
		if !tr.ReadOnly {
			g.ReadOnly = false
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].TrackCount != groups[j].TrackCount {
			return groups[i].TrackCount > groups[j].TrackCount
		}
		if c := cmpFold(groups[i].ArtistName, groups[j].ArtistName); c != 0 {
			return c < 0
		}
		return cmpFold(groups[i].AlbumTitle, groups[j].AlbumTitle) < 0
	})
	return groups
}

func (b *StoreBackend) buildMissingCoverRow(ctx context.Context, r store.AlbumPageRow) LibraryAlbumRow {
	relMBID := domain.NormalizeMBID(r.ReleaseMBID)
	rgMBID := domain.NormalizeMBID(r.ReleaseGroupMBID)
	coverURL := fmt.Sprintf("/covers/track/%d", r.FirstTrackID)
	if domain.IsValidMBID(relMBID) {
		coverURL = "/covers/" + relMBID
	} else if domain.IsValidMBID(rgMBID) {
		coverURL = "/covers/" + rgMBID
	}
	hasMBID := domain.IsValidMBID(relMBID) || domain.IsValidMBID(rgMBID)
	hasSidecar := false
	hasEmbedded := false
	hasCached := false
	if r.FirstTrackPath != "" {
		hasSidecar = hasCoverSidecar(filepath.Dir(r.FirstTrackPath))
		// Avoid synchronous embedded tag extraction when a sidecar file is already present.
		if !hasSidecar {
			if data, _ := b.extractEmbeddedCoverCached(ctx, r.FirstTrackPath); len(data) > 0 {
				hasEmbedded = true
			}
		}
	}
	if !hasSidecar && !hasEmbedded && hasMBID {
		hasCached = b.HasCachedRemoteCoverForIDs(ctx, relMBID, rgMBID)
	}
	return LibraryAlbumRow{
		ReleaseMBID:      r.ReleaseMBID,
		ReleaseGroupMBID: r.ReleaseGroupMBID,
		FirstTrackID:     r.FirstTrackID,
		DetailURL:        canonicalAlbumURL(rgMBID, relMBID, r.FirstTrackID),
		CoverURL:         coverURL,
		AlbumArtist:      r.AlbumArtist,
		Title:            r.Title,
		TrackCount:       r.TrackCount,
		ReadOnly:         r.ReadOnly,
		HasLocalCover:    hasSidecar,
		HasCachedCover:   hasCached,
		HasEmbeddedCover: hasEmbedded,
	}
}

// DeleteAllCorruptTracks removes all corrupt / zero-duration tracks from disk (when writable)
// and deletes stale DB rows whose files are already missing on disk.
func (b *StoreBackend) DeleteAllCorruptTracks(ctx context.Context) (deleted int, skippedRO int, err error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, 0, fmt.Errorf("database unavailable")
	}
	offset := 0
	for {
		rows, lErr := b.st.Tracks().ListTracksWithZeroDurationPage(ctx, 500, offset)
		if lErr != nil {
			return deleted, skippedRO, lErr
		}
		if len(rows) == 0 {
			break
		}
		progressed := false
		for _, tr := range rows {
			del, ro, dErr := b.deleteCorruptTrackRow(ctx, tr)
			if del {
				deleted++
				progressed = true
				continue
			}
			if ro {
				skippedRO++
			} else if dErr != nil && err == nil {
				err = dErr
			}
			offset++
		}
		if !progressed && len(rows) < 500 {
			break
		}
		if !progressed {
			offset += len(rows)
		}
	}
	if deleted > 0 {
		if rErr := b.st.Tracks().RefreshLibrarySummaries(ctx); rErr != nil {
			log.Printf("WARN delete missing/corrupt refresh summaries: %v", rErr)
		}
		b.InvalidateCatalogCaches()
		b.triggerSubsonicScan(ctx)
		b.recordAudit(ctx, "delete_all_corrupt", "library", fmt.Sprintf("deleted=%d skipped_ro=%d", deleted, skippedRO))
	}
	if err != nil {
		log.Printf("WARN delete_all_corrupt partial: deleted=%d skipped_ro=%d err=%v", deleted, skippedRO, err)
	} else {
		log.Printf("delete_all_corrupt completed: deleted=%d skipped_ro=%d (actor=%s)", deleted, skippedRO, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	}
	return deleted, skippedRO, err
}

func (b *StoreBackend) deleteCorruptTrackRow(ctx context.Context, tr store.LibraryTrackRow) (deleted, skippedRO bool, err error) {
	if _, statErr := os.Stat(tr.Path); os.IsNotExist(statErr) {
		if dErr := b.st.Tracks().DeleteTracksByPaths(ctx, []string{tr.Path}); dErr != nil {
			return false, false, dErr
		}
		return true, false, nil
	}
	targetPath := tr.Path
	if b.guard != nil {
		resolved, gErr := b.guard.AssertWritablePath(tr.Path)
		if gErr != nil {
			if errors.Is(gErr, tagger.ErrReadOnlyPath) {
				return false, true, nil
			}
			return false, false, gErr
		}
		targetPath = resolved
	}
	if dErr := b.deleteTrackFileWithAudit(ctx, tr.ID, targetPath, "delete_corrupt_track", "deleted corrupt track"); dErr != nil {
		return false, false, dErr
	}
	return true, false, nil
}

func (b *StoreBackend) collectHealthFromDBTab(ctx context.Context, tab string, _, limit, offset int, out *LibraryHealthView) error {
	qCtx, cancel := store.WithStatementTimeout(ctx, 5*time.Second)
	defer cancel()
	b.mu.RLock()
	defRule := b.defaultRule
	b.mu.RUnlock()
	prof := QualityProfileForRule(defRule)

	hc, err := b.loadHealthCountsCached(qCtx)
	if err != nil {
		return err
	}
	out.CorruptTotal = hc.corrupt
	out.MissingTagsTotal = hc.missingTags
	out.MissingMBIDsTotal = hc.missingMBIDs
	out.MissingCoversTotal = hc.missingCovers

	switch tab {
	case "corrupt":
		rows, err := b.st.Tracks().ListTracksWithZeroDurationPage(qCtx, limit, offset)
		if err != nil {
			return err
		}
		out.CorruptTracks = mapStoreTracksToWeb(ctx, rows, prof)
	case "missing_tags":
		rows, err := b.st.Tracks().ListTracksWithMissingTagsPage(qCtx, limit, offset)
		if err != nil {
			return err
		}
		out.MissingTags = mapStoreTracksToWeb(ctx, rows, prof)
	case "missing_mbids_dismissed":
		type dismissedLister interface {
			ListTracksMissingReleaseMBIDDismissedPage(ctx context.Context, limit, offset int) ([]store.LibraryTrackRow, error)
		}
		if dl, ok := b.st.Tracks().(dismissedLister); ok {
			rows, err := dl.ListTracksMissingReleaseMBIDDismissedPage(qCtx, 5000, 0)
			if err != nil {
				return err
			}
			mapped := mapStoreTracksToWeb(ctx, rows, prof)
			out.MissingMBIDAlbums = GroupMissingMBIDTracksByAlbum(mapped)
			out.MissingMBIDs = mapped
			b.populateMetadataMatchStatus(qCtx, out, mapped)
		}
	case "missing_mbids":
		rows, err := b.st.Tracks().ListTracksMissingReleaseMBIDPage(qCtx, 5000, 0)
		if err != nil {
			return err
		}
		mapped := mapStoreTracksToWeb(ctx, rows, prof)
		out.MissingMBIDAlbums = GroupMissingMBIDTracksByAlbum(mapped)
		out.MissingMBIDs = mapped
		b.populateMetadataMatchStatus(qCtx, out, mapped)
	case "missing_covers":
		albRows, err := b.st.Tracks().ListAlbumsMissingCoverPage(qCtx, limit, offset)
		if err != nil {
			return err
		}
		out.MissingCovers = b.buildMissingCoverRows(ctx, albRows)
	}
	return nil
}

func (b *StoreBackend) populateMetadataMatchStatus(ctx context.Context, out *LibraryHealthView, mapped []LibraryTrackRow) {
	status := MetadataMatchStatusView{QueueState: "idle"}
	if b.st == nil || !b.st.HasDB() {
		out.MetadataMatchStatus = status
		return
	}
	now := time.Now().UTC()
	b.populateMetadataMatchQueue(ctx, now, &status)
	b.populateMetadataMatchLastSummary(ctx, &status)
	b.populateMetadataMatchCooldowns(ctx, now, out, mapped, &status)
	out.MetadataMatchStatus = status
}

func (b *StoreBackend) populateMetadataMatchQueue(ctx context.Context, now time.Time, status *MetadataMatchStatusView) {
	job, found, err := b.st.Jobs().GetLatestByKind(ctx, worker.JobKindMetadataMatch)
	if err != nil || !found {
		return
	}
	switch job.Status {
	case "running":
		status.QueueState = "running"
	case "pending":
		if job.RunAt.After(now.Add(5 * time.Second)) {
			status.QueueState = "deferred"
			status.QueueRunAt = job.RunAt.UTC().Format("2006-01-02 15:04 UTC")
			status.QueueError = strings.TrimSpace(job.LastError)
		} else {
			status.QueueState = "pending"
			if !job.RunAt.IsZero() {
				status.QueueRunAt = job.RunAt.UTC().Format("2006-01-02 15:04 UTC")
			}
		}
	case "failed":
		status.QueueState = "idle"
		status.QueueError = strings.TrimSpace(job.LastError)
	}
}

func (b *StoreBackend) populateMetadataMatchLastSummary(ctx context.Context, status *MetadataMatchStatusView) {
	var last worker.MetadataMatchLastSummary
	if ok, err := b.st.State().GetJSON(ctx, worker.MetadataMatchLastSummaryStateKey, &last); err == nil && ok && !last.FinishedAt.IsZero() {
		status.HasLastSummary = true
		status.LastRunAt = last.FinishedAt.UTC().Format("2006-01-02 15:04 UTC")
		status.LastMatched = last.Matched
		status.LastLowConfidence = last.SkippedLowConfidence
		status.LastIgnored = last.SkippedIgnored
		status.LastDeferred = last.DeferredMBOutage
		status.LastTagFailures = last.TagWriteFailures
	}
}

func (b *StoreBackend) populateMetadataMatchCooldowns(ctx context.Context, now time.Time, out *LibraryHealthView, mapped []LibraryTrackRow, status *MetadataMatchStatusView) {
	cooldowns := make(map[string]worker.MetadataMatchCooldownEntry)
	if ok, err := b.st.State().GetJSON(ctx, worker.MetadataMatchCooldownsStateKey, &cooldowns); err != nil || !ok || len(cooldowns) == 0 {
		return
	}
	for _, ent := range cooldowns {
		if ent.CooldownUntil.After(now) {
			status.ActiveCooldowns++
		}
	}
	trackByID := make(map[int64]LibraryTrackRow, len(mapped))
	for _, tr := range mapped {
		trackByID[tr.ID] = tr
	}
	for i := range out.MissingMBIDAlbums {
		applyAlbumCooldown(&out.MissingMBIDAlbums[i], trackByID, cooldowns, now)
	}
}

func applyAlbumCooldown(grp *MissingMBIDAlbumGroup, trackByID map[int64]LibraryTrackRow, cooldowns map[string]worker.MetadataMatchCooldownEntry, now time.Time) {
	for _, tid := range grp.TrackIDs {
		tr, ok := trackByID[tid]
		if !ok || tr.Path == "" {
			continue
		}
		key := worker.MetadataMatchAlbumKey(tr.Path, domain.FirstNonEmpty(tr.AlbumTitle, tr.TrackRow.AlbumTitle))
		if ent, exists := cooldowns[key]; exists && ent.CooldownUntil.After(now) {
			grp.CooldownActive = true
			grp.CooldownAttempts = ent.Attempts
			grp.CooldownUntil = ent.CooldownUntil.UTC().Format("2006-01-02")
			grp.CooldownReason = ent.LastReason
			return
		}
	}
}

func (b *StoreBackend) populateHealthJobsPage(ctx context.Context, out *LibraryHealthView, limit, offset int) {
	if b.st == nil || !b.st.HasDB() {
		return
	}
	jobRows, jErr := b.st.Jobs().ListFailedOrStalePage(ctx, limit, offset)
	if jErr != nil {
		return
	}
	now := time.Now().UTC()
	out.Jobs = make([]HealthJobRow, 0, len(jobRows))
	for _, j := range jobRows {
		stale := j.Status == "running" && j.LeaseExpiresAt != nil && j.LeaseExpiresAt.Before(now)
		leaseStr := ""
		if j.LeaseExpiresAt != nil {
			leaseStr = FormatTimeInCtx(ctx, *j.LeaseExpiresAt, "2006-01-02 15:04:05")
		}
		out.Jobs = append(out.Jobs, HealthJobRow{
			ID:             j.ID,
			Kind:           j.Kind,
			Summary:        summarizeJobPayload(j.Payload),
			Status:         j.Status,
			Attempts:       j.Attempts,
			MaxAttempts:    j.MaxAttempts,
			Error:          j.LastError,
			RunAt:          FormatTimeInCtx(ctx, j.RunAt, "2006-01-02 15:04:05"),
			LeaseExpiresAt: leaseStr,
			UpdatedAt:      FormatTimeInCtx(ctx, j.UpdatedAt, "2006-01-02 15:04:05"),
			IsStale:        stale,
		})
	}
}

// RetryHealthJob re-queues a failed or stale background job for immediate execution.
func (b *StoreBackend) RetryHealthJob(ctx context.Context, jobID int64) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("database unavailable")
	}
	return b.st.Jobs().RetryJob(ctx, jobID)
}

// RetryAllHealthJobs re-queues all failed or stale background jobs for immediate execution.
func (b *StoreBackend) RetryAllHealthJobs(ctx context.Context) (int64, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	return b.st.Jobs().RetryFailedOrStale(ctx)
}

// RetryCorruptTrack re-probes a flagged corrupt/zero-duration track and updates its duration if valid.
func (b *StoreBackend) RetryCorruptTrack(ctx context.Context, trackID int64) (bool, error) {
	if b.st == nil || !b.st.HasDB() {
		return false, fmt.Errorf("database unavailable")
	}
	if b.tagBackend == nil {
		return false, fmt.Errorf("tagger unavailable")
	}
	tr, ok, err := b.st.Tracks().GetTrackByID(ctx, trackID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("track #%d not found", trackID)
	}
	tags, rErr := b.tagBackend.ReadTags(ctx, tr.Path)
	if rErr != nil || tags.DurationMS <= 0 {
		return false, rErr
	}
	if uErr := b.st.Tracks().UpdateTrackDuration(ctx, tr.ID, tags.DurationMS); uErr != nil {
		return false, uErr
	}
	b.InvalidateLibraryCache()
	return true, nil
}

// RetryAllCorruptTracks re-probes flagged corrupt/zero-duration tracks and clears any that now pass cleanly.
func (b *StoreBackend) RetryAllCorruptTracks(ctx context.Context) (int, int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, 0, fmt.Errorf("database unavailable")
	}
	if b.tagBackend == nil {
		return 0, 0, fmt.Errorf("tagger unavailable")
	}
	const pageSize = 500
	checked, fixed := 0, 0
	offset := 0
	for {
		rows, err := b.st.Tracks().ListTracksWithZeroDurationPage(ctx, pageSize, offset)
		if err != nil {
			return checked, fixed, err
		}
		if len(rows) == 0 {
			break
		}
		fixedInPage := 0
		for _, tr := range rows {
			if ctx.Err() != nil {
				break
			}
			checked++
			tags, rErr := b.tagBackend.ReadTags(ctx, tr.Path)
			if rErr != nil || tags.DurationMS <= 0 {
				continue
			}
			if uErr := b.st.Tracks().UpdateTrackDuration(ctx, tr.ID, tags.DurationMS); uErr == nil {
				fixed++
				fixedInPage++
			}
		}
		if ctx.Err() != nil || len(rows) < pageSize {
			break
		}
		offset += len(rows) - fixedInPage
	}
	if fixed > 0 {
		b.InvalidateLibraryCache()
	}
	return checked, fixed, nil
}

// DismissHealthJob deletes a failed or stale background job from the queue.
func (b *StoreBackend) DismissHealthJob(ctx context.Context, jobID int64) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("database unavailable")
	}
	if err := b.st.Jobs().DismissJob(ctx, jobID); err != nil {
		return err
	}
	b.recordAudit(ctx, "health_job_dismiss", fmt.Sprintf("%d", jobID), "dismissed failed/stale job")
	log.Printf("health job dismissed id=%d (actor=%s)", jobID, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

// ClearHealthJobs deletes all failed or stale background jobs from the queue.
func (b *StoreBackend) ClearHealthJobs(ctx context.Context) (int64, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	n, err := b.st.Jobs().ClearFailedOrStale(ctx)
	if err == nil {
		b.recordAudit(ctx, "health_jobs_clear", "jobs", fmt.Sprintf("cleared=%d", n))
		log.Printf("health jobs cleared count=%d (actor=%s)", n, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	}
	return n, err
}

func summarizeJobPayload(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return strings.TrimSpace(string(raw))
	}
	var parts []string
	for _, key := range []string{"artist_name", "title", "album_name", "release_mbid", "release_group_mbid", "recording_mbid", "artist_mbid", "path", "reason"} {
		if v, ok := m[key]; ok {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" {
				parts = append(parts, s)
			}
		}
	}
	if len(parts) > 0 {
		out := strings.Join(parts, " · ")
		if len(out) > 160 {
			return out[:157] + "..."
		}
		return out
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 160 {
		return s[:157] + "..."
	}
	return s
}

func (b *StoreBackend) checkCoverSidecarsBatch(ctx context.Context, dirs []string) map[string]bool {
	const sidecarTTL = 2 * time.Minute
	res := make(map[string]bool, len(dirs))
	var toCheck []string
	now := time.Now()
	b.lib.mu.RLock()
	for _, d := range dirs {
		if entry, ok := b.lib.sidecars[d]; ok && now.Sub(entry.checkedAt) < sidecarTTL {
			res[d] = entry.hasCover
		} else {
			toCheck = append(toCheck, d)
		}
	}
	b.lib.mu.RUnlock()
	if len(toCheck) == 0 {
		return res
	}

	const maxWorkers = 8
	ch := make(chan string, len(toCheck))
	for _, d := range toCheck {
		ch <- d
	}
	close(ch)

	checked := make(map[string]bool, len(toCheck))
	var mu sync.Mutex
	var wg sync.WaitGroup
	workers := min(maxWorkers, len(toCheck))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range ch {
				if ctx.Err() != nil {
					return
				}
				found := hasCoverSidecar(d)
				mu.Lock()
				checked[d] = found
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	b.lib.mu.Lock()
	if b.lib.sidecars == nil {
		b.lib.sidecars = make(map[string]sidecarCacheEntry, len(checked))
	}
	doneAt := time.Now()
	for d, found := range checked {
		res[d] = found
		b.lib.sidecars[d] = sidecarCacheEntry{hasCover: found, checkedAt: doneAt}
	}
	b.lib.mu.Unlock()
	return res
}

// SetNowPlaying updates the UsageScheduler's active playback indicator.
func (b *StoreBackend) SetNowPlaying(active bool) {
	if b != nil && b.scheduler != nil {
		b.scheduler.SetNowPlaying(active)
	}
}

// HasCachedRemoteCoverForIDs reports whether a remote cover is cached for the given IDs.
func (b *StoreBackend) HasCachedRemoteCoverForIDs(ctx context.Context, relMBID, rgMBID string) bool {
	for _, id := range []string{relMBID, rgMBID} {
		if !domain.IsValidMBID(id) {
			continue
		}
		if lp, _ := b.readDiskCachedCover(ctx, "cover-"+id); lp != "" {
			return true
		}
		if raw, _, ok := b.getCachedRemoteCover("caa:" + id); ok && len(raw) > 0 {
			return true
		}
	}
	return false
}

func (b *StoreBackend) collectMissingCoversAll(ctx context.Context, dirs []string, dirRep map[string]LibraryTrackRow, dirCounts map[string]int) ([]LibraryAlbumRow, int) {
	hasCover := b.checkCoverSidecarsBatch(ctx, dirs)
	var allMissing []LibraryAlbumRow
	for _, dir := range dirs {
		if hasCover[dir] {
			continue
		}
		tr := dirRep[dir]
		relMBID := domain.NormalizeMBID(tr.ReleaseMBID)
		rgMBID := domain.NormalizeMBID(tr.ReleaseGroupMBID)
		coverURL := fmt.Sprintf("/covers/track/%d", tr.ID)
		if domain.IsValidMBID(relMBID) {
			coverURL = "/covers/" + relMBID
		} else if domain.IsValidMBID(rgMBID) {
			coverURL = "/covers/" + rgMBID
		}
		hasEmbedded := false
		if tr.Path != "" {
			if data, _ := b.extractEmbeddedCoverCached(ctx, tr.Path); len(data) > 0 {
				hasEmbedded = true
			}
		}
		hasCached := false
		if !hasEmbedded && (domain.IsValidMBID(relMBID) || domain.IsValidMBID(rgMBID)) {
			hasCached = b.HasCachedRemoteCoverForIDs(ctx, relMBID, rgMBID)
		}
		allMissing = append(allMissing, LibraryAlbumRow{
			ReleaseMBID:      tr.ReleaseMBID,
			ReleaseGroupMBID: tr.ReleaseGroupMBID,
			FirstTrackID:     tr.ID,
			DetailURL:        canonicalAlbumURL(rgMBID, relMBID, tr.ID),
			CoverURL:         coverURL,
			AlbumArtist:      tr.AlbumArtist,
			Title:            domain.FirstNonEmpty(tr.AlbumTitle, tr.TrackRow.AlbumTitle),
			TrackCount:       dirCounts[dir],
			ReadOnly:         tr.ReadOnly,
			HasLocalCover:    false,
			HasEmbeddedCover: hasEmbedded,
			HasCachedCover:   hasCached,
		})
	}
	allMissing = DeduplicateMissingCoverAlbums(allMissing)
	defaultMissing := FilterMissingCoverAlbums(allMissing, "")
	total := len(defaultMissing)
	b.lib.mu.Lock()
	b.lib.missingCovers.set(total, time.Now())
	b.lib.mu.Unlock()

	return allMissing, total
}
