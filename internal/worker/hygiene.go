package worker

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// HygieneConfig represents HygieneConfig data.
type HygieneConfig struct {
	GenreAliases          map[string]string `json:"genre_aliases"`
	MaxGenres             int               `json:"max_genres"`
	StripJunkTags         bool              `json:"strip_junk_tags"`
	JunkTagKeys           []string          `json:"junk_tag_keys"`
	EnableReplayGain      bool              `json:"enable_replaygain"`
	FetchCoverArt         bool              `json:"fetch_cover_art"`
	EmbedCoverArt         bool              `json:"embed_cover_art"`
	CleanupSlskdDownloads bool              `json:"cleanup_slskd_downloads"`
	OnDiskTranscode       string            `json:"on_disk_transcode,omitempty"` // "" | flac-standard | opus | mp3
	LyricsMode            string            `json:"lyrics_mode"`                 // embed | sidecar | both
}

// DefaultHygieneConfig performs DefaultHygieneConfig.
func DefaultHygieneConfig() HygieneConfig {
	return HygieneConfig{
		GenreAliases: map[string]string{
			"hip hop":           "Hip-Hop",
			"hip-hop":           "Hip-Hop",
			"hiphop":            "Hip-Hop",
			"drum & bass":       "Drum and Bass",
			"drum and bass":     "Drum and Bass",
			"dnb":               "Drum and Bass",
			"d&b":               "Drum and Bass",
			"synth pop":         "Synth-Pop",
			"synth-pop":         "Synth-Pop",
			"synthpop":          "Synth-Pop",
			"electropop":        "Electropop",
			"electro pop":       "Electropop",
			"r&b":               "R&B",
			"rnb":               "R&B",
			"rhythm and blues":  "R&B",
			"lo-fi":             "Lo-Fi",
			"lofi":              "Lo-Fi",
			"lo fi":             "Lo-Fi",
			"trip hop":          "Trip-Hop",
			"trip-hop":          "Trip-Hop",
			"post rock":         "Post-Rock",
			"post-rock":         "Post-Rock",
			"post punk":         "Post-Punk",
			"post-punk":         "Post-Punk",
			"prog rock":         "Progressive Rock",
			"progressive rock":  "Progressive Rock",
			"alt rock":          "Alternative Rock",
			"alt-rock":          "Alternative Rock",
			"indie-rock":        "Indie Rock",
			"indie-pop":         "Indie Pop",
			"nu metal":          "Nu-Metal",
			"nu-metal":          "Nu-Metal",
			"idm":               "IDM",
			"edm":               "EDM",
			"ebm":               "EBM",
			"ukg":               "UK Garage",
			"uk garage":         "UK Garage",
			"k-pop":             "K-Pop",
			"kpop":              "K-Pop",
			"j-pop":             "J-Pop",
			"jpop":              "J-Pop",
			"chillout":          "Chillout",
			"chill-out":         "Chillout",
			"chill out":         "Chillout",
			"ost":               "Soundtrack",
			"soundtrack":        "Soundtrack",
			"jazz fusion":       "Jazz Fusion",
			"singer songwriter": "Singer-Songwriter",
			"singer-songwriter": "Singer-Songwriter",
		},
		MaxGenres:        3,
		StripJunkTags:    true,
		JunkTagKeys:      []string{"encoder", "encoded_by", "tool", "comment"},
		EnableReplayGain: false,
		FetchCoverArt:    true,
		EmbedCoverArt:    false,
		LyricsMode:       "sidecar",
	}
}

// NormalizeGenres applies alias mapping, title-casing, deduplication, and max-count capping.
func NormalizeGenres(genres []string, aliases map[string]string, maxCount int) []string {
	if maxCount <= 0 {
		maxCount = 3
	}
	titler := cases.Title(language.Und)
	seen := make(map[string]bool)
	var out []string
	for _, raw := range genres {
		for _, part := range strings.Split(raw, ";") {
			g := strings.TrimSpace(part)
			if g == "" {
				continue
			}
			low := strings.ToLower(g)
			if mapped, ok := aliases[low]; ok && strings.TrimSpace(mapped) != "" {
				g = strings.TrimSpace(mapped)
			} else {
				g = titler.String(low)
			}
			key := strings.ToLower(g)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, g)
			if len(out) >= maxCount {
				return out
			}
		}
	}
	return out
}

