package tagger

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dhowden/tag"
	"github.com/mewkiz/flac"
	"github.com/mewkiz/flac/meta"
)

// ReadTagsFast attempts to read audio metadata and stream info in pure Go
// without spawning ffprobe. When complete is true, all tags and stream metadata
// (duration, sample rate, bit depth) are populated and ffprobe can be skipped.
func ReadTagsFast(path string) (tags AudioTags, hasPicture bool, complete bool, err error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".flac" {
		return readFLACFast(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return AudioTags{}, false, false, fmt.Errorf("open audio file %s: %w", path, err)
	}
	defer f.Close()
	m, err := tag.ReadFrom(f)
	if err != nil {
		return AudioTags{}, false, false, fmt.Errorf("read tags %s: %w", path, err)
	}
	merged := make(map[string]string)
	MergeRawTagValue(merged, "title", m.Title())
	MergeRawTagValue(merged, "artist", m.Artist())
	MergeRawTagValue(merged, "album", m.Album())
	MergeRawTagValue(merged, "album_artist", m.AlbumArtist())
	MergeRawTagValue(merged, "genre", m.Genre())
	if y := m.Year(); y > 0 {
		MergeRawTagValue(merged, "year", strconv.Itoa(y))
	}
	if trk, tot := m.Track(); trk > 0 {
		if tot > 0 {
			MergeRawTagValue(merged, "track", fmtPair(trk, tot))
		} else {
			MergeRawTagValue(merged, "track", strconv.Itoa(trk))
		}
	}
	if dsc, dtot := m.Disc(); dsc > 0 {
		if dtot > 0 {
			MergeRawTagValue(merged, "disc", fmtPair(dsc, dtot))
		} else {
			MergeRawTagValue(merged, "disc", strconv.Itoa(dsc))
		}
	}
	MergeRawTagValue(merged, "lyrics", m.Lyrics())
	for k, v := range m.Raw() {
		if s, ok := v.(string); ok {
			MergeRawTagValue(merged, normalizeRawTagKey(k), s)
		}
	}
	hasPic := m.Picture() != nil
	// dhowden/tag does not provide stream duration/sample-rate/bitrate, so
	// callers needing streaminfo fall back to ffprobe.
	return BuildAudioTagsFromRawMap(merged), hasPic, false, nil
}

// HasEmbeddedCoverFast checks whether an audio file contains an embedded picture
// using pure-Go parsers. ok is false if the format requires ffprobe fallback.
func HasEmbeddedCoverFast(path string) (has bool, ok bool) {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".flac":
		_, hasPic, _, err := readFLACFast(path)
		if err == nil {
			return hasPic, true
		}
		return false, false
	case ".mp3", ".m4a", ".mp4", ".ogg", ".oga", ".opus":
		f, err := os.Open(path)
		if err != nil {
			return false, false
		}
		defer f.Close()
		m, err := tag.ReadFrom(f)
		if err != nil {
			return false, false
		}
		if m.Picture() != nil {
			return true, true
		}
		// dhowden/tag reliably detects pictures in MP3/M4A; for Ogg/Opus fall back if false.
		if ext == ".mp3" || ext == ".m4a" || ext == ".mp4" {
			return false, true
		}
		return false, false
	default:
		return false, false
	}
}

func readFLACFast(path string) (AudioTags, bool, bool, error) {
	stream, err := flac.ParseFile(path)
	if err != nil {
		return AudioTags{}, false, false, fmt.Errorf("parse flac %s: %w", path, err)
	}
	defer func() { _ = stream.Close() }()

	merged := make(map[string]string)
	hasPicture := false
	for _, block := range stream.Blocks {
		if block == nil {
			continue
		}
		switch block.Type {
		case meta.TypeVorbisComment:
			if vc, ok := block.Body.(*meta.VorbisComment); ok && vc != nil {
				for _, kv := range vc.Tags {
					MergeRawTagValue(merged, kv[0], kv[1])
				}
			}
		case meta.TypePicture:
			hasPicture = true
		}
	}

	tags := BuildAudioTagsFromRawMap(merged)
	complete := false
	if stream.Info != nil && stream.Info.SampleRate > 0 && stream.Info.NSamples > 0 {
		tags.SampleRate = int(stream.Info.SampleRate)
		tags.BitDepth = int(stream.Info.BitsPerSample)
		tags.DurationMS = int((stream.Info.NSamples * 1000) / uint64(stream.Info.SampleRate))
		if tags.DurationMS > 0 {
			if st, statErr := os.Stat(path); statErr == nil && st.Size() > 0 {
				tags.BitrateKbps = int((st.Size() * 8) / int64(tags.DurationMS))
			}
		}
		complete = true
	}
	return tags, hasPicture, complete, nil
}

// MergeRawTagValue merges a raw tag key/value into a normalized lowercase map,
// preserving multi-value fields separated by "; ".
func MergeRawTagValue(dst map[string]string, rawKey, rawVal string) {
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

// BuildAudioTagsFromRawMap maps a normalized lowercase tag map into AudioTags.
func BuildAudioTagsFromRawMap(merged map[string]string) AudioTags {
	tags := AudioTags{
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
	if trk, tot := parsePairInt(firstTag(merged, "track", "tracknumber")); trk > 0 {
		tags.TrackNumber = trk
		if tot > 0 {
			tags.TrackTotal = tot
		}
	}
	if tot, err := strconv.Atoi(firstTag(merged, "tracktotal", "totaltracks")); err == nil && tot > 0 && tags.TrackTotal == 0 {
		tags.TrackTotal = tot
	}
	if dsc, dtot := parsePairInt(firstTag(merged, "disc", "discnumber")); dsc > 0 {
		tags.DiscNumber = dsc
		if dtot > 0 {
			tags.DiscTotal = dtot
		}
	}
	if dtot, err := strconv.Atoi(firstTag(merged, "disctotal", "totaldiscs")); err == nil && dtot > 0 && tags.DiscTotal == 0 {
		tags.DiscTotal = dtot
	}
	return tags
}

func normalizeRawTagKey(k string) string {
	k = strings.TrimSpace(k)
	if idx := strings.LastIndex(k, ":"); idx >= 0 && strings.HasPrefix(strings.ToLower(k), "----:") {
		k = k[idx+1:]
	}
	return strings.ToLower(k)
}

func fmtPair(a, b int) string {
	return strconv.Itoa(a) + "/" + strconv.Itoa(b)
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
