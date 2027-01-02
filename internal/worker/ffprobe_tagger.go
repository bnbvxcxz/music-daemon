// Package worker implements PostgreSQL SKIP LOCKED job claiming, stale-lease
// sweeping, exponential retry backoff, concrete audio tagging, and acquisition pipelines.
package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// FFmpegTagBackend implements tagger.TagBackend by shelling out to ffprobe and ffmpeg.
type FFmpegTagBackend struct {
	FFprobeBin string
	FFmpegBin  string
	guard      *tagger.PathGuard
}

// NewFFmpegTagBackend performs NewFFmpegTagBackend.
func NewFFmpegTagBackend() *FFmpegTagBackend {
	return &FFmpegTagBackend{
		FFprobeBin: "ffprobe",
		FFmpegBin:  "ffmpeg",
	}
}

// SetPathGuard configures the PathGuard used for atomic file replacements.
func (b *FFmpegTagBackend) SetPathGuard(guard *tagger.PathGuard) {
	if b != nil {
		b.guard = guard
	}
}

func (b *FFmpegTagBackend) guardFor(path string) *tagger.PathGuard {
	if b != nil && b.guard != nil {
		return b.guard
	}
	return tagger.NewPathGuard([]string{filepath.Dir(path)}, nil)
}

type ffprobeOutput struct {
	Format struct {
		Duration string            `json:"duration"`
		BitRate  string            `json:"bit_rate"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
	Streams []struct {
		CodecType     string            `json:"codec_type"`
		Duration      string            `json:"duration"`
		SampleRate    string            `json:"sample_rate"`
		BitsPerRaw    string            `json:"bits_per_raw_sample"`
		BitsPerSample int               `json:"bits_per_sample"`
		Tags          map[string]string `json:"tags"`
	} `json:"streams"`
}

// ReadTags implements ReadTags, using a pure-Go fast path when possible and falling back to ffprobe.
const (
	ffprobeCallTimeout       = 30 * time.Second
	ffmpegCallTimeout        = 3 * time.Minute
	maxSubprocessOutputBytes = 256 << 10
)

type boundedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.limit > 0 && b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) <= rem {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string { return b.buf.String() }

func describeEmptyFFprobeStderr(path string, err error, stdout string) string {
	out := strings.TrimSpace(stdout)
	if out != "" {
		if len(out) > 200 {
			out = out[:200] + "..."
		}
		return "no stderr; stdout=" + out
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == "" {
		ext = "(none)"
	}
	exitPart := ""
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		exitPart = fmt.Sprintf("exit_code=%d; ", exitErr.ExitCode())
	}
	info, statErr := os.Stat(path)
	if statErr == nil {
		return fmt.Sprintf("no stderr; %sext=%s; size=%dB", exitPart, ext, info.Size())
	}
	return fmt.Sprintf("no stderr; %sext=%s; stat_err=%v", exitPart, ext, statErr)
}

func formatFFprobeError(path string, err error, stderr, stdout string) error {
	detail := strings.TrimSpace(stderr)
	if detail == "" {
		detail = describeEmptyFFprobeStderr(path, err, stdout)
	}
	return fmt.Errorf("ffprobe %s: %w (%s)", path, err, detail)
}

func (b *FFmpegTagBackend) runFFprobeRead(ctx context.Context, bin, path string, fullProbe bool) (ffprobeOutput, error) {
	callCtx, cancel := context.WithTimeout(ctx, ffprobeCallTimeout)
	defer cancel()
	args := []string{"-v", "error"}
	if !fullProbe {
		args = append(args, "-probesize", "32768", "-analyzeduration", "100000")
	}
	args = append(args,
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"--",
		path,
	)
	cmd := exec.CommandContext(callCtx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return ffprobeOutput{}, formatFFprobeError(path, err, stderr.String(), stdout.String())
	}
	var parsed ffprobeOutput
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return ffprobeOutput{}, fmt.Errorf("decode ffprobe output for %s: %w", path, err)
	}
	return parsed, nil
}

func parseFFprobeOutput(parsed ffprobeOutput) tagger.AudioTags {
	// Merge stream-level and format-level tags (format tags take precedence).
	merged := make(map[string]string)
	for _, st := range parsed.Streams {
		for k, v := range st.Tags {
			tagger.MergeRawTagValue(merged, k, v)
		}
	}
	for k, v := range parsed.Format.Tags {
		tagger.MergeRawTagValue(merged, k, v)
	}

	tags := tagger.BuildAudioTagsFromRawMap(merged)
	sanitizeAudioTags(&tags)
	if durSec, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil && durSec > 0 {
		tags.DurationMS = int(durSec * 1000)
	}
	if br, err := strconv.Atoi(parsed.Format.BitRate); err == nil && br > 0 {
		tags.BitrateKbps = br / 1000
	}
	for _, st := range parsed.Streams {
		if st.CodecType != "audio" {
			continue
		}
		if tags.DurationMS <= 0 {
			if durSec, err := strconv.ParseFloat(st.Duration, 64); err == nil && durSec > 0 {
				tags.DurationMS = int(durSec * 1000)
			}
		}
		if sr, err := strconv.Atoi(st.SampleRate); err == nil && sr > 0 {
			tags.SampleRate = sr
		}
		if bd, err := strconv.Atoi(st.BitsPerRaw); err == nil && bd > 0 {
			tags.BitDepth = bd
		} else if st.BitsPerSample > 0 {
			tags.BitDepth = st.BitsPerSample
		}
		break
	}
	return tags
}

// ReadTags implements tagger.TagBackend.ReadTags.
func (b *FFmpegTagBackend) ReadTags(ctx context.Context, path string) (tagger.AudioTags, error) {
	if fastTags, _, complete, err := tagger.ReadTagsFast(path); err == nil && complete {
		return fastTags, nil
	}
	bin := b.FFprobeBin
	if bin == "" {
		bin = "ffprobe"
	}
	// MP4/M4A containers often place the moov atom at the end of the file or carry
	// large cover art, so skip the tiny probesize cap to avoid zero-duration reads.
	fullProbe := isMP4Ext(strings.ToLower(filepath.Ext(path)))
	parsed, err := b.runFFprobeRead(ctx, bin, path, fullProbe)
	if err != nil {
		return tagger.AudioTags{}, err
	}
	tags := parseFFprobeOutput(parsed)
	if tags.DurationMS <= 0 && !fullProbe {
		if retryParsed, retryErr := b.runFFprobeRead(ctx, bin, path, true); retryErr == nil {
			if retryTags := parseFFprobeOutput(retryParsed); retryTags.DurationMS > 0 {
				return retryTags, nil
			}
		}
	}
	return tags, nil
}

// WriteTags implements WriteTags.
func (b *FFmpegTagBackend) WriteTags(ctx context.Context, path string, patch tagger.TagPatch) error {
	bin := b.FFmpegBin
	if bin == "" {
		bin = "ffmpeg"
	}

	ext := filepath.Ext(path)
	dir := filepath.Dir(path)
	tmpFile, err := os.CreateTemp(dir, ".music-daemon-tag-*"+ext)
	if err != nil {
		return fmt.Errorf("create temp tag file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	cleanup := true
	defer func() {
		if cleanup {
			if rmErr := os.Remove(tmpPath); rmErr != nil && !os.IsNotExist(rmErr) {
				domain.Debugf("ffprobe_tagger remove temp %s: %v", tmpPath, rmErr)
			}
		}
	}()

	args := buildFFmpegWriteArgs(path, tmpPath, ext, patch)
	callCtx, cancel := context.WithTimeout(ctx, ffmpegCallTimeout)
	defer cancel()
	cmd := exec.CommandContext(callCtx, bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg tag %s: %w (%s)", path, err, strings.TrimSpace(stderr.String()))
	}

	tmpInfo, tmpErr := os.Stat(tmpPath)
	if tmpErr != nil || tmpInfo.Size() <= 0 {
		return fmt.Errorf("ffmpeg tag %s produced empty output", path)
	}
	if info, statErr := os.Stat(path); statErr == nil {
		_ = os.Chmod(tmpPath, info.Mode().Perm())
	}
	if err := tagger.AtomicReplaceFile(tmpPath, path, b.guardFor(path)); err != nil {
		return fmt.Errorf("replace tagged file %s: %w", path, err)
	}
	cleanup = false
	return nil
}

func sanitizeFFmpegMeta(v string) string {
	return strings.ReplaceAll(v, "\x00", "")
}

func sanitizeStringSliceNUL(vals []string) []string {
	if len(vals) == 0 {
		return vals
	}
	for i, v := range vals {
		vals[i] = sanitizeFFmpegMeta(v)
	}
	return vals
}

func sanitizeAudioTags(tags *tagger.AudioTags) {
	if tags == nil {
		return
	}
	tags.Title = sanitizeFFmpegMeta(tags.Title)
	tags.Artist = sanitizeFFmpegMeta(tags.Artist)
	tags.Artists = sanitizeStringSliceNUL(tags.Artists)
	tags.AlbumArtist = sanitizeFFmpegMeta(tags.AlbumArtist)
	tags.Album = sanitizeFFmpegMeta(tags.Album)
	tags.Date = sanitizeFFmpegMeta(tags.Date)
	tags.Genres = sanitizeStringSliceNUL(tags.Genres)
	tags.ArtistMBIDs = sanitizeStringSliceNUL(tags.ArtistMBIDs)
	tags.AlbumArtistMBIDs = sanitizeStringSliceNUL(tags.AlbumArtistMBIDs)
	tags.ReleaseGroupMBID = sanitizeFFmpegMeta(tags.ReleaseGroupMBID)
	tags.ReleaseMBID = sanitizeFFmpegMeta(tags.ReleaseMBID)
	tags.RecordingMBID = sanitizeFFmpegMeta(tags.RecordingMBID)
	tags.ReleaseTrackMBID = sanitizeFFmpegMeta(tags.ReleaseTrackMBID)
	tags.ReleaseCountry = sanitizeFFmpegMeta(tags.ReleaseCountry)
	tags.Label = sanitizeStringSliceNUL(tags.Label)
	tags.Media = sanitizeFFmpegMeta(tags.Media)
	tags.Barcode = sanitizeFFmpegMeta(tags.Barcode)
	tags.CatalogNumber = sanitizeStringSliceNUL(tags.CatalogNumber)
	tags.OriginalDate = sanitizeFFmpegMeta(tags.OriginalDate)
	tags.ReleaseType = sanitizeFFmpegMeta(tags.ReleaseType)
	tags.ISRC = sanitizeFFmpegMeta(tags.ISRC)
	tags.Lyrics = sanitizeFFmpegMeta(tags.Lyrics)
}

func buildFFmpegWriteArgs(path, tmpPath, ext string, patch tagger.TagPatch) []string {
	lowerExt := strings.ToLower(ext)
	args := []string{
		"-v", "error",
		"-y",
		"-i", path,
		"-map", "0:a",
	}
	// Ogg/Opus muxers reject video/attached-pic streams copied as stream 1.
	if lowerExt != ".opus" && lowerExt != ".ogg" && lowerExt != ".oga" {
		args = append(args, "-map", "0:v?", "-c:v", "copy")
	}
	args = append(args, "-c", "copy", "-map_metadata", "0")
	args = append(args, buildFFmpegMetadataArgs(ext, patch)...)
	if lowerExt == ".mp3" {
		args = append(args, "-id3v2_version", "3", "-write_id3v1", "1")
	} else if isMP4Ext(lowerExt) {
		args = append(args, "-movflags", "use_metadata_tags")
	}
	args = append(args, tmpPath)
	return args
}

func buildFFmpegMetadataArgs(ext string, patch tagger.TagPatch) []string {
	var args []string
	lowerExt := strings.ToLower(ext)
	addMeta := func(k, v string) {
		args = append(args, "-metadata", fmt.Sprintf("%s=%s", sanitizeFFmpegMeta(k), sanitizeFFmpegMeta(v)))
	}
	addMultiMeta := func(k string, vals []string) {
		var cleaned []string
		for _, v := range vals {
			if t := strings.TrimSpace(v); t != "" {
				cleaned = append(cleaned, t)
			}
		}
		if len(cleaned) == 0 {
			return
		}
		addMeta(k, strings.Join(cleaned, "; "))
	}
	appendBasicMetadataArgs(addMeta, addMultiMeta, lowerExt, patch)
	appendMBMetadataArgs(addMeta, addMultiMeta, patch)
	for _, field := range patch.Clear {
		for _, metaKey := range clearFieldKeys(field) {
			addMeta(metaKey, "")
		}
	}
	return args
}

func appendBasicMetadataArgs(addMeta func(k, v string), addMultiMeta func(k string, vals []string), lowerExt string, patch tagger.TagPatch) {
	if patch.Title != nil {
		addMeta("title", *patch.Title)
	}
	if patch.Artist != nil {
		addMeta("artist", *patch.Artist)
	}
	if patch.Artists != nil {
		addMultiMeta("artists", *patch.Artists)
	}
	if patch.AlbumArtist != nil {
		if isVorbisExt(lowerExt) {
			addMeta("ALBUMARTIST", *patch.AlbumArtist)
			addMeta("album_artist", "")
		} else {
			addMeta("album_artist", *patch.AlbumArtist)
			addMeta("ALBUMARTIST", "")
		}
	}
	if patch.Album != nil {
		addMeta("album", *patch.Album)
	}
	if patch.Date != nil {
		addMeta("date", *patch.Date)
		if isVorbisExt(lowerExt) {
			addMeta("year", "")
		}
	} else if patch.Year != nil {
		addMeta("date", strconv.Itoa(*patch.Year))
	}
	if patch.TrackNumber != nil {
		if isVorbisExt(lowerExt) {
			addMeta("track", strconv.Itoa(*patch.TrackNumber))
		} else {
			addMeta("track", formatCountedTag(*patch.TrackNumber, patch.TrackTotal))
		}
	}
	if patch.TrackTotal != nil {
		addMeta("tracktotal", strconv.Itoa(*patch.TrackTotal))
		addMeta("totaltracks", "")
	}
	if patch.DiscNumber != nil {
		if isVorbisExt(lowerExt) {
			addMeta("disc", strconv.Itoa(*patch.DiscNumber))
		} else {
			addMeta("disc", formatCountedTag(*patch.DiscNumber, patch.DiscTotal))
		}
	}
	if patch.DiscTotal != nil {
		addMeta("disctotal", strconv.Itoa(*patch.DiscTotal))
		addMeta("totaldiscs", "")
	}
	if patch.Genres != nil {
		addMultiMeta("genre", *patch.Genres)
	}
}

func appendMBMetadataArgs(addMeta func(k, v string), addMultiMeta func(k string, vals []string), patch tagger.TagPatch) {
	if patch.ArtistMBIDs != nil {
		addMultiMeta("MUSICBRAINZ_ARTISTID", *patch.ArtistMBIDs)
		addMeta("MusicBrainz Artist Id", "")
	}
	if patch.AlbumArtistMBIDs != nil {
		addMultiMeta("MUSICBRAINZ_ALBUMARTISTID", *patch.AlbumArtistMBIDs)
		addMeta("MusicBrainz Album Artist Id", "")
	}
	if patch.ReleaseGroupMBID != nil {
		addMeta("MUSICBRAINZ_RELEASEGROUPID", *patch.ReleaseGroupMBID)
		addMeta("MusicBrainz Release Group Id", "")
	}
	if patch.ReleaseMBID != nil {
		addMeta("MUSICBRAINZ_ALBUMID", *patch.ReleaseMBID)
		addMeta("MusicBrainz Album Id", "")
	}
	if patch.RecordingMBID != nil {
		addMeta("MUSICBRAINZ_TRACKID", *patch.RecordingMBID)
		addMeta("MusicBrainz Track Id", "")
	}
	if patch.ReleaseTrackMBID != nil {
		addMeta("MUSICBRAINZ_RELEASETRACKID", *patch.ReleaseTrackMBID)
		addMeta("MusicBrainz Release Track Id", "")
	}
	if patch.ReleaseCountry != nil {
		addMeta("RELEASECOUNTRY", *patch.ReleaseCountry)
		addMeta("MusicBrainz Album Release Country", "")
	}
	if patch.Label != nil {
		addMultiMeta("LABEL", *patch.Label)
		addMeta("PUBLISHER", "")
		addMeta("ORGANIZATION", "")
	}
	if patch.Media != nil {
		addMeta("MEDIA", *patch.Media)
	}
	if patch.Barcode != nil {
		addMeta("BARCODE", *patch.Barcode)
	}
	if patch.CatalogNumber != nil {
		addMultiMeta("CATALOGNUMBER", *patch.CatalogNumber)
	}
	if patch.OriginalDate != nil {
		addMeta("ORIGINALDATE", *patch.OriginalDate)
	}
	if patch.ReleaseType != nil {
		addMeta("MUSICBRAINZ_ALBUMTYPE", *patch.ReleaseType)
		addMeta("releasetype", "")
	}
	if patch.ISRC != nil {
		addMeta("ISRC", *patch.ISRC)
	}
	if patch.Lyrics != nil {
		addMeta("LYRICS", *patch.Lyrics)
		addMeta("unsyncedlyrics", "")
	}
}

func formatCountedTag(num int, total *int) string {
	if total != nil && *total > 0 {
		return fmt.Sprintf("%d/%d", num, *total)
	}
	return strconv.Itoa(num)
}

func clearFieldKeys(field string) []string {
	switch field {
	case "releaseMbid":
		return []string{"MUSICBRAINZ_ALBUMID", "MusicBrainz Album Id"}
	case "releaseGroupMbid":
		return []string{"MUSICBRAINZ_RELEASEGROUPID", "MusicBrainz Release Group Id"}
	case "releaseTrackMbid":
		return []string{"MUSICBRAINZ_RELEASETRACKID", "MusicBrainz Release Track Id"}
	case "releaseCountry":
		return []string{"RELEASECOUNTRY", "MusicBrainz Album Release Country"}
	case "label":
		return []string{"LABEL", "PUBLISHER", "ORGANIZATION"}
	case "media":
		return []string{"MEDIA"}
	case "barcode":
		return []string{"BARCODE"}
	case "catalogNumber":
		return []string{"CATALOGNUMBER"}
	default:
		return nil
	}
}

// WriteCoverArt embeds cover image bytes into path as attached_pic using ffmpeg.
func (b *FFmpegTagBackend) WriteCoverArt(ctx context.Context, path string, coverData []byte, extHint string) error {
	return b.WriteTagsAndCover(ctx, path, tagger.TagPatch{}, coverData, extHint)
}

// WriteTagsAndCover writes tag metadata and optionally embeds cover artwork in a single ffmpeg pass.
func (b *FFmpegTagBackend) WriteTagsAndCover(ctx context.Context, path string, patch tagger.TagPatch, coverData []byte, extHint string) error {
	if len(coverData) == 0 {
		return b.WriteTags(ctx, path, patch)
	}
	ext := filepath.Ext(path)
	if !supportsAttachedPic(ext) {
		domain.Debugf("tagger: skip cover embedding for unsupported container %s (%s)", ext, path)
		if hasAnyTagPatch(patch) {
			return b.WriteTags(ctx, path, patch)
		}
		return nil
	}
	bin := b.FFmpegBin
	if bin == "" {
		bin = "ffmpeg"
	}
	if extHint == "" {
		extHint = ".jpg"
	}
	if !strings.HasPrefix(extHint, ".") {
		extHint = "." + extHint
	}
	dir := filepath.Dir(path)
	covFile, err := os.CreateTemp(dir, ".music-daemon-cov-*"+extHint)
	if err != nil {
		return fmt.Errorf("create temp cover file: %w", err)
	}
	covPath := covFile.Name()
	_, wErr := covFile.Write(coverData)
	_ = covFile.Close()
	defer func() {
		if rmErr := os.Remove(covPath); rmErr != nil && !os.IsNotExist(rmErr) {
			domain.Debugf("ffprobe_tagger remove cover temp %s: %v", covPath, rmErr)
		}
	}()
	if wErr != nil {
		return fmt.Errorf("write temp cover file: %w", wErr)
	}

	tmpFile, err := os.CreateTemp(dir, ".music-daemon-tagcov-*"+ext)
	if err != nil {
		return fmt.Errorf("create temp audio file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	cleanup := true
	defer func() {
		if cleanup {
			if rmErr := os.Remove(tmpPath); rmErr != nil && !os.IsNotExist(rmErr) {
				domain.Debugf("ffprobe_tagger remove temp %s: %v", tmpPath, rmErr)
			}
		}
	}()

	args := []string{
		"-v", "error",
		"-y",
		"-i", path,
		"-i", covPath,
		"-map", "0:a",
		"-map", "1:v",
		"-c", "copy",
		"-map_metadata", "0",
		"-disposition:v:0", "attached_pic",
	}
	args = append(args, buildFFmpegMetadataArgs(ext, patch)...)
	if strings.EqualFold(ext, ".mp3") {
		args = append(args, "-id3v2_version", "3", "-write_id3v1", "1")
	} else if isMP4Ext(strings.ToLower(ext)) {
		args = append(args, "-movflags", "use_metadata_tags")
	}
	args = append(args, tmpPath)
	callCtx, cancel := context.WithTimeout(ctx, ffmpegCallTimeout)
	defer cancel()
	cmd := exec.CommandContext(callCtx, bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg cover %s: %w (%s)", path, err, strings.TrimSpace(stderr.String()))
	}
	tmpInfo, tmpErr := os.Stat(tmpPath)
	if tmpErr != nil || tmpInfo.Size() <= 0 {
		return fmt.Errorf("ffmpeg cover %s produced empty output", path)
	}
	if info, statErr := os.Stat(path); statErr == nil {
		_ = os.Chmod(tmpPath, info.Mode().Perm())
	}
	if err := tagger.AtomicReplaceFile(tmpPath, path, b.guardFor(path)); err != nil {
		return fmt.Errorf("replace cover file %s: %w", path, err)
	}
	cleanup = false
	return nil
}

func isVorbisExt(ext string) bool {
	switch ext {
	case ".flac", ".ogg", ".oga", ".opus":
		return true
	default:
		return false
	}
}

func isMP4Ext(ext string) bool {
	switch ext {
	case ".m4a", ".mp4", ".m4b", ".m4p", ".m4r":
		return true
	default:
		return false
	}
}

func supportsAttachedPic(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".wav", ".aiff", ".aif", ".ogg", ".oga", ".opus":
		return false
	default:
		return true
	}
}

func hasAnyTagPatch(p tagger.TagPatch) bool {
	return p.Title != nil || p.Artist != nil || p.AlbumArtist != nil || p.Album != nil || p.ReleaseMBID != nil || p.RecordingMBID != nil || len(p.Clear) > 0
}