// ParseFromFilename extracts fallback disc/track/artist/title metadata for untagged files.
func ParseFromFilename(path string) (discNum, trackNum int, artist, title string) {
	info := matcher.ParseListingTitle(path, "")
	discNum = info.DiscNumber
	if discNum <= 0 {
		discNum = 1
	}
	trackNum = info.TrackNumber
	title = strings.TrimSpace(info.Title)
	if left, right, ok := strings.Cut(title, " - "); ok {
		artist = strings.TrimSpace(left)
		title = strings.TrimSpace(right)
	}
	return discNum, trackNum, artist, title
}

var (
	ebur128IntegratedRe = regexp.MustCompile(`I:\s*(-?\d+(?:\.\d+)?)\s*LUFS`)
	ebur128PeakRe       = regexp.MustCompile(`Peak:\s*(-?\d+(?:\.\d+)?)\s*dBFS`)
)

// HygieneOptions controls optional stages inside ApplyTrackHygieneWithOptions.
type HygieneOptions struct {
	SkipReplayGain bool
	Tracks         store.TrackRepo
}

// ComputeReplayGain calculates EBU R128 track gain (-18 LUFS reference) using ffmpeg.
func ComputeReplayGain(ctx context.Context, ffmpegBin, path string) (gainDB string, err error) {
	gain, _, err := ComputeReplayGainWithPeak(ctx, ffmpegBin, path)
	return gain, err
}

// ComputeReplayGainWithPeak calculates EBU R128 track gain (-18 LUFS reference) and linear sample/true peak.
func ComputeReplayGainWithPeak(ctx context.Context, ffmpegBin, path string) (gainDB, peak string, err error) {
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	cmd := exec.CommandContext(ctx, ffmpegBin, "-nostats", "-i", path, "-af", "ebur128=peak=true", "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if runErr := cmd.Run(); runErr != nil {
		return "", "", fmt.Errorf("ffmpeg ebur128: %w", runErr)
	}
	return parseEbur128Summary(stderr.String())
}

// ComputeAlbumReplayGain calculates EBU R128 album gain and peak across all tracks in paths.
func ComputeAlbumReplayGain(ctx context.Context, ffmpegBin string, paths []string) (albumGainDB, albumPeak string, err error) {
	if len(paths) == 0 {
		return "", "", fmt.Errorf("no tracks provided for album replaygain")
	}
	if len(paths) == 1 {
		return ComputeReplayGainWithPeak(ctx, ffmpegBin, paths[0])
	}
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	args := []string{"-nostats"}
	var filter strings.Builder
	for i, p := range paths {
		args = append(args, "-i", p)
		fmt.Fprintf(&filter, "[%d:a]aresample=48000,aformat=channel_layouts=stereo[a%d];", i, i)
	}
	for i := range paths {
		fmt.Fprintf(&filter, "[a%d]", i)
	}
	fmt.Fprintf(&filter, "concat=n=%d:v=0:a=1,ebur128=peak=true", len(paths))
	args = append(args, "-filter_complex", filter.String(), "-f", "null", "-")
	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if runErr := cmd.Run(); runErr != nil {
		return "", "", fmt.Errorf("ffmpeg album ebur128: %w", runErr)
	}
	return parseEbur128Summary(stderr.String())
}

func parseEbur128Summary(out string) (gainDB, peak string, err error) {
	matches := ebur128IntegratedRe.FindAllStringSubmatch(out, -1)
	if len(matches) == 0 {
		return "", "", fmt.Errorf("ebur128 integrated loudness not found")
	}
	lufs, parseErr := strconv.ParseFloat(matches[len(matches)-1][1], 64)
	if parseErr != nil {
		return "", "", fmt.Errorf("parse replaygain value: %w", parseErr)
	}
	gain := -18.0 - lufs
	gainDB = fmt.Sprintf("%.2f dB", gain)

	if pMatches := ebur128PeakRe.FindAllStringSubmatch(out, -1); len(pMatches) > 0 {
		if peakDBFS, pErr := strconv.ParseFloat(pMatches[len(pMatches)-1][1], 64); pErr == nil {
			linear := math.Pow(10.0, peakDBFS/20.0)
			peak = fmt.Sprintf("%.6f", linear)
		}
	}
	return gainDB, peak, nil
}

