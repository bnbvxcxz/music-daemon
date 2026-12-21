package lyrics

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

const defaultNotFoundCooldown = 7 * 24 * time.Hour

var (
	wordTimestampRe = regexp.MustCompile(`<\d+:[0-5]\d(?:\.\d{1,3})?>`)
	multiSpaceRe    = regexp.MustCompile(`[ \t]{2,}`)
	lineTimestampRe = regexp.MustCompile(`\[(\d+):([0-5]\d)(?:\.(\d{1,3}))?\]`)
	offsetTagRe     = regexp.MustCompile(`(?i)\[offset:\s*([+-]?\d+)\s*\]`)
	metaTagLineRe   = regexp.MustCompile(`(?i)^\s*\[(?:ar|ti|al|au|by|length|offset|re|tool|ve|la):.*\]\s*$`)
)

// LyricLine represents a single parsed lyric line with an optional millisecond timestamp.
// Value preserves Enhanced LRC (eLRC) word-level <mm:ss.xx> timestamps intact.
type LyricLine struct {
	StartMS int
	HasTime bool
	Value   string
}

// PlainValue returns the line text with eLRC word-level timestamps stripped for plain display.
func (l LyricLine) PlainValue() string {
	return StripWordTimestamps(l.Value)
}

// ParsedLyrics represents normalized synced, enhanced (eLRC), or plain LRC content.
type ParsedLyrics struct {
	Synced   bool
	Enhanced bool
	OffsetMS int
	Lines    []LyricLine
}

