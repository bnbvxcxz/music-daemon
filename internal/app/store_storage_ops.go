package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
)

const (
	storageDirCacheTTL      = 10 * time.Minute
	storagePlayCountTTL     = 5 * time.Minute
	storagePlayCountTimeout = 3 * time.Second
	storageStackedTopN      = 15
)

var storagePalette = []string{
	"#4e79a7", "#f28e2c", "#e15759", "#76b7b2", "#59a14f",
	"#edc949", "#af7aa1", "#ff9da7", "#9c755f", "#6b9ac4",
	"#d37295", "#8cd17d", "#b6992d", "#499894", "#a0cbe8",
}

type storageDirCacheEntry struct {
	key       string
	rows      []StorageDirRow
	fetchedAt time.Time
}

type storagePlayCacheEntry struct {
	key       string
	counts    map[string]int64
	ok        bool
	fetchedAt time.Time
}

var (
	storageCacheMu   sync.Mutex
	storageDirCache  storageDirCacheEntry
	storagePlayCache storagePlayCacheEntry
)

// InvalidateStorageDirCache clears the cached directory size summary so the next read recomputes it.
func (b *StoreBackend) InvalidateStorageDirCache() {
	storageCacheMu.Lock()
	storageDirCache = storageDirCacheEntry{}
	storageCacheMu.Unlock()
}

// ComputeStoragePercent returns pct in [0, 100], safely returning 0 when total <= 0.
func ComputeStoragePercent(part, total int64) float64 {
	if total <= 0 || part <= 0 {
		return 0
	}
	return float64(part) * 100.0 / float64(total)
}

// NormalizeStorageQuery sanitizes StorageQuery fields to supported values.
func NormalizeStorageQuery(q StorageQuery, playCountsOK bool) StorageQuery {
	switch strings.ToLower(strings.TrimSpace(q.Mode)) {
	case "albums":
		q.Mode = "albums"
	default:
		q.Mode = "artists"
	}
	switch strings.ToLower(strings.TrimSpace(q.Sort)) {
	case "tracks":
		q.Sort = "tracks"
	case "plays":
		if playCountsOK && q.Mode == "albums" {
			q.Sort = "plays"
		} else {
			q.Sort = "size"
		}
	default:
		q.Sort = "size"
	}
	switch strings.ToLower(strings.TrimSpace(q.Filter)) {
	case "large":
		q.Filter = "large"
	case "never_played":
		if playCountsOK {
			q.Filter = "never_played"
		} else {
			q.Filter = "all"
		}
	case "dead_weight":
		if playCountsOK {
			q.Filter = "dead_weight"
		} else {
			q.Filter = "all"
		}
	default:
		q.Filter = "all"
	}
	return q
}

// BuildStackedStorageSegments creates top-N artist segments plus an optional "Other" tail segment.
func BuildStackedStorageSegments(artists []StorageArtistRow, totalBytes int64, topN int) []StorageBarSegment {
	if topN <= 0 {
		topN = storageStackedTopN
	}
	if len(artists) == 0 || totalBytes <= 0 {
		return nil
	}
	var segs []StorageBarSegment
	var used int64
	limit := min(topN, len(artists))
	for i := 0; i < limit; i++ {
		a := artists[i]
		if a.TotalBytes <= 0 {
			continue
		}
		used += a.TotalBytes
		segs = append(segs, StorageBarSegment{
			Label:      a.Name,
			DetailURL:  a.DetailURL,
			TotalBytes: a.TotalBytes,
			Percent:    ComputeStoragePercent(a.TotalBytes, totalBytes),
			Color:      storagePalette[i%len(storagePalette)],
		})
	}
	if rem := totalBytes - used; rem > 0 {
		segs = append(segs, StorageBarSegment{
			Label:      "Other",
			TotalBytes: rem,
			Percent:    ComputeStoragePercent(rem, totalBytes),
			Color:      "var(--muted)",
			IsOther:    true,
		})
	}
	return segs
}