// ApplyTrackHygiene normalizes genres, strips junk tags, and optionally writes ReplayGain
// on writable paths only (enforcing PathGuard) in a single ffmpeg pass where possible.
func ApplyTrackHygiene(ctx context.Context, path string, cfg HygieneConfig, guard *tagger.PathGuard, tb tagger.TagBackend) error {
	return ApplyTrackHygieneWithOptions(ctx, path, cfg, guard, tb, HygieneOptions{})
}

// ApplyTrackHygieneWithOptions applies track hygiene with optional stage controls.
func ApplyTrackHygieneWithOptions(ctx context.Context, path string, cfg HygieneConfig, guard *tagger.PathGuard, tb tagger.TagBackend, opts HygieneOptions) error {
	resolved, err := guard.AssertWritablePath(path)
	if err != nil {
		return err
	}
	if tb == nil {
		return fmt.Errorf("tag backend is nil")
	}
	cur, err := tb.ReadTags(ctx, resolved)
	if err != nil {
		return err
	}

	ffmpegBin := "ffmpeg"
	ffBackend, isFFmpegBackend := tb.(*FFmpegTagBackend)
	if isFFmpegBackend && ffBackend.FFmpegBin != "" {
		ffmpegBin = ffBackend.FFmpegBin
	}

	setMeta := make(map[string]string)
	if err := applyNormalizedGenres(ctx, resolved, cur.Genres, cfg, guard, tb, isFFmpegBackend, setMeta); err != nil {
		return err
	}

	var clearKeys []string
	if cfg.StripJunkTags && len(cfg.JunkTagKeys) > 0 {
		clearKeys = append(clearKeys, cfg.JunkTagKeys...)
	}

	if cfg.EnableReplayGain && !opts.SkipReplayGain {
		if gain, peak, rgErr := ComputeReplayGainCachedWithTracks(ctx, opts.Tracks, ffmpegBin, resolved); rgErr == nil {
			setReplayGainTags(setMeta, filepath.Ext(resolved), "TRACK", gain, peak)
		}
	}

	if len(setMeta) == 0 && len(clearKeys) == 0 {
		return nil
	}
	return applyFFmpegMetadata(ctx, ffmpegBin, resolved, setMeta, clearKeys, guard)
}

// ApplyAlbumReplayGain computes track and album ReplayGain tags across a multi-track release
// and writes them in a single ffmpeg pass per track (enforcing PathGuard).

func applyNormalizedGenres(ctx context.Context, resolved string, genres []string, cfg HygieneConfig, guard *tagger.PathGuard, tb tagger.TagBackend, isFFmpegBackend bool, setMeta map[string]string) error {
	if len(genres) == 0 {
		return nil
	}
	norm := NormalizeGenres(genres, cfg.GenreAliases, cfg.MaxGenres)
	if genresEqual(genres, norm) {
		return nil
	}
	if isFFmpegBackend {
		setMeta["genre"] = strings.Join(norm, "; ")
		return nil
	}
	tgr := tagger.New(guard, tb)
	_, err := tgr.ApplyTags(ctx, resolved, tagger.TagPatch{Genres: &norm}, tagger.ApplyOptions{})
	return err
}

// ApplyAlbumReplayGain performs ApplyAlbumReplayGain.
func ApplyAlbumReplayGain(ctx context.Context, ffmpegBin string, paths []string, guard *tagger.PathGuard) error {
	return ApplyAlbumReplayGainWithTracks(ctx, nil, ffmpegBin, paths, guard)
}

// ApplyAlbumReplayGainWithTracks performs ApplyAlbumReplayGainWithTracks.
func ApplyAlbumReplayGainWithTracks(ctx context.Context, tracks store.TrackRepo, ffmpegBin string, paths []string, guard *tagger.PathGuard) error {
	if len(paths) == 0 {
		return nil
	}
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	resolved := make([]string, 0, len(paths))
	for _, p := range paths {
		r, err := guard.AssertWritablePath(p)
		if err != nil {
			return err
		}
		resolved = append(resolved, r)
	}

	albumGain, albumPeak, err := ComputeAlbumReplayGain(ctx, ffmpegBin, resolved)
	if err != nil {
		return err
	}
	for _, p := range resolved {
		meta := make(map[string]string)
		ext := filepath.Ext(p)
		setReplayGainTags(meta, ext, "ALBUM", albumGain, albumPeak)
		if trkGain, trkPeak, tErr := ComputeReplayGainCachedWithTracks(ctx, tracks, ffmpegBin, p); tErr == nil {
			setReplayGainTags(meta, ext, "TRACK", trkGain, trkPeak)
		}
		if err := applyFFmpegMetadata(ctx, ffmpegBin, p, meta, nil, guard); err != nil {
			return err
		}
	}
	return nil
}