// PlainText renders the parsed lyrics as plain multi-line text with timestamps stripped.
func (p ParsedLyrics) PlainText() string {
	lines := make([]string, 0, len(p.Lines))
	for _, ln := range p.Lines {
		lines = append(lines, ln.PlainValue())
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// StripWordTimestamps removes eLRC word-level <mm:ss.xx> tags line by line for plain display.
func StripWordTimestamps(raw string) string {
	norm := strings.ReplaceAll(strings.TrimPrefix(raw, "\uFEFF"), "\r\n", "\n")
	parts := strings.Split(norm, "\n")
	for i, line := range parts {
		stripped := wordTimestampRe.ReplaceAllString(line, "")
		stripped = multiSpaceRe.ReplaceAllString(stripped, " ")
		parts[i] = strings.TrimSpace(stripped)
	}
	return strings.Join(parts, "\n")
}

// FormatPlainLyrics converts raw LRC/eLRC or plain lyrics text into readable plain lyrics
// without altering underlying stored eLRC files or tags.
func FormatPlainLyrics(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	if parsed, ok := ParseLRC(raw); ok {
		return parsed.PlainText()
	}
	return strings.TrimSpace(StripWordTimestamps(lineTimestampRe.ReplaceAllString(raw, "")))
}

// TrackInput supplies the track metadata and prior lyric state for backfill processing.
type TrackInput struct {
	Path           string
	Artist         string
	Title          string
	Album          string
	DurationMS     int
	ReadOnly       bool
	LyricStatus    domain.LyricStatus
	LyricCheckedAt *time.Time
}

// BackfillResult records the outcome of checking and optionally writing a track's .lrc sidecar.
type BackfillResult struct {
	Path         string
	SidecarPath  string
	Status       domain.LyricStatus
	CheckedAt    time.Time
	WroteSidecar bool
	Skipped      bool
	SkipReason   string
}

// Service manages .lrc sidecar parsing, LRCLIB lookups, read-only guards, and cooldowns.
type Service struct {
	client           Fetcher
	guard            *tagger.PathGuard
	notFoundCooldown time.Duration
	now              func() time.Time
}

// NewService constructs a lyrics Service protected by guard.
func NewService(client Fetcher, guard *tagger.PathGuard) *Service {
	return &Service{
		client:           client,
		guard:            guard,
		notFoundCooldown: defaultNotFoundCooldown,
		now:              func() time.Time { return time.Now().UTC() },
	}
}

// WithNotFoundCooldown overrides how long not_found tracks wait before re-querying LRCLIB.
func (s *Service) WithNotFoundCooldown(d time.Duration) *Service {
	if d >= 0 {
		s.notFoundCooldown = d
	}
	return s
}

// WithClock overrides the clock used for cooldown checks and lyric_checked_at timestamps.
func (s *Service) WithClock(fn func() time.Time) *Service {
	if fn != nil {
		s.now = fn
	}
	return s
}

// SetProviderConfig updates dynamic provider enable/priority settings when the underlying Fetcher supports it.
func (s *Service) SetProviderConfig(cfg Config) {
	if s == nil {
		return
	}
	if configurable, ok := s.client.(interface{ SetConfig(Config) }); ok {
		configurable.SetConfig(cfg)
	}
}

// SidecarPath returns the .lrc sidecar path beside audioPath.
func SidecarPath(audioPath string) string {
	ext := filepath.Ext(audioPath)
	return strings.TrimSuffix(audioPath, ext) + ".lrc"
}

// ParseLRC parses synced, enhanced (eLRC), or plain lyrics text while preserving
// word-level <mm:ss.xx> timestamps intact inside LyricLine.Value.
func ParseLRC(raw string) (ParsedLyrics, bool) {
	cleaned := strings.TrimPrefix(raw, "\uFEFF")
	rawLines := strings.Split(strings.ReplaceAll(cleaned, "\r\n", "\n"), "\n")

	var timed []LyricLine
	offsetMS := 0
	enhanced := false
	for _, line := range rawLines {
		if m := offsetTagRe.FindStringSubmatch(line); m != nil {
			if v, err := strconv.Atoi(m[1]); err == nil {
				offsetMS = v
			}
		}
		matches := lineTimestampRe.FindAllStringSubmatch(line, -1)
		if len(matches) == 0 {
			continue
		}
		text := strings.TrimSpace(lineTimestampRe.ReplaceAllString(line, ""))
		if wordTimestampRe.MatchString(text) {
			enhanced = true
		}
		for _, m := range matches {
			mins, _ := strconv.Atoi(m[1])
			secs, _ := strconv.Atoi(m[2])
			ms := 0
			if m[3] != "" {
				frac := m[3]
				for len(frac) < 3 {
					frac += "0"
				}
				ms, _ = strconv.Atoi(frac[:3])
			}
			timed = append(timed, LyricLine{
				StartMS: (mins*60+secs)*1000 + ms,
				HasTime: true,
				Value:   text,
			})
		}
	}
	if len(timed) > 0 {
		sort.SliceStable(timed, func(i, j int) bool {
			return timed[i].StartMS < timed[j].StartMS
		})
		return ParsedLyrics{Synced: true, Enhanced: enhanced, OffsetMS: offsetMS, Lines: timed}, true
	}

	var plain []LyricLine
	for _, line := range rawLines {
		if metaTagLineRe.MatchString(line) {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if wordTimestampRe.MatchString(trimmed) {
			enhanced = true
		}
		plain = append(plain, LyricLine{Value: trimmed})
	}
	for len(plain) > 0 && plain[0].Value == "" {
		plain = plain[1:]
	}
	for len(plain) > 0 && plain[len(plain)-1].Value == "" {
		plain = plain[:len(plain)-1]
	}
	if len(plain) == 0 {
		return ParsedLyrics{}, false
	}
	return ParsedLyrics{Synced: false, Enhanced: enhanced, Lines: plain}, true
}

// ProcessTrack checks local sidecars and cooldowns, queries LRCLIB when needed,
// and writes a .lrc sidecar only when the audio file is outside read-only roots.
func (s *Service) ProcessTrack(ctx context.Context, track TrackInput) (BackfillResult, error) {
	now := s.now()
	sidecar := SidecarPath(track.Path)
	res := BackfillResult{
		Path:        track.Path,
		SidecarPath: sidecar,
		CheckedAt:   now,
	}

	// 1. Reuse an existing local .lrc sidecar without hitting LRCLIB.
	if raw, err := os.ReadFile(sidecar); err == nil {
		if parsed, ok := ParseLRC(string(raw)); ok {
			if parsed.Synced {
				res.Status = domain.LyricStatusSynced
			} else {
				res.Status = domain.LyricStatusPlain
			}
			return res, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, fmt.Errorf("read existing sidecar %s: %w", sidecar, err)
	}

	// 1b. Fall back to embedded synchronized (SYLT) or unsynchronized lyrics tags before remote providers.
	if handled, err := s.tryEmbeddedLyrics(ctx, track, sidecar, &res); handled || err != nil {
		return res, err
	}

	// 2. Respect prior instrumental or recent not_found checks to avoid infinite backfill loops.
	if track.LyricStatus == domain.LyricStatusInstrumental {
		res.Status = domain.LyricStatusInstrumental
		res.Skipped = true
		res.SkipReason = "instrumental"
		return res, nil
	}
	if track.LyricStatus == domain.LyricStatusNotFound && track.LyricCheckedAt != nil {
		if now.Sub(*track.LyricCheckedAt) < s.notFoundCooldown {
			res.Status = domain.LyricStatusNotFound
			res.Skipped = true
			res.SkipReason = "not_found_cooldown"
			return res, nil
		}
	}

	if s.client == nil {
		return res, fmt.Errorf("lyrics client is nil")
	}

	lookup, err := s.client.GetLyrics(ctx, LookupRequest{
		Artist:     track.Artist,
		Title:      track.Title,
		Album:      track.Album,
		DurationMS: track.DurationMS,
	})
	if err != nil {
		return res, err
	}
	res.Status = lookup.Status

	var content string
	switch lookup.Status {
	case domain.LyricStatusSynced:
		content = lookup.SyncedLyrics
	case domain.LyricStatusPlain:
		content = lookup.PlainLyrics
	default:
		return res, nil
	}

	parsed, ok := ParseLRC(content)
	if !ok {
		res.Status = domain.LyricStatusNotFound
		return res, nil
	}
	if parsed.Synced {
		res.Status = domain.LyricStatusSynced
	} else {
		res.Status = domain.LyricStatusPlain
	}

	// 3. Never write sidecars inside read-only roots such as /vg-ost.
	if track.ReadOnly {
		res.SkipReason = "read_only_track"
		return res, nil
	}
	if s.guard != nil {
		if _, err := s.guard.AssertWritablePath(sidecar); err != nil {
			if errors.Is(err, tagger.ErrReadOnlyPath) {
				res.SkipReason = "read_only_path"
				return res, nil
			}
			return res, err
		}
	}

	wrote, err := tagger.AtomicWriteFileExclusive(ctx, sidecar, []byte(strings.TrimSpace(content)+"\n"), 0o644, s.guard)
	if err != nil {
		return res, err
	}
	res.WroteSidecar = wrote
	return res, nil
}

func (s *Service) tryEmbeddedLyrics(ctx context.Context, track TrackInput, sidecar string, res *BackfillResult) (bool, error) {
	embedded := readEmbeddedLyrics(track.Path)
	if embedded == "" {
		return false, nil
	}
	parsed, ok := ParseLRC(embedded)
	if !ok {
		return false, nil
	}
	if parsed.Synced {
		res.Status = domain.LyricStatusSynced
	} else {
		res.Status = domain.LyricStatusPlain
	}
	if track.ReadOnly {
		res.SkipReason = "read_only_track"
		return true, nil
	}
	wrote, wErr := tagger.AtomicWriteFileExclusive(ctx, sidecar, []byte(strings.TrimSpace(embedded)+"\n"), 0o644, s.guard)
	if wErr != nil {
		return true, fmt.Errorf("write sidecar from embedded lyrics %s: %w", sidecar, wErr)
	}
	res.WroteSidecar = wrote
	return true, nil
}

// RecordStatus persists lyric_status and lyric_checked_at to library_tracks.
func RecordStatus(ctx context.Context, st *store.Store, res BackfillResult) error {
	if !st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	if err := st.Tracks().UpdateTrackLyrics(ctx, res.Path, string(res.Status), res.CheckedAt); err != nil {
		return fmt.Errorf("update lyric_status for %s: %w", res.Path, err)
	}
	return nil
}