// FilterAndSortStorageAlbums applies storage filter pills, counts matching buckets, and sorts rows.
func FilterAndSortStorageAlbums(rows []StorageAlbumRow, q StorageQuery, playCountsOK bool) (filtered []StorageAlbumRow, largeCnt, neverPlayedCnt, deadWeightCnt int) {
	norm := NormalizeStorageQuery(q, playCountsOK)
	for _, r := range rows {
		isLarge := r.TotalBytes > StorageLargeAlbumBytes
		isNever := playCountsOK && r.HasPlayCount && r.PlayCount == 0
		if isLarge {
			largeCnt++
		}
		if isNever {
			neverPlayedCnt++
		}
		if isLarge && isNever {
			deadWeightCnt++
		}
		switch norm.Filter {
		case "large":
			if !isLarge {
				continue
			}
		case "never_played":
			if !isNever {
				continue
			}
		case "dead_weight":
			if !isLarge || !isNever {
				continue
			}
		}
		filtered = append(filtered, r)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		switch norm.Sort {
		case "tracks":
			if filtered[i].TrackCount != filtered[j].TrackCount {
				return filtered[i].TrackCount > filtered[j].TrackCount
			}
		case "plays":
			if filtered[i].HasPlayCount != filtered[j].HasPlayCount {
				return filtered[i].HasPlayCount
			}
			if filtered[i].PlayCount != filtered[j].PlayCount {
				return filtered[i].PlayCount > filtered[j].PlayCount
			}
		}
		if filtered[i].TotalBytes != filtered[j].TotalBytes {
			return filtered[i].TotalBytes > filtered[j].TotalBytes
		}
		return strings.ToLower(filtered[i].Title) < strings.ToLower(filtered[j].Title)
	})
	return filtered, largeCnt, neverPlayedCnt, deadWeightCnt
}

