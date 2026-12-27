// Package tagger defines MusicBrainz-keyed tag planning, diffing, and
// guard-protected tag mutation operations.
package tagger

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

var yearPrefixRe = regexp.MustCompile(`^\d{4}`)

// AudioTags holds normalized audio metadata read from or written to a file.
type AudioTags struct {
	Title            string
	Artist           string
	Artists          []string
	AlbumArtist      string
	Album            string
	Year             int
	Date             string
	TrackNumber      int
	DiscNumber       int
	TrackTotal       int
	Genres           []string
	ArtistMBIDs      []string
	AlbumArtistMBIDs []string
	ReleaseGroupMBID string
	ReleaseMBID      string
	RecordingMBID    string
	ReleaseTrackMBID string
	ReleaseCountry   string
	Label            []string
	Media            string
	Barcode          string
	CatalogNumber    []string
	DurationMS       int
	BitrateKbps      int
	BitDepth         int
	SampleRate       int
	DiscTotal        int
	OriginalDate     string
	ReleaseType      string
	ISRC             string
	Lyrics           string
}

// TagPatch specifies desired tag values and explicit field clears.
// Nil pointer fields are left untouched unless named in Clear.
type TagPatch struct {
	Title            *string
	Artist           *string
	Artists          *[]string
	AlbumArtist      *string
	Album            *string
	Year             *int
	Date             *string
	TrackNumber      *int
	DiscNumber       *int
	TrackTotal       *int
	Genres           *[]string
	ArtistMBIDs      *[]string
	AlbumArtistMBIDs *[]string
	ReleaseGroupMBID *string
	ReleaseMBID      *string
	RecordingMBID    *string
	ReleaseTrackMBID *string
	ReleaseCountry   *string
	Label            *[]string
	Media            *string
	Barcode          *string
	CatalogNumber    *[]string
	DiscTotal        *int
	OriginalDate     *string
	ReleaseType      *string
	ISRC             *string
	Lyrics           *string

	// Clear lists field names (e.g. "releaseMbid", "barcode", "catalogNumber")
	// to erase when retagging an album to a different pressing.
	Clear []string
}

// TagChange records a single field transition for --dry-run inspection and audit logs.
type TagChange struct {
	Field   string
	Before  string
	After   string
	Cleared bool
}

// TagDiff summarizes all planned or applied tag mutations on one audio file.
type TagDiff struct {
	Path    string
	Changes []TagChange
	DryRun  bool
	Applied bool
}

// IsEmpty reports whether no tag fields require modification.
func (d TagDiff) IsEmpty() bool {
	return len(d.Changes) == 0
}

// ApplyOptions controls tag-fill vs. full edition-retag and dry-run behavior.
type ApplyOptions struct {
	DryRun                  bool
	FillOnly                bool
	ClearStaleEditionFields bool
}

// TagBackend is the narrow I/O boundary for reading and writing embedded audio tags.
type TagBackend interface {
	ReadTags(ctx context.Context, path string) (AudioTags, error)
	WriteTags(ctx context.Context, path string, patch TagPatch) error
}

// CoverArtWriter is an optional extension implemented by tag backends that can embed cover art.
type CoverArtWriter interface {
	WriteCoverArt(ctx context.Context, path string, coverData []byte, extHint string) error
}

// Tagger coordinates PathGuard enforcement, diff planning, and TagBackend execution.
type Tagger struct {
	guard   *PathGuard
	backend TagBackend
}

// New constructs a Tagger protected by guard and backed by backend.
func New(guard *PathGuard, backend TagBackend) *Tagger {
	return &Tagger{
		guard:   guard,
		backend: backend,
	}
}

// Backend returns the underlying TagBackend.
func (t *Tagger) Backend() TagBackend {
	return t.backend
}

// ReadTags reads metadata from path without requiring write permission.
func (t *Tagger) ReadTags(ctx context.Context, path string) (AudioTags, error) {
	if t.backend == nil {
		return AudioTags{}, fmt.Errorf("tagger backend is nil")
	}
	return t.backend.ReadTags(ctx, path)
}

