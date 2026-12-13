// Package worker implements PostgreSQL SKIP LOCKED job claiming, stale-lease
// sweeping, exponential retry backoff, concrete audio tagging, and acquisition pipelines.
package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// FFmpegTagBackend implements tagger.TagBackend by shelling out to ffprobe and ffmpeg.
type FFmpegTagBackend struct {
	FFprobeBin string
	FFmpegBin  string
}

// NewFFmpegTagBackend performs NewFFmpegTagBackend.
func NewFFmpegTagBackend() *FFmpegTagBackend {
	return &FFmpegTagBackend{
		FFprobeBin: "ffprobe",
		FFmpegBin:  "ffmpeg",
	}
}

type ffprobeOutput struct {
	Format struct {
		Duration string            `json:"duration"`
		BitRate  string            `json:"bit_rate"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
	Streams []struct {
		CodecType     string            `json:"codec_type"`
		SampleRate    string            `json:"sample_rate"`
		BitsPerRaw    string            `json:"bits_per_raw_sample"`
		BitsPerSample int               `json:"bits_per_sample"`
		Tags          map[string]string `json:"tags"`
	} `json:"streams"`
}

// ReadTags implements ReadTags.
func (b *FFmpegTagBackend) ReadTags(ctx context.Context, path string) (tagger.AudioTags, error) {
	bin := b.FFprobeBin
	if bin == "" {
		bin = "ffprobe"
	}
	cmd := exec.CommandContext(ctx, bin,
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"--",
		path,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return tagger.AudioTags{}, fmt.Errorf("ffprobe %s: %w (%s)", path, err, strings.TrimSpace(stderr.String()))
	}

	var parsed ffprobeOutput
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return tagger.AudioTags{}, fmt.Errorf("decode ffprobe output for %s: %w", path, err)
	}

	// Merge stream-level and format-level tags (format tags take precedence).
	merged := make(map[string]string)
	for _, st := range parsed.Streams {
		for k, v := range st.Tags {
			mergeTagValue(merged, k, v)
		}
	}
	for k, v := range parsed.Format.Tags {
		mergeTagValue(merged, k, v)
	}

	tags := tagger.AudioTags{
		Title:            merged["title"],
		Artist:           merged["artist"],
		Artists:          splitMultiTag(merged["artists"]),
		AlbumArtist:      firstTag(merged, "album_artist", "albumartist"),
		Album:            merged["album"],
		Date:             firstTag(merged, "date", "year"),
		Genres:           splitMultiTag(merged["genre"]),
		ArtistMBIDs:      splitMultiTag(firstTag(merged, "musicbrainz_artistid", "musicbrainz artist id")),
		AlbumArtistMBIDs: splitMultiTag(firstTag(merged, "musicbrainz_albumartistid", "musicbrainz album artist id")),
		ReleaseGroupMBID: firstTag(merged, "musicbrainz_releasegroupid", "musicbrainz release group id"),
		ReleaseMBID:      firstTag(merged, "musicbrainz_albumid", "musicbrainz album id"),
		RecordingMBID:    firstTag(merged, "musicbrainz_trackid", "musicbrainz track id"),
		ReleaseTrackMBID: firstTag(merged, "musicbrainz_releasetrackid", "musicbrainz release track id"),
		ReleaseCountry:   firstTag(merged, "releasecountry", "musicbrainz album release country"),
		Label:            splitMultiTag(firstTag(merged, "label", "publisher", "organization")),
		Media:            merged["media"],
		Barcode:          merged["barcode"],
		CatalogNumber:    splitMultiTag(merged["catalognumber"]),
		OriginalDate:     firstTag(merged, "originaldate", "tdor"),
		ReleaseType:      firstTag(merged, "musicbrainz_albumtype", "releasetype"),
		ISRC:             merged["isrc"],
		Lyrics:           firstTag(merged, "lyrics", "unsyncedlyrics"),
	}

	if len(tags.Date) >= 4 {
		if y, err := strconv.Atoi(tags.Date[:4]); err == nil && y > 0 {
			tags.Year = y
		}
	}
	if trk, tot := parsePairInt(merged["track"]); trk > 0 {
		tags.TrackNumber = trk
		if tot > 0 {
			tags.TrackTotal = tot
		}
	}
	if tot, err := strconv.Atoi(merged["tracktotal"]); err == nil && tot > 0 && tags.TrackTotal == 0 {
		tags.TrackTotal = tot
	}
	if dsc, dtot := parsePairInt(merged["disc"]); dsc > 0 {
		tags.DiscNumber = dsc
		if dtot > 0 {
			tags.DiscTotal = dtot
		}
	}
	if dtot, err := strconv.Atoi(merged["disctotal"]); err == nil && dtot > 0 && tags.DiscTotal == 0 {
		tags.DiscTotal = dtot
	}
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
			_ = os.Remove(tmpPath)
		}
	}()

	args := []string{
		"-v", "error",
		"-y",
		"-i", path,
		"-map", "0:a",
		"-map", "0:v?",
		"-c:v", "copy",
		"-c", "copy",
		"-map_metadata", "0",
	}

	args = append(args, buildFFmpegMetadataArgs(ext, patch)...)
	if strings.EqualFold(ext, ".mp3") {
		args = append(args, "-id3v2_version", "3", "-write_id3v1", "1")
	}
	args = append(args, tmpPath)
	cmd := exec.CommandContext(ctx, bin, args...)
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
	if err := tagger.AtomicReplaceFile(tmpPath, path, nil); err != nil {
		return fmt.Errorf("replace tagged file %s: %w", path, err)
	}
	cleanup = false
	return nil
}

func sanitizeFFmpegMeta(v string) string {
	return strings.ReplaceAll(v, "\x00", "")
}

func buildFFmpegMetadataArgs(ext string, patch tagger.TagPatch) []string {
	var args []string
	lowerExt := strings.ToLower(ext)
	vorbis := isVorbisExt(lowerExt)
	addMeta := func(k, v string) {
		args = append(args, "-metadata", fmt.Sprintf("%s=%s", sanitizeFFmpegMeta(k), sanitizeFFmpegMeta(v)))
	}
	addMultiMeta := func(k string, vals []string) {
		if vorbis {
			for _, v := range vals {
				if t := strings.TrimSpace(v); t != "" {
					addMeta(k, t)
				}
			}
			return
		}
		addMeta(k, strings.Join(vals, "; "))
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
		} else {
			addMeta("album_artist", *patch.AlbumArtist)
		}
	}
	if patch.Album != nil {
		addMeta("album", *patch.Album)
	}
	if patch.Date != nil {
		addMeta("date", *patch.Date)
	} else if patch.Year != nil {
		addMeta("date", strconv.Itoa(*patch.Year))
	}
	if patch.TrackNumber != nil {
		addMeta("track", formatCountedTag(*patch.TrackNumber, patch.TrackTotal))
	}
	if patch.TrackTotal != nil {
		addMeta("tracktotal", strconv.Itoa(*patch.TrackTotal))
	}
	if patch.DiscNumber != nil {
		addMeta("disc", formatCountedTag(*patch.DiscNumber, patch.DiscTotal))
	}
	if patch.DiscTotal != nil {
		addMeta("disctotal", strconv.Itoa(*patch.DiscTotal))
	}
	if patch.Genres != nil {
		addMultiMeta("genre", *patch.Genres)
	}
}

func appendMBMetadataArgs(addMeta func(k, v string), addMultiMeta func(k string, vals []string), patch tagger.TagPatch) {
	if patch.ArtistMBIDs != nil {
		addMultiMeta("MUSICBRAINZ_ARTISTID", *patch.ArtistMBIDs)
	}
	if patch.AlbumArtistMBIDs != nil {
		addMultiMeta("MUSICBRAINZ_ALBUMARTISTID", *patch.AlbumArtistMBIDs)
	}
	if patch.ReleaseGroupMBID != nil {
		addMeta("MUSICBRAINZ_RELEASEGROUPID", *patch.ReleaseGroupMBID)
	}
	if patch.ReleaseMBID != nil {
		addMeta("MUSICBRAINZ_ALBUMID", *patch.ReleaseMBID)
	}
	if patch.RecordingMBID != nil {
		addMeta("MUSICBRAINZ_TRACKID", *patch.RecordingMBID)
	}
	if patch.ReleaseTrackMBID != nil {
		addMeta("MUSICBRAINZ_RELEASETRACKID", *patch.ReleaseTrackMBID)
	}
	if patch.ReleaseCountry != nil {
		addMeta("RELEASECOUNTRY", *patch.ReleaseCountry)
	}
	if patch.Label != nil {
		addMultiMeta("LABEL", *patch.Label)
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
	}
	if patch.ISRC != nil {
		addMeta("ISRC", *patch.ISRC)
	}
	if patch.Lyrics != nil {
		addMeta("LYRICS", *patch.Lyrics)
	}
}

func formatCountedTag(num int, total *int) string {
	if total != nil && *total > 0 {
		return fmt.Sprintf("%d/%d", num, *total)
	}
	return strconv.Itoa(num)
}

func firstTag(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(m[k]); v != "" {
			return v
		}
	}
	return ""
}

func splitMultiTag(raw string) []string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return nil
	}
	parts := strings.Split(t, ";")
	var out []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func parsePairInt(raw string) (int, int) {
	t := strings.TrimSpace(raw)
	if t == "" {
		return 0, 0
	}
	left, right, hasSlash := strings.Cut(t, "/")
	a, _ := strconv.Atoi(strings.TrimSpace(left))
	var b int
	if hasSlash {
		b, _ = strconv.Atoi(strings.TrimSpace(right))
	}
	return a, b
}

func clearFieldKeys(field string) []string {
	switch field {
	case "releaseMbid":
		return []string{"MUSICBRAINZ_ALBUMID"}
	case "releaseGroupMbid":
		return []string{"MUSICBRAINZ_RELEASEGROUPID"}
	case "releaseTrackMbid":
		return []string{"MUSICBRAINZ_RELEASETRACKID"}
	case "releaseCountry":
		return []string{"RELEASECOUNTRY"}
	case "label":
		return []string{"LABEL", "PUBLISHER"}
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
	defer os.Remove(covPath)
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
			_ = os.Remove(tmpPath)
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
	}
	args = append(args, tmpPath)
	cmd := exec.CommandContext(ctx, bin, args...)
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
	if err := tagger.AtomicReplaceFile(tmpPath, path, nil); err != nil {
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

func mergeTagValue(dst map[string]string, rawKey, rawVal string) {
	k := strings.ToLower(strings.TrimSpace(rawKey))
	v := strings.TrimSpace(rawVal)
	if k == "" || v == "" {
		return
	}
	switch k {
	case "genre", "artists", "musicbrainz_artistid", "musicbrainz artist id",
		"musicbrainz_albumartistid", "musicbrainz album artist id",
		"label", "publisher", "organization", "catalognumber":
		if cur := dst[k]; cur != "" && !strings.Contains(strings.ToLower(cur), strings.ToLower(v)) {
			dst[k] = cur + "; " + v
			return
		}
	}
	dst[k] = v
}