// GetStorageView returns SQL-rolled-up artist/album storage sizes, cached directory sizes, and optional play counts.
func (b *StoreBackend) GetStorageView(ctx context.Context, q StorageQuery) (StorageView, error) {
	var out StorageView
	if b == nil || b.st == nil || !b.st.HasDB() {
		out.Mode = NormalizeStorageQuery(q, false).Mode
		out.Sort = NormalizeStorageQuery(q, false).Sort
		out.Filter = "all"
		out.PlayCountsStatus = "unconfigured"
		return out, nil
	}

	totals, err := b.st.Tracks().GetStorageTotals(ctx)
	if err != nil {
		return out, err
	}
	out.TotalBytes = totals.TotalBytes
	out.TrackCount = totals.TrackCount
	out.AlbumCount = totals.AlbumCount
	out.ArtistCount = totals.ArtistCount

	artistRows, err := b.st.Tracks().ListTopArtistsBySize(ctx, 200)
	if err != nil {
		return out, err
	}
	out.Artists = make([]StorageArtistRow, 0, len(artistRows))
	for i, ar := range artistRows {
		out.Artists = append(out.Artists, StorageArtistRow{
			Name:           ar.Name,
			ArtistMBID:     ar.ArtistMBID,
			DetailURL:      storageArtistURL(ar.Name, ar.ArtistMBID),
			TotalBytes:     ar.TotalBytes,
			Percent:        ComputeStoragePercent(ar.TotalBytes, out.TotalBytes),
			AlbumCount:     ar.AlbumCount,
			TrackCount:     ar.TrackCount,
			DominantFormat: strings.ToUpper(ar.DominantFormat),
			QualityLabel:   formatStorageQuality(ar.DominantFormat, ar.MaxBitDepth, ar.MaxSampleRate, ar.MaxBitrateKbps),
			Color:          storagePalette[i%len(storagePalette)],
		})
	}
	out.StackedSegments = BuildStackedStorageSegments(out.Artists, out.TotalBytes, storageStackedTopN)

	// Optional, non-blocking Subsonic play-count lookup (gracefully degrades when unconfigured/offline).
	playCounts, enabled, ok := b.loadSubsonicPlayCountsCached(ctx)
	out.PlayCountsEnabled = enabled
	out.PlayCountsOK = ok
	switch {
	case !enabled:
		out.PlayCountsStatus = "unconfigured"
	case ok:
		out.PlayCountsStatus = "ok"
	default:
		out.PlayCountsStatus = "unavailable"
	}

	norm := NormalizeStorageQuery(q, ok)
	out.Mode = norm.Mode
	out.Sort = norm.Sort
	out.Filter = norm.Filter

	if norm.Mode == "artists" && norm.Sort == "tracks" {
		sort.SliceStable(out.Artists, func(i, j int) bool {
			if out.Artists[i].TrackCount != out.Artists[j].TrackCount {
				return out.Artists[i].TrackCount > out.Artists[j].TrackCount
			}
			return out.Artists[i].TotalBytes > out.Artists[j].TotalBytes
		})
	}

	albumRows, err := b.st.Tracks().ListTopAlbumsBySize(ctx, 500)
	if err != nil {
		return out, err
	}
	allAlbums := make([]StorageAlbumRow, 0, len(albumRows))
	for _, al := range albumRows {
		row := StorageAlbumRow{
			AlbumKey:         al.AlbumKey,
			Title:            al.Title,
			AlbumArtist:      al.AlbumArtist,
			ArtistMBID:       al.ArtistMBID,
			ReleaseMBID:      al.ReleaseMBID,
			ReleaseGroupMBID: al.ReleaseGroupMBID,
			FirstTrackID:     al.FirstTrackID,
			DetailURL:        canonicalAlbumURL(al.ReleaseGroupMBID, al.ReleaseMBID, al.FirstTrackID),
			TotalBytes:       al.TotalBytes,
			Percent:          ComputeStoragePercent(al.TotalBytes, out.TotalBytes),
			TrackCount:       al.TrackCount,
			QualityLabel:     formatStorageQuality(al.Format, al.BitDepth, al.SampleRate, al.BitrateKbps),
			DirPath:          al.DirPath,
			ReadOnly:         al.ReadOnly,
		}
		if ok {
			pk := strings.ToLower(strings.TrimSpace(al.AlbumArtist)) + "||" + strings.ToLower(strings.TrimSpace(al.Title))
			if pc, found := playCounts[pk]; found {
				row.PlayCount = pc
				row.HasPlayCount = true
			} else {
				// Album is indexed locally but has no recorded plays in Subsonic yet.
				row.PlayCount = 0
				row.HasPlayCount = true
			}
		}
		allAlbums = append(allAlbums, row)
	}
	out.Albums, out.LargeCount, out.NeverPlayedCount, out.DeadWeightCount = FilterAndSortStorageAlbums(allAlbums, norm, ok)

	dirs, cachedAt := b.loadStorageDirsCached(ctx, out.TotalBytes)
	out.Dirs = dirs
	if !cachedAt.IsZero() {
		out.DirsCachedAt = FormatTimeInCtx(ctx, cachedAt, "2006-01-02 15:04:05")
	}
	return out, nil
}

func storageArtistURL(name, mbid string) string {
	norm := domain.NormalizeMBID(mbid)
	if domain.IsValidMBID(norm) {
		return "/artists/mbz/" + norm
	}
	return "/artists/local?name=" + strings.ReplaceAll(name, " ", "+")
}

func formatStorageQuality(format string, bitDepth, sampleRate, bitrateKbps int) string {
	f := strings.ToUpper(strings.TrimSpace(format))
	if f == "" {
		f = "UNKNOWN"
	}
	if bitDepth >= 24 || sampleRate > 48000 {
		if sampleRate > 0 {
			return f + " Hi-Res"
		}
		return f + " 24-bit"
	}
	if f == "FLAC" || f == "WAV" || f == "ALAC" || f == "AIFF" {
		return f + " Lossless"
	}
	if bitrateKbps > 0 {
		return f + " Lossy"
	}
	return f
}