// ApplyTags computes the diff between current tags and patch, then writes if not DryRun.
// Any path resolving inside a read-only root (such as /vg-ost) is rejected up front.
func (t *Tagger) ApplyTags(ctx context.Context, path string, patch TagPatch, opts ApplyOptions) (TagDiff, error) {
	resolved, err := t.guard.AssertWritablePath(path)
	if err != nil {
		return TagDiff{}, err
	}
	if t.backend == nil {
		return TagDiff{}, fmt.Errorf("tagger backend is nil")
	}

	current, err := t.backend.ReadTags(ctx, resolved)
	if err != nil {
		return TagDiff{}, fmt.Errorf("read tags for %s: %w", resolved, err)
	}

	diff, planned := PlanChanges(current, patch, opts)
	diff.Path = resolved
	diff.DryRun = opts.DryRun
	if diff.IsEmpty() || opts.DryRun {
		return diff, nil
	}

	if err := t.backend.WriteTags(ctx, resolved, planned); err != nil {
		return diff, fmt.Errorf("write tags for %s: %w", resolved, err)
	}
	diff.Applied = true
	return diff, nil
}

// FindManifestTrack locates the manifest track on rel strictly by RecordingMBID
// or {DiscNumber, Position}, never by title alone (preventing intra-album title collisions).
func FindManifestTrack(rel domain.Release, discNum, trackNum int, recordingMBID string) (domain.TrackManifest, bool) {
	normRec := domain.NormalizeMBID(recordingMBID)
	if domain.IsValidMBID(normRec) {
		var matches []domain.TrackManifest
		for _, tr := range rel.Tracks {
			if domain.NormalizeMBID(tr.RecordingMBID) == normRec {
				matches = append(matches, tr)
			}
		}
		if len(matches) == 1 {
			return matches[0], true
		}
		// When the same recording appears multiple times on a release (e.g. bonus disc
		// or reprise), only {DiscNumber, Position} can disambiguate which slot it occupies.
		if len(matches) > 1 {
			return matchManifestByDiscTrack(matches, discNum, trackNum)
		}
	}
	return matchManifestByDiscTrack(rel.Tracks, discNum, trackNum)
}

func matchManifestByDiscTrack(tracks []domain.TrackManifest, discNum, trackNum int) (domain.TrackManifest, bool) {
	if trackNum <= 0 {
		return domain.TrackManifest{}, false
	}
	wantDisc := discNum
	if wantDisc <= 0 {
		wantDisc = 1
	}
	for _, tr := range tracks {
		trDisc := tr.DiscNumber
		if trDisc <= 0 {
			trDisc = 1
		}
		if trDisc == wantDisc && tr.Position == trackNum {
			return tr, true
		}
	}
	return domain.TrackManifest{}, false
}