func setReplayGainTags(meta map[string]string, ext, scope, gain, peak string) {
	if strings.EqualFold(ext, ".opus") {
		if q78, ok := formatOpusR128Gain(gain); ok {
			meta["R128_"+scope+"_GAIN"] = q78
		}
		return
	}
	meta["REPLAYGAIN_"+scope+"_GAIN"] = gain
	if peak != "" {
		meta["REPLAYGAIN_"+scope+"_PEAK"] = peak
	}
}

func formatOpusR128Gain(rgGainStr string) (string, bool) {
	numStr := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rgGainStr), "dB"))
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil {
		return "", false
	}
	// ReplayGain is referenced to -18 LUFS; Opus R128_*_GAIN is Q7.8 integer dB relative to -23 LUFS.
	q78 := int(math.Round((val - 5.0) * 256.0))
	return strconv.Itoa(q78), true
}

func genresEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func applyFFmpegMetadata(ctx context.Context, ffmpegBin, path string, setMeta map[string]string, clearKeys []string, guard *tagger.PathGuard) error {
	if guard == nil {
		return fmt.Errorf("apply ffmpeg metadata: path guard is nil")
	}
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	ext := filepath.Ext(path)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".music-daemon-hygiene-*"+ext)
	if err != nil {
		return fmt.Errorf("create temp hygiene file: %w", err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	args := []string{"-v", "error", "-y", "-i", path, "-map", "0:a", "-map", "0:v?", "-c:a", "copy", "-c:v", "copy", "-map_metadata", "0"}
	for _, k := range clearKeys {
		if kt := strings.TrimSpace(k); kt != "" {
			args = append(args, "-metadata", kt+"=")
		}
	}
	if len(setMeta) > 0 {
		keys := make([]string, 0, len(setMeta))
		for k := range setMeta {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "-metadata", k+"="+setMeta[k])
		}
	}
	if isMP4Ext(strings.ToLower(ext)) {
		args = append(args, "-movflags", "use_metadata_tags")
	}
	args = append(args, tmpPath)
	if err := exec.CommandContext(ctx, ffmpegBin, args...).Run(); err != nil {
		return fmt.Errorf("run ffmpeg hygiene: %w", err)
	}
	if info, statErr := os.Stat(path); statErr == nil {
		_ = os.Chmod(tmpPath, info.Mode().Perm())
	}
	if err := tagger.AtomicReplaceFile(tmpPath, path, guard); err != nil {
		return fmt.Errorf("replace hygiene file: %w", err)
	}
	cleanup = false
	return nil
}

func stripMetadataKeys(ctx context.Context, ffmpegBin, path string, keys []string, guard *tagger.PathGuard) error {
	return applyFFmpegMetadata(ctx, ffmpegBin, path, nil, keys, guard)
}

func writeSingleMeta(ctx context.Context, ffmpegBin, path, key, val string, guard *tagger.PathGuard) error {
	return applyFFmpegMetadata(ctx, ffmpegBin, path, map[string]string{key: val}, nil, guard)
}

// FingerprintFile runs Chromaprint fpcalc when installed, returning duration and fingerprint.
func FingerprintFile(ctx context.Context, fpcalcBin, path string) (durationSec int, fp string, err error) {
	if fpcalcBin == "" {
		fpcalcBin = "fpcalc"
	}
	target := path
	if strings.HasPrefix(target, "-") {
		if abs, absErr := filepath.Abs(target); absErr == nil {
			target = abs
		}
	}
	fpCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(fpCtx, fpcalcBin, target).Output()
	if err != nil {
		return 0, "", fmt.Errorf("run fpcalc: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			switch k {
			case "DURATION":
				durationSec, _ = strconv.Atoi(v)
			case "FINGERPRINT":
				fp = v
			}
		}
	}
	if fp == "" {
		return durationSec, "", fmt.Errorf("fpcalc returned empty fingerprint")
	}
	return durationSec, fp, nil
}

// StatBucket represents StatBucket data.
type StatBucket struct {
	Label string `json:"label"`
	Count int    `json:"count"`
}