func (b *StoreBackend) loadSubsonicPlayCountsCached(ctx context.Context) (counts map[string]int64, enabled, ok bool) {
	dc := b.loadDownloaderConfig(ctx)
	baseURL := strings.TrimSpace(dc.SubsonicURL)
	user := strings.TrimSpace(dc.SubsonicUser)
	pass := dc.SubsonicPass
	if baseURL == "" || user == "" || pass == "" {
		return nil, false, false
	}
	cacheKey := baseURL + "|" + user
	now := time.Now()
	storageCacheMu.Lock()
	if storagePlayCache.key == cacheKey && now.Sub(storagePlayCache.fetchedAt) < storagePlayCountTTL {
		c := storagePlayCache.counts
		cOK := storagePlayCache.ok
		storageCacheMu.Unlock()
		return c, true, cOK
	}
	storageCacheMu.Unlock()

	pCtx, cancel := context.WithTimeout(ctx, storagePlayCountTimeout)
	defer cancel()
	cli := subsonic.NewClient(baseURL, user, pass)
	fetched, err := cli.GetAlbumPlayCounts(pCtx, 10000)
	cOK := err == nil
	storageCacheMu.Lock()
	storagePlayCache = storagePlayCacheEntry{
		key:       cacheKey,
		counts:    fetched,
		ok:        cOK,
		fetchedAt: time.Now(),
	}
	storageCacheMu.Unlock()
	return fetched, true, cOK
}

func (b *StoreBackend) loadStorageDirsCached(ctx context.Context, libraryBytes int64) ([]StorageDirRow, time.Time) {
	dirs := b.loadDirectoryConfig(ctx)
	musicRoot := strings.TrimSpace(dirs.MusicRoot)
	stagingRoot := strings.TrimSpace(dirs.StagingRoot)
	uploadDir := b.UploadRoot(ctx)
	coverDir := b.diskCoverCacheDir(ctx)
	cacheKey := strings.Join([]string{musicRoot, stagingRoot, uploadDir, coverDir}, "|")

	now := time.Now()
	storageCacheMu.Lock()
	if storageDirCache.key == cacheKey && now.Sub(storageDirCache.fetchedAt) < storageDirCacheTTL && len(storageDirCache.rows) > 0 {
		out := make([]StorageDirRow, len(storageDirCache.rows))
		copy(out, storageDirCache.rows)
		ts := storageDirCache.fetchedAt
		storageCacheMu.Unlock()
		// Keep library audio bytes fresh from the SQL rollup without re-walking disk.
		for i := range out {
			if out[i].Label == "Music Root" {
				out[i].SizeBytes = libraryBytes
			}
		}
		return out, ts
	}
	storageCacheMu.Unlock()

	entries := []struct {
		label      string
		path       string
		useSQLSize bool
	}{
		{"Music Root", musicRoot, true},
		{"Staging Root", stagingRoot, false},
		{"Upload Temp Dir", uploadDir, false},
		{"Cover Cache Dir", coverDir, false},
	}
	rows := make([]StorageDirRow, 0, len(entries))
	for _, e := range entries {
		if e.path == "" {
			continue
		}
		row := StorageDirRow{Label: e.label, Path: e.path}
		if info, err := os.Stat(e.path); err == nil && info.IsDir() {
			row.Exists = true
			var st syscall.Statfs_t
			if err := syscall.Statfs(e.path, &st); err == nil {
				row.HasDisk = true
				row.FreeBytes = st.Bavail * uint64(st.Bsize)
				row.TotalBytes = st.Blocks * uint64(st.Bsize)
			}
			if e.useSQLSize {
				row.SizeBytes = libraryBytes
			} else {
				row.SizeBytes = boundedDirSize(ctx, e.path, 15000)
			}
		}
		rows = append(rows, row)
	}

	ts := time.Now()
	storageCacheMu.Lock()
	storageDirCache = storageDirCacheEntry{key: cacheKey, rows: rows, fetchedAt: ts}
	storageCacheMu.Unlock()
	return rows, ts
}

func boundedDirSize(ctx context.Context, root string, maxEntries int) int64 {
	var total int64
	seen := 0
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil //nolint:nilerr // skip unreadable directory entries while computing approximate size
		}
		seen++
		if seen > maxEntries {
			return fs.SkipAll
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