// PlanReleaseTags builds a TagPatch from a resolved MusicBrainz Release and TrackManifest.
// Track-level ArtistCredit is preserved on Various Artists compilations, and multi-medium
// releases avoid blindly copying disc 1's Format onto later discs when mediaByDisc is absent.
func PlanReleaseTags(rel domain.Release, track domain.TrackManifest, mediaByDisc map[int]string) TagPatch {
	disc := track.DiscNumber
	if disc <= 0 {
		disc = 1
	}

	discTrackTotal := 0
	discTotal := 0
	for _, tr := range rel.Tracks {
		trDisc := tr.DiscNumber
		if trDisc <= 0 {
			trDisc = 1
		}
		if trDisc == disc {
			discTrackTotal++
		}
		if trDisc > discTotal {
			discTotal = trDisc
		}
	}

	// Preserve per-track credit on compilations; never overwrite track artist with "Various Artists".
	trackArtist := strings.TrimSpace(track.ArtistCredit)
	if trackArtist == "" && !matcher.IsVariousArtists(rel.ArtistCredit) {
		trackArtist = strings.TrimSpace(rel.ArtistCredit)
	}

	albumArtist := strings.TrimSpace(rel.ArtistCredit)
	if albumArtist == "" {
		if containsMBID(rel.ArtistMBIDs, domain.VariousArtistsMBID) {
			albumArtist = "Various Artists"
		} else if trackArtist != "" {
			albumArtist = trackArtist
		}
	}

	var trackArtistMBIDs []string
	if len(track.ArtistMBIDs) > 0 {
		trackArtistMBIDs = normalizeMBIDSlice(track.ArtistMBIDs)
	} else if !matcher.IsVariousArtists(rel.ArtistCredit) {
		trackArtistMBIDs = normalizeMBIDSlice(rel.ArtistMBIDs)
	}

	albumArtistMBIDs := normalizeMBIDSlice(rel.ArtistMBIDs)

	var media string
	if mediaByDisc != nil {
		media = strings.TrimSpace(mediaByDisc[disc])
	} else if disc == 1 {
		// domain.Release.Format only reflects the first medium on multi-disc/hybrid releases.
		media = strings.TrimSpace(rel.Format)
	}

	patch := TagPatch{
		Title:            strPtrIfNonEmpty(track.Title),
		Artist:           strPtrIfNonEmpty(trackArtist),
		AlbumArtist:      strPtrIfNonEmpty(albumArtist),
		Album:            strPtrIfNonEmpty(rel.Title),
		Date:             strPtrIfNonEmpty(rel.ReleaseDate),
		TrackNumber:      intPtrIfPositive(track.Position),
		DiscNumber:       intPtrIfPositive(disc),
		TrackTotal:       intPtrIfPositive(discTrackTotal),
		DiscTotal:        intPtrIfPositive(discTotal),
		ReleaseGroupMBID: mbidPtrIfValid(rel.ReleaseGroupMBID),
		ReleaseMBID:      mbidPtrIfValid(rel.MBID),
		ReleaseTrackMBID: mbidPtrIfValid(track.ReleaseTrackMBID),
		RecordingMBID:    mbidPtrIfValid(track.RecordingMBID),
		ReleaseCountry:   strPtrIfNonEmpty(rel.Country),
		Media:            strPtrIfNonEmpty(media),
	}

	if trackArtist != "" {
		artists := []string{trackArtist}
		patch.Artists = &artists
	}
	if len(trackArtistMBIDs) > 0 {
		patch.ArtistMBIDs = &trackArtistMBIDs
	}
	if len(albumArtistMBIDs) > 0 {
		patch.AlbumArtistMBIDs = &albumArtistMBIDs
	}
	if lbl := strings.TrimSpace(rel.Label); lbl != "" {
		labels := []string{lbl}
		patch.Label = &labels
	}
	if cat := strings.TrimSpace(rel.CatalogNumber); cat != "" {
		cats := []string{cat}
		patch.CatalogNumber = &cats
	}
	if m := yearPrefixRe.FindString(strings.TrimSpace(rel.ReleaseDate)); m != "" {
		if y, err := strconv.Atoi(m); err == nil && y > 0 {
			patch.Year = &y
		}
	}

	return patch
}