// StatTrackInput represents StatTrackInput data.
type StatTrackInput struct {
	Path        string
	Root        string
	Format      string
	Tier        judge.QualityTier
	DurationMS  int
	SizeBytes   int64
	Genres      []string
	Year        int
	Label       string
	MissingFile bool
	ReadOnly    bool
}

// LibraryStats represents LibraryStats data.
type LibraryStats struct {
	Artists          int          `json:"artists"`
	ReleaseGroups    int          `json:"release_groups"`
	Releases         int          `json:"releases"`
	Tracks           int          `json:"tracks"`
	TotalDurationMS  int64        `json:"total_duration_ms"`
	TotalBytes       int64        `json:"total_bytes"`
	QuarantinedCount int          `json:"quarantined_count"`
	MissingFileCount int          `json:"missing_file_count"`
	ByFormat         []StatBucket `json:"by_format"`
	ByTier           []StatBucket `json:"by_tier"`
	ByRoot           []StatBucket `json:"by_root"`
	TopGenres        []StatBucket `json:"top_genres"`
	TopDecades       []StatBucket `json:"top_decades"`
	TopLabels        []StatBucket `json:"top_labels"`
}

// AggregateLibraryStats performs AggregateLibraryStats.
func AggregateLibraryStats(artists, releaseGroups, releases int, tracks []StatTrackInput, quarantinedCount int) LibraryStats {
	stats := LibraryStats{
		Artists:          artists,
		ReleaseGroups:    releaseGroups,
		Releases:         releases,
		Tracks:           len(tracks),
		QuarantinedCount: quarantinedCount,
	}

	fmtMap := make(map[string]int)
	tierMap := make(map[string]int)
	rootMap := make(map[string]int)
	genreMap := make(map[string]int)
	decadeMap := make(map[string]int)
	labelMap := make(map[string]int)

	for _, tr := range tracks {
		stats.TotalDurationMS += int64(tr.DurationMS)
		stats.TotalBytes += tr.SizeBytes
		if tr.MissingFile {
			stats.MissingFileCount++
		}
		if f := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(tr.Format)), "."); f != "" {
			fmtMap[f]++
		}
		if tr.Tier != "" {
			tierMap[string(tr.Tier)]++
		}
		if tr.Root != "" {
			rootMap[tr.Root]++
		}
		for _, g := range tr.Genres {
			if gt := strings.TrimSpace(g); gt != "" {
				genreMap[gt]++
			}
		}
		if tr.Year > 0 {
			dec := fmt.Sprintf("%ds", (tr.Year/10)*10)
			decadeMap[dec]++
		}
		if lbl := strings.TrimSpace(tr.Label); lbl != "" {
			labelMap[lbl]++
		}
	}

	stats.ByFormat = topBuckets(fmtMap, 12)
	stats.ByTier = topBuckets(tierMap, 12)
	stats.ByRoot = topBuckets(rootMap, 12)
	stats.TopGenres = topBuckets(genreMap, 10)
	stats.TopDecades = topBuckets(decadeMap, 10)
	stats.TopLabels = topBuckets(labelMap, 10)
	return stats
}

func topBuckets(m map[string]int, limit int) []StatBucket {
	out := make([]StatBucket, 0, len(m))
	for k, v := range m {
		out = append(out, StatBucket{Label: k, Count: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Label < out[j].Label
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ComputeReplayGainCachedWithTracks performs ComputeReplayGainCachedWithTracks.
func ComputeReplayGainCachedWithTracks(ctx context.Context, tracks store.TrackRepo, ffmpegBin, path string) (string, string, error) {
	var sizeBytes, mtimeNS int64
	if tracks != nil {
		if info, err := os.Stat(path); err == nil {
			sizeBytes = info.Size()
			mtimeNS = info.ModTime().UnixNano()
			if gain, peak, ok := tracks.GetLoudnessCache(ctx, path, sizeBytes, mtimeNS); ok && strings.TrimSpace(gain) != "" {
				return gain, peak, nil
			}
		}
	}
	gain, peak, err := ComputeReplayGainWithPeak(ctx, ffmpegBin, path)
	if err != nil {
		return "", "", err
	}
	if tracks != nil && sizeBytes > 0 {
		_ = tracks.PutLoudnessCache(ctx, path, sizeBytes, mtimeNS, gain, peak)
	}
	return gain, peak, nil
}