// PlanChanges computes the minimal TagDiff and filtered TagPatch between current and wanted tags.
func PlanChanges(current AudioTags, wanted TagPatch, opts ApplyOptions) (TagDiff, TagPatch) {
	var diff TagDiff
	var out TagPatch
	p := tagChangePlanner{opts: opts, diff: &diff}

	p.applyStr("title", current.Title, wanted.Title, &out.Title)
	p.applyStr("artist", current.Artist, wanted.Artist, &out.Artist)

	// Avoid writing a redundant multi-value artists list when solo artist matches,
	// and never clobber an existing multi-artist list with a single credit string.
	if wanted.Artists != nil && !isRedundantSoloArtist(current, wanted, out.Artist) && !wouldClobberMultiArtist(current.Artists, *wanted.Artists) {
		p.applySlice("artists", current.Artists, wanted.Artists, &out.Artists)
	}

	p.applyStr("albumArtist", current.AlbumArtist, wanted.AlbumArtist, &out.AlbumArtist)
	p.applyStr("album", current.Album, wanted.Album, &out.Album)
	p.applyInt("year", current.Year, wanted.Year, &out.Year)
	if !wouldDowngradeDate(current.Date, wanted.Date) {
		p.applyStr("date", current.Date, wanted.Date, &out.Date)
	}
	p.applyInt("trackNumber", current.TrackNumber, wanted.TrackNumber, &out.TrackNumber)
	p.applyInt("discNumber", current.DiscNumber, wanted.DiscNumber, &out.DiscNumber)
	p.applyInt("trackTotal", current.TrackTotal, wanted.TrackTotal, &out.TrackTotal)
	p.applyInt("discTotal", current.DiscTotal, wanted.DiscTotal, &out.DiscTotal)
	coupleCountedField(&out.TrackNumber, &out.TrackTotal, current.TrackNumber, current.TrackTotal)
	coupleCountedField(&out.DiscNumber, &out.DiscTotal, current.DiscNumber, current.DiscTotal)
	p.applySlice("genres", current.Genres, wanted.Genres, &out.Genres)
	p.applySlice("artistMbid", current.ArtistMBIDs, wanted.ArtistMBIDs, &out.ArtistMBIDs)
	p.applySlice("albumArtistMbid", current.AlbumArtistMBIDs, wanted.AlbumArtistMBIDs, &out.AlbumArtistMBIDs)
	p.applyStr("releaseGroupMbid", current.ReleaseGroupMBID, wanted.ReleaseGroupMBID, &out.ReleaseGroupMBID)
	p.applyStr("releaseMbid", current.ReleaseMBID, wanted.ReleaseMBID, &out.ReleaseMBID)
	p.applyStr("recordingMbid", current.RecordingMBID, wanted.RecordingMBID, &out.RecordingMBID)
	p.applyStr("releaseTrackMbid", current.ReleaseTrackMBID, wanted.ReleaseTrackMBID, &out.ReleaseTrackMBID)
	p.applyStr("releaseCountry", current.ReleaseCountry, wanted.ReleaseCountry, &out.ReleaseCountry)
	p.applySlice("label", current.Label, wanted.Label, &out.Label)
	p.applyStr("media", current.Media, wanted.Media, &out.Media)
	p.applyStr("barcode", current.Barcode, wanted.Barcode, &out.Barcode)
	p.applySlice("catalogNumber", current.CatalogNumber, wanted.CatalogNumber, &out.CatalogNumber)
	p.applyStr("originalDate", current.OriginalDate, wanted.OriginalDate, &out.OriginalDate)
	p.applyStr("releaseType", current.ReleaseType, wanted.ReleaseType, &out.ReleaseType)
	p.applyStr("isrc", current.ISRC, wanted.ISRC, &out.ISRC)
	p.applyStr("lyrics", current.Lyrics, wanted.Lyrics, &out.Lyrics)

	if !opts.FillOnly {
		applyPlannedClears(current, wanted, opts, &out, &diff)
	}
	return diff, out
}

type tagChangePlanner struct {
	opts ApplyOptions
	diff *TagDiff
}

func (p tagChangePlanner) applyStr(field, cur string, ptr *string, target **string) {
	if ptr == nil {
		return
	}
	w := strings.TrimSpace(*ptr)
	if w == "" || w == strings.TrimSpace(cur) || (p.opts.FillOnly && !IsMissingTagValue(field, cur)) {
		return
	}
	*target = &w
	p.diff.Changes = append(p.diff.Changes, TagChange{Field: field, Before: cur, After: w})
}

func (p tagChangePlanner) applyInt(field string, cur int, ptr *int, target **int) {
	if ptr == nil || *ptr <= 0 || *ptr == cur || (p.opts.FillOnly && cur > 0) {
		return
	}
	v := *ptr
	*target = &v
	p.diff.Changes = append(p.diff.Changes, TagChange{Field: field, Before: strconv.Itoa(cur), After: strconv.Itoa(v)})
}

func (p tagChangePlanner) applySlice(field string, cur []string, ptr *[]string, target **[]string) {
	if ptr == nil {
		return
	}
	w := cleanStringSlice(*ptr)
	c := cleanStringSlice(cur)
	if len(w) == 0 || reflect.DeepEqual(w, c) || (p.opts.FillOnly && len(c) > 0) {
		return
	}
	*target = &w
	p.diff.Changes = append(p.diff.Changes, TagChange{Field: field, Before: strings.Join(c, "; "), After: strings.Join(w, "; ")})
}

func isRedundantSoloArtist(current AudioTags, wanted TagPatch, plannedArtist *string) bool {
	w := cleanStringSlice(*wanted.Artists)
	c := cleanStringSlice(current.Artists)
	effArtist := strings.TrimSpace(current.Artist)
	if plannedArtist != nil {
		effArtist = *plannedArtist
	}
	return len(c) == 0 && len(w) == 1 && w[0] == effArtist
}

func wouldClobberMultiArtist(current, wanted []string) bool {
	return len(cleanStringSlice(current)) > 1 && len(cleanStringSlice(wanted)) <= 1
}

func wouldDowngradeDate(current string, wanted *string) bool {
	if wanted == nil {
		return false
	}
	cur := strings.TrimSpace(current)
	w := strings.TrimSpace(*wanted)
	return cur != "" && w != "" && len(cur) > len(w) && strings.HasPrefix(cur, w+"-")
}

func coupleCountedField(num, total **int, curNum, curTotal int) {
	if *num == nil && *total == nil {
		return
	}
	if *num == nil && curNum > 0 {
		*num = intPtrIfPositive(curNum)
	}
	if *total == nil && curTotal > 0 {
		*total = intPtrIfPositive(curTotal)
	}
}

func applyPlannedClears(current AudioTags, wanted TagPatch, opts ApplyOptions, out *TagPatch, diff *TagDiff) {
	clearSet := make(map[string]bool)
	for _, f := range wanted.Clear {
		clearSet[f] = true
	}
	if wanted.ReleaseGroupMBID != nil && strings.TrimSpace(current.ReleaseMBID) != "" && wanted.ReleaseMBID == nil {
		clearSet["releaseMbid"] = true
	}
	if wanted.ReleaseMBID != nil && strings.TrimSpace(current.ReleaseGroupMBID) != "" && wanted.ReleaseGroupMBID == nil {
		clearSet["releaseGroupMbid"] = true
	}
	if opts.ClearStaleEditionFields {
		addStaleEditionClears(clearSet, current, wanted)
	}
	for field := range clearSet {
		before := currentFieldString(current, field)
		if before == "" {
			continue
		}
		out.Clear = append(out.Clear, field)
		diff.Changes = append(diff.Changes, TagChange{Field: field, Before: before, After: "", Cleared: true})
	}
}

func addStaleEditionClears(clearSet map[string]bool, current AudioTags, wanted TagPatch) {
	if wanted.ReleaseTrackMBID == nil && current.ReleaseTrackMBID != "" {
		clearSet["releaseTrackMbid"] = true
	}
	if wanted.ReleaseCountry == nil && current.ReleaseCountry != "" {
		clearSet["releaseCountry"] = true
	}
	if wanted.Label == nil && len(current.Label) > 0 {
		clearSet["label"] = true
	}
	if wanted.Media == nil && current.Media != "" {
		clearSet["media"] = true
	}
	if wanted.Barcode == nil && current.Barcode != "" {
		clearSet["barcode"] = true
	}
	if wanted.CatalogNumber == nil && len(current.CatalogNumber) > 0 {
		clearSet["catalogNumber"] = true
	}
}

// IsMissingTagValue reports whether a string tag value is empty or a placeholder such as "Unknown Artist".
func IsMissingTagValue(field, value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	switch field {
	case "artist", "albumArtist":
		return lower == "unknown" || lower == "unknown artist"
	case "album":
		return lower == "unknown" || lower == "unknown album"
	default:
		return false
	}
}

func currentFieldString(cur AudioTags, field string) string {
	switch field {
	case "releaseMbid":
		return cur.ReleaseMBID
	case "releaseGroupMbid":
		return cur.ReleaseGroupMBID
	case "releaseTrackMbid":
		return cur.ReleaseTrackMBID
	case "releaseCountry":
		return cur.ReleaseCountry
	case "label":
		return strings.Join(cur.Label, "; ")
	case "media":
		return cur.Media
	case "barcode":
		return cur.Barcode
	case "catalogNumber":
		return strings.Join(cur.CatalogNumber, "; ")
	default:
		return ""
	}
}

func cleanStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func normalizeMBIDSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		norm := domain.NormalizeMBID(raw)
		if !domain.IsValidMBID(norm) || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

func containsMBID(list []string, target string) bool {
	want := domain.NormalizeMBID(target)
	for _, item := range list {
		if domain.NormalizeMBID(item) == want {
			return true
		}
	}
	return false
}

func strPtrIfNonEmpty(s string) *string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return &t
}

func mbidPtrIfValid(s string) *string {
	norm := domain.NormalizeMBID(s)
	if !domain.IsValidMBID(norm) {
		return nil
	}
	return &norm
}

func intPtrIfPositive(v int) *int {
	if v <= 0 {
		return nil
	}
	cp := v
	return &cp
}
