package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

const (
	// MetadataMatchCooldownsStateKey stores per-album backoff timers via StateRepo.
	MetadataMatchCooldownsStateKey = "metadata_match_cooldowns"
	// MetadataMatchLastSummaryStateKey stores the most recent RunMetadataMatch batch summary via StateRepo.
	MetadataMatchLastSummaryStateKey = "metadata_match_last_summary"
	metadataMatchPageSize            = 500
	defaultMetadataMatchLimit        = 12
	maxMetadataMatchLimit            = 25
	metadataMatchBaseCooldown        = 7 * 24 * time.Hour
	metadataMatchMaxCooldown         = 30 * 24 * time.Hour
	metadataMatchPruneAfter          = 90 * 24 * time.Hour
	metadataMatchMinArtistSim        = 0.85
	metadataMatchMinAlbumSim         = 0.85
	metadataMatchMinScore            = 60
	metadataMatchAmbiguityMargin     = 10
	metadataMatchMinAcoustID         = 0.85
	metadataMatchMinSingleAcoustID   = 0.90
	metadataMatchMaxCandidates       = 3
	metadataMatchSearchLimit         = 10
	metadataMatchDurationTolMS       = 5000
	metadataMatchSevereDurDiffMS     = 15000
	metadataMatchMinDurAlignPct      = 0.75

	skipReasonNoMBHits             = "no_mb_hits"
	skipReasonTrackCountMismatch   = "track_count_mismatch"
	skipReasonLowSimilarity        = "low_similarity"
	skipReasonDurationMismatch     = "duration_mismatch"
	skipReasonAmbiguous            = "ambiguous"
	skipReasonAcoustIDNoMatch      = "acoustid_no_match"
	skipReasonAcoustIDUnconfigured = "acoustid_unconfigured"
	skipReasonLookupError          = "lookup_error"
)

var (
	albumEditionBracketRe = regexp.MustCompile(`(?i)\s*[\[(][^\])]*\b(?:deluxe|expanded|special|limited|collector'?s?|anniversary|super\s+deluxe|japanese|international|bonus\s+tracks?|reissue|edition|version|flac|mp3|aac|m4a|ogg|opus|wav|alac|web|cd|vinyl|lp|ep|24-?bit|16-?bit|hi-?res|remaster(?:ed)?)\b[^\])]*[\])]`)
	trailingDashSpaceRe   = regexp.MustCompile(`\s*[-–—]\s*$`)
)

// MetadataMatchPayload configures a background MBID auto-matching batch run.
type MetadataMatchPayload struct {
	Limit  int    `json:"limit,omitempty"`
	Source string `json:"source,omitempty"`
}

// MetadataMatchSummary captures the outcome counts of one metadata_match run.
type MetadataMatchSummary struct {
	Matched              int
	SkippedLowConfidence int
	SkippedIgnored       int
	SkippedCooldown      int
	DeferredMBOutage     int
	TagWriteFailures     int
}

// MetadataMatchLastSummary persists the outcome of the most recent metadata_match batch run.
type MetadataMatchLastSummary struct {
	FinishedAt           time.Time `json:"finished_at"`
	Matched              int       `json:"matched"`
	SkippedLowConfidence int       `json:"skipped_low_confidence"`
	SkippedIgnored       int       `json:"skipped_ignored"`
	DeferredMBOutage     int       `json:"deferred_mb_outage"`
	TagWriteFailures     int       `json:"tag_write_failures"`
}

// MetadataMatchCooldownEntry records retry backoff state for an unmatched album.
type MetadataMatchCooldownEntry struct {
	Attempts      int       `json:"attempts"`
	CooldownUntil time.Time `json:"cooldown_until"`
	UpdatedAt     time.Time `json:"updated_at"`
	LastReason    string    `json:"last_reason,omitempty"`
}

// MetadataMatchAlbumKey returns the canonical cooldown map key for a track's album directory and title.
func MetadataMatchAlbumKey(trackPath, albumTitle string) string {
	return filepath.Dir(trackPath) + "|" + strings.ToLower(strings.TrimSpace(albumTitle))
}

type localAlbumGroup struct {
	key        string
	dir        string
	title      string
	artist     string
	rgMBID     string
	tracks     []store.LibraryTrackRow
	allIgnored bool
}

type metadataMatchCandidate struct {
	rel         domain.Release
	score       int
	viaAcoustID bool
	acoustScore float64
}

func (w *Worker) handleMetadataMatch(ctx context.Context, p MetadataMatchPayload) error {
	_, err := w.RunMetadataMatch(ctx, p)
	return err
}

type metadataMatchBatch struct {
	limit         int
	now           time.Time
	cooldowns     map[string]MetadataMatchCooldownEntry
	cooldownDirty bool
	processed     int
	anyMatched    bool
	offset        int
	carry         localAlbumGroup
	hasCarry      bool
	sum           MetadataMatchSummary
	breakerErr    error
}

func (b *metadataMatchBatch) evalGroup(ctx context.Context, w *Worker, grp localAlbumGroup) bool {
	if ctx.Err() != nil || b.processed >= b.limit {
		return false
	}
	if grp.allIgnored {
		b.sum.SkippedIgnored++
		return true
	}
	if isAlbumAlreadyFullyMatched(grp.tracks) {
		return true
	}
	if ent, ok := b.cooldowns[grp.key]; ok && ent.CooldownUntil.After(b.now) {
		b.sum.SkippedCooldown++
		return true
	}
	b.processed++

	matched, dirty, bErr := w.processMetadataMatchGroup(ctx, grp, b.cooldowns, b.now, &b.sum)
	if dirty {
		b.cooldownDirty = true
	}
	if matched {
		b.anyMatched = true
		for _, tr := range grp.tracks {
			if !domain.IsValidMBID(tr.ReleaseMBID) && b.offset > 0 {
				b.offset--
			}
		}
	}
	if bErr != nil {
		b.breakerErr = bErr
		return false
	}
	return b.processed < b.limit
}

func (b *metadataMatchBatch) drainPage(pageGroups []localAlbumGroup, eof bool) []localAlbumGroup {
	var ready []localAlbumGroup
	if b.hasCarry {
		mergedIdx := -1
		for i := range pageGroups {
			if pageGroups[i].key == b.carry.key {
				pageGroups[i] = mergeLocalAlbumGroups(b.carry, pageGroups[i])
				mergedIdx = i
				break
			}
		}
		if mergedIdx == -1 {
			ready = append(ready, b.carry)
		}
		b.hasCarry = false
	}
	if !eof && len(pageGroups) > 0 {
		b.carry = pageGroups[len(pageGroups)-1]
		b.hasCarry = true
		pageGroups = pageGroups[:len(pageGroups)-1]
	}
	return append(ready, pageGroups...)
}

func (w *Worker) finishMetadataMatchBatch(ctx context.Context, b *metadataMatchBatch, seenAny bool) (MetadataMatchSummary, error) {
	if !seenAny {
		w.recordMetadataMatchSummary(ctx, b.sum, time.Now().UTC())
		return b.sum, nil
	}
	if b.cooldownDirty {
		w.saveMetadataMatchCooldowns(ctx, b.cooldowns)
	}
	if b.anyMatched {
		if err := w.st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
			log.Printf("WARN metadata_match: refresh library summaries: %v", err)
		}
	}
	w.recordMetadataMatchSummary(ctx, b.sum, time.Now().UTC())
	return b.sum, b.breakerErr
}

// RunMetadataMatch executes one conservative background MBID auto-matching batch.
func (w *Worker) RunMetadataMatch(ctx context.Context, p MetadataMatchPayload) (MetadataMatchSummary, error) {
	if w.st == nil || !w.st.HasDB() || w.mb == nil {
		return MetadataMatchSummary{}, nil
	}
	limit := p.Limit
	if limit <= 0 {
		limit = defaultMetadataMatchLimit
	}
	if limit > maxMetadataMatchLimit {
		limit = maxMetadataMatchLimit
	}
	now := time.Now().UTC()
	if until := w.mbBreakerOpenUntil(now); until.After(now) {
		sum := MetadataMatchSummary{DeferredMBOutage: 1}
		w.recordMetadataMatchSummary(ctx, sum, now)
		return sum, &httpclient.CircuitOpenError{Host: "musicbrainz.org", Until: until}
	}

	b := &metadataMatchBatch{
		limit:     limit,
		now:       now,
		cooldowns: w.loadMetadataMatchCooldowns(ctx, now),
	}

	seenAny := false
	for b.processed < b.limit && ctx.Err() == nil && b.breakerErr == nil {
		rows, err := w.st.Tracks().ListTracksMissingReleaseMBIDPage(ctx, metadataMatchPageSize, b.offset)
		if err != nil {
			if b.cooldownDirty {
				w.saveMetadataMatchCooldowns(ctx, b.cooldowns)
			}
			if b.anyMatched {
				_ = w.st.Tracks().RefreshLibrarySummaries(ctx)
			}
			return b.sum, fmt.Errorf("metadata_match list missing: %w", err)
		}
		if len(rows) == 0 {
			if b.hasCarry {
				b.evalGroup(ctx, w, b.carry)
				b.hasCarry = false
			}
			break
		}
		seenAny = true
		b.offset += len(rows)
		eof := len(rows) < metadataMatchPageSize
		ready := b.drainPage(groupUnmatchedLocalAlbums(rows), eof)

		keepGoing := true
		for _, grp := range ready {
			if !b.evalGroup(ctx, w, grp) {
				keepGoing = false
				break
			}
		}
		if eof || !keepGoing {
			break
		}
	}
	if b.hasCarry && b.processed < b.limit && ctx.Err() == nil && b.breakerErr == nil {
		b.evalGroup(ctx, w, b.carry)
	}
	return w.finishMetadataMatchBatch(ctx, b, seenAny)
}

func (w *Worker) processMetadataMatchGroup(ctx context.Context, grp localAlbumGroup, cooldowns map[string]MetadataMatchCooldownEntry, now time.Time, sum *MetadataMatchSummary) (matched, cooldownDirty bool, breakerErr error) {
	cand, ok, skipReason, matchErr := w.findConfidentAlbumMatch(ctx, grp)
	if matchErr != nil {
		if isUpstreamBreakerErr(JobKindMetadataMatch, matchErr) {
			sum.DeferredMBOutage++
			return false, false, matchErr
		}
		if skipReason == "" {
			skipReason = skipReasonLookupError
		}
		log.Printf("INFO metadata_match: skipped %q (%s, %d tracks) reason=%s err=%v",
			grp.title, grp.artist, len(grp.tracks), skipReason, matchErr)
		// Do not cooldown albums on transient non-breaker HTTP/lookup errors.
		sum.SkippedLowConfidence++
		return false, false, nil
	}
	if !ok {
		if skipReason == "" {
			skipReason = skipReasonNoMBHits
		}
		log.Printf("INFO metadata_match: skipped %q (%s, %d tracks) reason=%s",
			grp.title, grp.artist, len(grp.tracks), skipReason)
		recordMetadataMatchCooldown(cooldowns, grp.key, now, skipReason)
		sum.SkippedLowConfidence++
		return false, true, nil
	}
	tagFails, applyErr := w.applyMetadataMatch(ctx, grp, cand.rel)
	if applyErr != nil {
		log.Printf("WARN metadata_match: failed to persist match for %q (%s) -> %s: %v", grp.title, grp.artist, cand.rel.MBID, applyErr)
		recordMetadataMatchCooldown(cooldowns, grp.key, now, applyErr.Error())
		sum.SkippedLowConfidence++
		return false, true, nil
	}
	delete(cooldowns, grp.key)
	sum.Matched++
	sum.TagWriteFailures += tagFails
	log.Printf("INFO metadata_match: matched %q (%s, %d tracks) -> release=%s rg=%s score=%d acoustid=%t",
		grp.title, grp.artist, len(grp.tracks), cand.rel.MBID, cand.rel.ReleaseGroupMBID, cand.score, cand.viaAcoustID)
	return true, true, nil
}

func (w *Worker) recordMetadataMatchSummary(ctx context.Context, sum MetadataMatchSummary, finishedAt time.Time) {
	if w.st != nil && w.st.HasDB() {
		payload := MetadataMatchLastSummary{
			FinishedAt:           finishedAt.UTC(),
			Matched:              sum.Matched,
			SkippedLowConfidence: sum.SkippedLowConfidence,
			SkippedIgnored:       sum.SkippedIgnored,
			DeferredMBOutage:     sum.DeferredMBOutage,
			TagWriteFailures:     sum.TagWriteFailures,
		}
		if err := w.st.State().SetJSON(ctx, MetadataMatchLastSummaryStateKey, payload); err != nil {
			log.Printf("WARN metadata_match: save last summary: %v", err)
		}
	}
	if sum.Matched == 0 && sum.SkippedLowConfidence == 0 && sum.DeferredMBOutage == 0 {
		log.Printf("INFO metadata_match batch: skipped eligible=0 cooldown=%d dismissed=%d",
			sum.SkippedCooldown, sum.SkippedIgnored)
		return
	}
	log.Printf("metadata_match batch: matched=%d skipped_low_confidence=%d skipped_ignored=%d skipped_cooldown=%d deferred_mb_outage=%d",
		sum.Matched, sum.SkippedLowConfidence, sum.SkippedIgnored, sum.SkippedCooldown, sum.DeferredMBOutage)
}

func groupUnmatchedLocalAlbums(rows []store.LibraryTrackRow) []localAlbumGroup {
	byKey := make(map[string]*localAlbumGroup)
	var order []string
	for _, r := range rows {
		if r.Path == "" {
			continue
		}
		dir := filepath.Dir(r.Path)
		title := strings.TrimSpace(r.AlbumTitle)
		key := MetadataMatchAlbumKey(r.Path, title)
		grp, ok := byKey[key]
		if !ok {
			grp = &localAlbumGroup{
				key:        key,
				dir:        dir,
				title:      title,
				artist:     strings.TrimSpace(domain.FirstNonEmpty(r.AlbumArtist, r.ArtistCredit)),
				rgMBID:     domain.NormalizeMBID(r.ReleaseGroupMBID),
				allIgnored: r.IgnoreMBMatching,
			}
			byKey[key] = grp
			order = append(order, key)
		} else {
			if grp.rgMBID == "" && domain.IsValidMBID(r.ReleaseGroupMBID) {
				grp.rgMBID = domain.NormalizeMBID(r.ReleaseGroupMBID)
			}
			if grp.artist == "" {
				grp.artist = strings.TrimSpace(domain.FirstNonEmpty(r.AlbumArtist, r.ArtistCredit))
			}
			if !r.IgnoreMBMatching {
				grp.allIgnored = false
			}
		}
		grp.tracks = append(grp.tracks, r)
	}
	out := make([]localAlbumGroup, 0, len(order))
	for _, k := range order {
		grp := byKey[k]
		sortLocalAlbumGroupTracks(grp.tracks)
		out = append(out, *grp)
	}
	return out
}

func sortLocalAlbumGroupTracks(tracks []store.LibraryTrackRow) {
	sort.SliceStable(tracks, func(i, j int) bool {
		di, dj := max(tracks[i].DiscNumber, 1), max(tracks[j].DiscNumber, 1)
		if di != dj {
			return di < dj
		}
		if tracks[i].TrackNumber != tracks[j].TrackNumber {
			return tracks[i].TrackNumber < tracks[j].TrackNumber
		}
		return tracks[i].ID < tracks[j].ID
	})
}

func mergeLocalAlbumGroups(dst, src localAlbumGroup) localAlbumGroup {
	if dst.rgMBID == "" && src.rgMBID != "" {
		dst.rgMBID = src.rgMBID
	}
	if dst.artist == "" && src.artist != "" {
		dst.artist = src.artist
	}
	dst.allIgnored = dst.allIgnored && src.allIgnored
	dst.tracks = append(dst.tracks, src.tracks...)
	sortLocalAlbumGroupTracks(dst.tracks)
	return dst
}

func isAlbumAlreadyFullyMatched(tracks []store.LibraryTrackRow) bool {
	if len(tracks) == 0 {
		return true
	}
	for _, tr := range tracks {
		if !domain.IsValidMBID(tr.ReleaseMBID) || !domain.IsValidMBID(tr.RecordingMBID) {
			return false
		}
	}
	return true
}

func appendSkipReason(base, next string) string {
	if next == "" {
		return base
	}
	if base == "" || base == skipReasonNoMBHits {
		return next
	}
	return base + "," + next
}

func (w *Worker) hydrateCandidateReleases(ctx context.Context, grp localAlbumGroup, editions []domain.Release) ([]domain.Release, error) {
	if len(editions) == 0 {
		return nil, nil
	}
	var out []domain.Release
	var needHydrate []domain.Release
	for _, ed := range editions {
		if len(ed.Tracks) > 0 {
			out = append(out, ed)
			continue
		}
		if !domain.IsValidMBID(ed.MBID) {
			continue
		}
		if ed.TrackCount > 0 && len(grp.tracks) > 0 && ed.TrackCount != len(grp.tracks) {
			continue
		}
		needHydrate = append(needHydrate, ed)
	}
	if len(out) > 0 || len(needHydrate) == 0 {
		return out, nil
	}
	sort.SliceStable(needHydrate, func(i, j int) bool {
		iExact := len(grp.tracks) > 0 && needHydrate[i].TrackCount == len(grp.tracks)
		jExact := len(grp.tracks) > 0 && needHydrate[j].TrackCount == len(grp.tracks)
		if iExact != jExact {
			return iExact
		}
		return false
	})
	for i := 0; i < len(needHydrate) && len(out) < metadataMatchMaxCandidates; i++ {
		rel, err := w.cachedGetRelease(ctx, needHydrate[i].MBID, releaseCacheTTL)
		if err != nil {
			if isUpstreamBreakerErr(JobKindMetadataMatch, err) {
				return nil, err
			}
			continue
		}
		if len(rel.Tracks) > 0 {
			out = append(out, rel)
		}
	}
	return out, nil
}

func (w *Worker) findMatchViaExistingRG(ctx context.Context, grp localAlbumGroup) (metadataMatchCandidate, bool, string, error) {
	if !domain.IsValidMBID(grp.rgMBID) {
		return metadataMatchCandidate{}, false, "", nil
	}
	lister, ok := w.mb.(ReleaseGroupLister)
	if !ok {
		return metadataMatchCandidate{}, false, "", nil
	}
	editions, err := w.cachedGetReleaseGroupReleases(ctx, lister, grp.rgMBID, releaseGroupCacheTTL)
	if err != nil {
		return metadataMatchCandidate{}, false, skipReasonLookupError, err
	}
	candidates, hErr := w.hydrateCandidateReleases(ctx, grp, editions)
	if hErr != nil {
		return metadataMatchCandidate{}, false, skipReasonLookupError, hErr
	}
	best, ok, reason := selectStrictBestCandidateWithReason(grp, candidates, false, 0)
	return best, ok, reason, nil
}

func (w *Worker) findConfidentAlbumMatch(ctx context.Context, grp localAlbumGroup) (metadataMatchCandidate, bool, string, error) {
	skipReason := ""
	// Strategy (a): existing valid release_group_mbid -> score editions.
	best, ok, rgReason, err := w.findMatchViaExistingRG(ctx, grp)
	if err != nil {
		return metadataMatchCandidate{}, false, skipReasonLookupError, err
	}
	if ok {
		return best, true, "", nil
	}
	if rgReason != "" {
		skipReason = rgReason
	}

	// Strategy (a2): embedded ISRC lookup (/ws/2/isrc/<ISRC>?inc=artist-credits) with duration & title checks.
	if iBest, iOK, iReason, iErr := w.findMatchViaEmbeddedISRC(ctx, grp); iErr != nil {
		return metadataMatchCandidate{}, false, skipReasonLookupError, iErr
	} else if iOK {
		return iBest, true, "", nil
	} else if iReason != "" {
		skipReason = appendSkipReason(skipReason, iReason)
	}

	// Strategy (b): text search MusicBrainz for candidate releases, fetch full tracklists for top 3.
	best, ok, textReason, err := w.findMatchViaTextSearch(ctx, grp)
	if err != nil {
		return metadataMatchCandidate{}, false, skipReasonLookupError, err
	}
	if ok {
		return best, true, "", nil
	}
	if textReason != "" {
		skipReason = textReason
	}

	// Strategy (c): optional AcoustID fallback when configured (sample up to 3 tracks).
	if w.acoustid == nil || strings.TrimSpace(w.acoustid.APIKey) == "" {
		return metadataMatchCandidate{}, false, appendSkipReason(skipReason, skipReasonAcoustIDUnconfigured), nil
	}
	if len(grp.tracks) > 0 {
		aBest, aOK, aReason, aErr := w.findMatchViaAcoustID(ctx, grp)
		if aErr != nil {
			return metadataMatchCandidate{}, false, skipReasonLookupError, aErr
		}
		if aOK {
			return aBest, true, "", nil
		}
		skipReason = appendSkipReason(skipReason, aReason)
	}

	if skipReason == "" {
		skipReason = skipReasonNoMBHits
	}
	return metadataMatchCandidate{}, false, skipReason, nil
}

// ISRCLookup is an optional extension of MusicBrainzClient for non-MBID /ws/2/isrc lookups.
type ISRCLookup interface {
	LookupISRC(ctx context.Context, isrc string) ([]mb.RecordingSearchHit, error)
}

func isrcHitConsistent(hit mb.RecordingSearchHit, tr store.LibraryTrackRow) bool {
	if tr.DurationMS > 0 && hit.DurationMS > 0 {
		diff := tr.DurationMS - hit.DurationMS
		if diff < 0 {
			diff = -diff
		}
		if diff > metadataMatchDurationTolMS {
			return false
		}
	}
	if strings.TrimSpace(tr.TrackTitle) != "" && strings.TrimSpace(hit.Title) != "" {
		if metadataNameSimilarity(tr.TrackTitle, hit.Title) < 0.75 {
			return false
		}
	}
	return true
}

func (w *Worker) matchSingleISRCHit(ctx context.Context, grp localAlbumGroup, tr store.LibraryTrackRow, hit mb.RecordingSearchHit, lister ReleaseGroupLister) (metadataMatchCandidate, bool, error) {
	if !isrcHitConsistent(hit, tr) {
		return metadataMatchCandidate{}, false, nil
	}
	rgID := domain.NormalizeMBID(hit.ReleaseGroupMBID)
	if !domain.IsValidMBID(rgID) && domain.IsValidMBID(hit.ArtistMBID) {
		if rgFinder, ok := w.mb.(interface {
			FindTrackReleaseGroup(ctx context.Context, artistMBID, trackName, albumName string) (string, error)
		}); ok {
			resolved, fErr := rgFinder.FindTrackReleaseGroup(ctx, hit.ArtistMBID, hit.Title, grp.title)
			if fErr != nil {
				return metadataMatchCandidate{}, false, fErr
			}
			rgID = domain.NormalizeMBID(resolved)
		}
	}
	if !domain.IsValidMBID(rgID) || lister == nil {
		return metadataMatchCandidate{}, false, nil
	}
	editions, gErr := w.cachedGetReleaseGroupReleases(ctx, lister, rgID, releaseGroupCacheTTL)
	if gErr != nil {
		return metadataMatchCandidate{}, false, gErr
	}
	candidates, hErr := w.hydrateCandidateReleases(ctx, grp, editions)
	if hErr != nil {
		return metadataMatchCandidate{}, false, hErr
	}
	cand, matched, _ := selectStrictBestCandidateWithReason(grp, candidates, false, 0)
	return cand, matched, nil
}

func (w *Worker) findMatchViaEmbeddedISRC(ctx context.Context, grp localAlbumGroup) (metadataMatchCandidate, bool, string, error) {
	lookup, ok := w.mb.(ISRCLookup)
	if !ok || w.tagger == nil {
		return metadataMatchCandidate{}, false, "", nil
	}
	tb := w.tagger.Backend()
	if tb == nil {
		return metadataMatchCandidate{}, false, "", nil
	}
	lister, _ := w.mb.(ReleaseGroupLister)
	maxSamples := min(len(grp.tracks), 2)
	for i := 0; i < maxSamples; i++ {
		tr := grp.tracks[i]
		tags, err := tb.ReadTags(ctx, tr.Path)
		if err != nil {
			continue
		}
		normISRC := NormalizeISRC(tags.ISRC)
		if normISRC == "" {
			continue
		}
		hits, lErr := w.cachedLookupISRC(ctx, lookup, normISRC, releaseGroupCacheTTL)
		if lErr != nil {
			return metadataMatchCandidate{}, false, skipReasonLookupError, lErr
		}
		for _, hit := range hits {
			cand, matched, mErr := w.matchSingleISRCHit(ctx, grp, tr, hit, lister)
			if mErr != nil {
				return metadataMatchCandidate{}, false, skipReasonLookupError, mErr
			}
			if matched {
				return cand, true, "", nil
			}
		}
	}
	return metadataMatchCandidate{}, false, "", nil
}

func (w *Worker) findMatchViaTextSearch(ctx context.Context, grp localAlbumGroup) (metadataMatchCandidate, bool, string, error) {
	searcher, ok := w.mb.(ReleaseSearcher)
	if !ok || grp.title == "" || grp.artist == "" {
		return metadataMatchCandidate{}, false, skipReasonNoMBHits, nil
	}
	primaryQ := fmt.Sprintf(`artist:"%s" AND release:"%s"`, escapeMBQueryTerm(grp.artist), escapeMBQueryTerm(grp.title))
	best, ok, plausible, reason, err := w.searchAndScoreReleases(ctx, searcher, grp, primaryQ)
	if err != nil || ok {
		return best, ok, reason, err
	}
	// If the exact query returned no plausible hits, run one fallback query using the stripped core title.
	if plausible == 0 {
		coreTitle := stripAlbumEditionSuffixes(grp.title)
		if coreTitle != "" && !strings.EqualFold(coreTitle, strings.TrimSpace(grp.title)) {
			fallbackQ := fmt.Sprintf(`artist:"%s" AND release:"%s"`, escapeMBQueryTerm(grp.artist), escapeMBQueryTerm(coreTitle))
			fBest, fOK, _, fReason, fErr := w.searchAndScoreReleases(ctx, searcher, grp, fallbackQ)
			if fErr != nil || fOK {
				return fBest, fOK, fReason, fErr
			}
			if fReason != "" && (reason == "" || reason == skipReasonNoMBHits) {
				reason = fReason
			}
		}
	}
	return metadataMatchCandidate{}, false, reason, nil
}

func (w *Worker) searchAndScoreReleases(ctx context.Context, searcher ReleaseSearcher, grp localAlbumGroup, query string) (metadataMatchCandidate, bool, int, string, error) {
	hits, err := searcher.SearchReleases(ctx, query, metadataMatchSearchLimit)
	if err != nil {
		return metadataMatchCandidate{}, false, 0, skipReasonLookupError, err
	}
	if len(hits) == 0 {
		return metadataMatchCandidate{}, false, 0, skipReasonNoMBHits, nil
	}
	var full []domain.Release
	plausible := 0
	sawTrackMismatch := false
	sawLowSim := false
	for _, h := range hits {
		if !domain.IsValidMBID(h.MBID) {
			continue
		}
		if h.TrackCount > 0 && h.TrackCount != len(grp.tracks) {
			sawTrackMismatch = true
			continue
		}
		if !isPlausibleReleaseHit(grp, h) {
			sawLowSim = true
			continue
		}
		plausible++
		if len(full) >= metadataMatchMaxCandidates {
			continue
		}
		rel, rErr := w.cachedGetRelease(ctx, h.MBID, releaseCacheTTL)
		if rErr != nil {
			if isUpstreamBreakerErr(JobKindMetadataMatch, rErr) {
				return metadataMatchCandidate{}, false, plausible, skipReasonLookupError, rErr
			}
			continue
		}
		if rel.ReleaseGroupMBID == "" && domain.IsValidMBID(h.ReleaseGroupMBID) {
			rel.ReleaseGroupMBID = domain.NormalizeMBID(h.ReleaseGroupMBID)
		}
		full = append(full, rel)
	}
	if len(full) == 0 {
		switch {
		case sawLowSim:
			return metadataMatchCandidate{}, false, plausible, skipReasonLowSimilarity, nil
		case sawTrackMismatch:
			return metadataMatchCandidate{}, false, plausible, skipReasonTrackCountMismatch, nil
		default:
			return metadataMatchCandidate{}, false, plausible, skipReasonNoMBHits, nil
		}
	}
	best, ok, reason := selectStrictBestCandidateWithReason(grp, full, false, 0)
	return best, ok, plausible, reason, nil
}

func isPlausibleReleaseHit(grp localAlbumGroup, h domain.Release) bool {
	if !domain.IsValidMBID(h.MBID) {
		return false
	}
	if h.TrackCount > 0 && h.TrackCount != len(grp.tracks) {
		return false
	}
	return metadataNameSimilarity(grp.artist, h.ArtistCredit) >= metadataMatchMinArtistSim &&
		albumTitleSimilarity(grp.title, h.Title) >= metadataMatchMinAlbumSim
}

type acoustIDVotedRelease struct {
	mbid  string
	votes int
	score float64
}

func selectAcoustIDSamples(tracks []store.LibraryTrackRow) []store.LibraryTrackRow {
	switch len(tracks) {
	case 0:
		return nil
	case 1:
		return []store.LibraryTrackRow{tracks[0]}
	case 2:
		return []store.LibraryTrackRow{tracks[0], tracks[1]}
	default:
		return []store.LibraryTrackRow{tracks[0], tracks[len(tracks)/2], tracks[len(tracks)-1]}
	}
}

func isTransientAcoustIDErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var co *httpclient.CircuitOpenError
	if errors.As(err, &co) {
		return true
	}
	var se *httpclient.HTTPStatusError
	if errors.As(err, &se) {
		return se.IsRateLimited() || se.StatusCode >= 500 || se.StatusCode == http.StatusRequestTimeout
	}
	var apiErr *mb.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusTooManyRequests || apiErr.StatusCode >= 500
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") ||
		strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "429") ||
		strings.Contains(msg, "503") ||
		strings.Contains(msg, "unconfigured") ||
		strings.Contains(msg, "api key")
}

func (w *Worker) collectAcoustIDReleaseVotes(ctx context.Context, samples []store.LibraryTrackRow) ([]acoustIDVotedRelease, int, error) {
	releaseScores := make(map[string]float64)
	releaseVotes := make(map[string]int)
	samplesWithHits := 0
	var transientErr error
	recordVote := func(rawID string, score float64, seen map[string]bool) {
		id := domain.NormalizeMBID(rawID)
		if !domain.IsValidMBID(id) || seen[id] {
			return
		}
		seen[id] = true
		releaseVotes[id]++
		if score > releaseScores[id] {
			releaseScores[id] = score
		}
	}
	for _, s := range samples {
		matches, err := w.acoustid.LookupFile(ctx, s.Path)
		if err != nil {
			if isTransientAcoustIDErr(err) && transientErr == nil {
				transientErr = err
			}
			continue
		}
		seen := make(map[string]bool)
		for _, m := range matches {
			if m.Score < metadataMatchMinAcoustID {
				continue
			}
			recordVote(m.ReleaseMBID, m.Score, seen)
			for _, rh := range m.Releases {
				recordVote(rh.ID, m.Score, seen)
			}
		}
		if len(seen) > 0 {
			samplesWithHits++
		}
	}
	ranked := make([]acoustIDVotedRelease, 0, len(releaseVotes))
	for id, v := range releaseVotes {
		ranked = append(ranked, acoustIDVotedRelease{mbid: id, votes: v, score: releaseScores[id]})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].votes != ranked[j].votes {
			return ranked[i].votes > ranked[j].votes
		}
		return ranked[i].score > ranked[j].score
	})
	return ranked, samplesWithHits, transientErr
}

func acoustIDConsensusAccepted(sampleCount, samplesWithHits int, cand acoustIDVotedRelease) bool {
	if sampleCount <= 1 {
		return cand.votes >= 1 && cand.score >= metadataMatchMinAcoustID
	}
	if samplesWithHits == 1 {
		return cand.votes >= 1 && cand.score >= metadataMatchMinSingleAcoustID
	}
	return cand.votes >= 2
}

func (w *Worker) findMatchViaAcoustID(ctx context.Context, grp localAlbumGroup) (metadataMatchCandidate, bool, string, error) {
	samples := selectAcoustIDSamples(grp.tracks)
	ranked, samplesWithHits, transientErr := w.collectAcoustIDReleaseVotes(ctx, samples)
	var full []domain.Release
	var bestAcoust float64
	for i := 0; i < len(ranked) && len(full) < metadataMatchMaxCandidates; i++ {
		if !acoustIDConsensusAccepted(len(samples), samplesWithHits, ranked[i]) {
			continue
		}
		rel, err := w.cachedGetRelease(ctx, ranked[i].mbid, releaseCacheTTL)
		if err != nil {
			if isUpstreamBreakerErr(JobKindMetadataMatch, err) {
				return metadataMatchCandidate{}, false, skipReasonLookupError, err
			}
			continue
		}
		if ranked[i].score > bestAcoust {
			bestAcoust = ranked[i].score
		}
		full = append(full, rel)
	}
	if len(full) == 0 {
		if transientErr != nil {
			return metadataMatchCandidate{}, false, skipReasonLookupError, transientErr
		}
		return metadataMatchCandidate{}, false, skipReasonAcoustIDNoMatch, nil
	}
	cand, ok, reason := selectStrictBestCandidateWithReason(grp, full, true, bestAcoust)
	if !ok && reason == "" {
		reason = skipReasonAcoustIDNoMatch
	}
	return cand, ok, reason, nil
}

func selectStrictBestCandidate(grp localAlbumGroup, candidates []domain.Release, viaAcoustID bool, acoustScore float64) (metadataMatchCandidate, bool) {
	cand, ok, _ := selectStrictBestCandidateWithReason(grp, candidates, viaAcoustID, acoustScore)
	return cand, ok
}

func selectStrictBestCandidateWithReason(grp localAlbumGroup, candidates []domain.Release, viaAcoustID bool, acoustScore float64) (metadataMatchCandidate, bool, string) {
	if len(candidates) == 0 || len(grp.tracks) == 0 {
		return metadataMatchCandidate{}, false, skipReasonNoMBHits
	}
	var scored []metadataMatchCandidate
	lastReject := ""
	for _, rel := range candidates {
		if !domain.IsValidMBID(rel.MBID) || len(rel.Tracks) == 0 {
			continue
		}
		sc, ok, rejectReason := scoreStrictReleaseMatchWithReason(grp, rel, viaAcoustID, acoustScore)
		if !ok {
			if rejectReason != "" {
				lastReject = rejectReason
			}
			continue
		}
		scored = append(scored, metadataMatchCandidate{
			rel:         rel,
			score:       sc,
			viaAcoustID: viaAcoustID,
			acoustScore: acoustScore,
		})
	}
	if len(scored) == 0 {
		if lastReject == "" {
			lastReject = skipReasonNoMBHits
		}
		return metadataMatchCandidate{}, false, lastReject
	}
	sort.Slice(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	best := scored[0]
	if best.score < metadataMatchMinScore {
		return metadataMatchCandidate{}, false, skipReasonLowSimilarity
	}
	// Reject ambiguous ties across different release groups.
	for i := 1; i < len(scored); i++ {
		alt := scored[i]
		if best.score-alt.score <= metadataMatchAmbiguityMargin {
			bestRG := domain.NormalizeMBID(best.rel.ReleaseGroupMBID)
			altRG := domain.NormalizeMBID(alt.rel.ReleaseGroupMBID)
			if bestRG != "" && altRG != "" && bestRG != altRG {
				return metadataMatchCandidate{}, false, skipReasonAmbiguous
			}
		}
	}
	return best, true, ""
}

func scoreStrictReleaseMatchWithReason(grp localAlbumGroup, rel domain.Release, viaAcoustID bool, acoustScore float64) (int, bool, string) {
	if len(grp.tracks) != len(rel.Tracks) {
		return 0, false, skipReasonTrackCountMismatch
	}
	if !viaAcoustID {
		if metadataNameSimilarity(grp.artist, rel.ArtistCredit) < metadataMatchMinArtistSim {
			return 0, false, skipReasonLowSimilarity
		}
		if albumTitleSimilarity(grp.title, rel.Title) < metadataMatchMinAlbumSim {
			return 0, false, skipReasonLowSimilarity
		}
	} else if acoustScore < metadataMatchMinAcoustID {
		return 0, false, skipReasonAcoustIDNoMatch
	}

	score := 40 // exact track count match
	recIndex := make(map[string]domain.TrackManifest, len(rel.Tracks))
	for _, mt := range rel.Tracks {
		if r := domain.NormalizeMBID(mt.RecordingMBID); r != "" {
			recIndex[r] = mt
		}
	}
	withDur := 0
	alignedDur := 0
	for i, lt := range grp.tracks {
		mt := rel.Tracks[i]
		if r := domain.NormalizeMBID(lt.RecordingMBID); r != "" {
			if matched, ok := recIndex[r]; ok {
				mt = matched
				score += 25
			}
		}
		if lt.DurationMS > 0 && mt.DurationMS > 0 {
			withDur++
			diff := lt.DurationMS - mt.DurationMS
			if diff < 0 {
				diff = -diff
			}
			if diff > metadataMatchSevereDurDiffMS {
				return 0, false, skipReasonDurationMismatch
			}
			if diff <= metadataMatchDurationTolMS {
				alignedDur++
				score += 8
			}
		}
	}
	if withDur > 0 && float64(alignedDur)/float64(withDur) < metadataMatchMinDurAlignPct {
		return 0, false, skipReasonDurationMismatch
	}
	if viaAcoustID && acoustScore >= metadataMatchMinAcoustID {
		score += 20
	}
	return score, true, ""
}

func (w *Worker) applyMetadataMatch(ctx context.Context, grp localAlbumGroup, rel domain.Release) (int, error) {
	relMBID := domain.NormalizeMBID(rel.MBID)
	rgMBID := domain.NormalizeMBID(domain.FirstNonEmpty(rel.ReleaseGroupMBID, grp.rgMBID))
	var primaryArtistMBID string
	for _, id := range rel.ArtistMBIDs {
		if norm := domain.NormalizeMBID(id); domain.IsValidMBID(norm) {
			primaryArtistMBID = norm
			break
		}
	}
	// Ensure releases row exists so QueueQualityUpgrades resolves release -> release_group mapping.
	if domain.IsValidMBID(relMBID) {
		if err := w.st.Artists().UpsertRelease(ctx, rel, rgMBID); err != nil {
			log.Printf("WARN metadata_match: upsert release %s (rg=%s): %v", relMBID, rgMBID, err)
		}
	}

	if err := w.st.InTx(ctx, "metadata_match_apply", func(txSt *store.Store) error {
		for i, lt := range grp.tracks {
			var mt domain.TrackManifest
			if i < len(rel.Tracks) {
				mt = rel.Tracks[i]
			}
			if err := persistMetadataMatchTrackDB(ctx, txSt, lt, mt, relMBID, rgMBID, primaryArtistMBID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}

	return w.writeMetadataMatchTags(ctx, grp, rel, relMBID, rgMBID, primaryArtistMBID), nil
}

func persistMetadataMatchTrackDB(ctx context.Context, txSt *store.Store, lt store.LibraryTrackRow, mt domain.TrackManifest, relMBID, rgMBID, primaryArtistMBID string) error {
	assignRel, assignRG := "", ""
	if !domain.IsValidMBID(lt.ReleaseMBID) && domain.IsValidMBID(relMBID) {
		assignRel = relMBID
	}
	if !domain.IsValidMBID(lt.ReleaseGroupMBID) && domain.IsValidMBID(rgMBID) {
		assignRG = rgMBID
	}
	if assignRel != "" || assignRG != "" {
		if err := txSt.Tracks().UpdateTrackReleaseAndGroupMBIDByPath(ctx, lt.Path, assignRel, assignRG); err != nil {
			return err
		}
	}
	if domain.IsValidMBID(primaryArtistMBID) {
		if err := txSt.Tracks().FillMissingTrackArtistMBIDs(ctx, lt.Path, primaryArtistMBID, primaryArtistMBID); err != nil {
			return err
		}
	}
	if !domain.IsValidMBID(lt.RecordingMBID) && domain.IsValidMBID(mt.RecordingMBID) {
		return txSt.Tracks().UpdateTrackPartialTags(ctx, lt.ID, "", "", domain.NormalizeMBID(mt.RecordingMBID), 0, 0)
	}
	return nil
}

func (w *Worker) writeMetadataMatchTags(ctx context.Context, grp localAlbumGroup, rel domain.Release, relMBID, rgMBID, primaryArtistMBID string) int {
	if w.tagger == nil || w.guard == nil {
		return 0
	}
	tagFails := 0
	for i, lt := range grp.tracks {
		ro, err := w.guard.IsReadOnlyPath(lt.Path)
		if err != nil || ro {
			continue
		}
		var mt domain.TrackManifest
		if i < len(rel.Tracks) {
			mt = rel.Tracks[i]
		}
		var existing tagger.AudioTags
		if tb := w.tagger.Backend(); tb != nil {
			existing, _ = tb.ReadTags(ctx, lt.Path)
		}
		patch := buildMissingMBIDTagPatch(lt, existing, relMBID, rgMBID, primaryArtistMBID, domain.NormalizeMBID(mt.RecordingMBID))
		if patch == nil {
			continue
		}
		if _, err := w.tagger.ApplyTags(ctx, lt.Path, *patch, tagger.ApplyOptions{}); err != nil {
			tagFails++
			log.Printf("WARN metadata_match: tag write failed for %s: %v", lt.Path, err)
		}
	}
	return tagFails
}

func buildMissingMBIDTagPatch(lt store.LibraryTrackRow, existing tagger.AudioTags, relMBID, rgMBID, artistMBID, recMBID string) *tagger.TagPatch {
	patch := &tagger.TagPatch{}
	changed := false
	if !domain.IsValidMBID(lt.ReleaseMBID) && !domain.IsValidMBID(existing.ReleaseMBID) && domain.IsValidMBID(relMBID) {
		v := relMBID
		patch.ReleaseMBID = &v
		changed = true
	}
	if !domain.IsValidMBID(lt.ReleaseGroupMBID) && !domain.IsValidMBID(existing.ReleaseGroupMBID) && domain.IsValidMBID(rgMBID) {
		v := rgMBID
		patch.ReleaseGroupMBID = &v
		changed = true
	}
	if len(existing.ArtistMBIDs) == 0 && domain.IsValidMBID(artistMBID) {
		v := []string{artistMBID}
		patch.ArtistMBIDs = &v
		changed = true
	}
	if len(existing.AlbumArtistMBIDs) == 0 && domain.IsValidMBID(artistMBID) {
		v := []string{artistMBID}
		patch.AlbumArtistMBIDs = &v
		changed = true
	}
	if !domain.IsValidMBID(lt.RecordingMBID) && !domain.IsValidMBID(existing.RecordingMBID) && domain.IsValidMBID(recMBID) {
		v := recMBID
		patch.RecordingMBID = &v
		changed = true
	}
	if !changed {
		return nil
	}
	return patch
}

func (w *Worker) loadMetadataMatchCooldowns(ctx context.Context, now time.Time) map[string]MetadataMatchCooldownEntry {
	out := make(map[string]MetadataMatchCooldownEntry)
	if w.st == nil || !w.st.HasDB() {
		return out
	}
	_, _ = w.st.State().GetJSON(ctx, MetadataMatchCooldownsStateKey, &out)
	for k, v := range out {
		if !v.UpdatedAt.IsZero() && now.Sub(v.UpdatedAt) > metadataMatchPruneAfter {
			delete(out, k)
		}
	}
	return out
}

func (w *Worker) saveMetadataMatchCooldowns(ctx context.Context, m map[string]MetadataMatchCooldownEntry) {
	if w.st == nil || !w.st.HasDB() {
		return
	}
	if err := w.st.State().SetJSON(ctx, MetadataMatchCooldownsStateKey, m); err != nil {
		log.Printf("WARN metadata_match: save cooldowns: %v", err)
	}
}

func recordMetadataMatchCooldown(m map[string]MetadataMatchCooldownEntry, key string, now time.Time, reason string) {
	ent := m[key]
	ent.Attempts++
	ent.UpdatedAt = now
	if r := strings.TrimSpace(reason); r != "" {
		if len(r) > 240 {
			r = r[:240]
		}
		ent.LastReason = r
	}
	dur := metadataMatchBaseCooldown
	for i := 1; i < ent.Attempts && dur < metadataMatchMaxCooldown; i++ {
		dur *= 2
	}
	if dur > metadataMatchMaxCooldown {
		dur = metadataMatchMaxCooldown
	}
	ent.CooldownUntil = now.Add(dur)
	m[key] = ent
}

func escapeMBQueryTerm(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func stripAlbumEditionSuffixes(s string) string {
	cleaned := matcher.CoreTitle(s)
	cleaned = albumEditionBracketRe.ReplaceAllString(cleaned, "")
	cleaned = trailingDashSpaceRe.ReplaceAllString(cleaned, "")
	return strings.TrimSpace(cleaned)
}

func albumTitleSimilarity(localTitle, mbTitle string) float64 {
	best := metadataNameSimilarity(localTitle, mbTitle)
	coreA := stripAlbumEditionSuffixes(localTitle)
	coreB := stripAlbumEditionSuffixes(mbTitle)
	if coreA != "" && coreB != "" {
		if s := metadataNameSimilarity(coreA, coreB); s > best {
			best = s
		}
	}
	return best
}

func metadataNameSimilarity(a, b string) float64 {
	na := matcher.NormalizeText(a)
	nb := matcher.NormalizeText(b)
	fa := domain.FoldSearchText(a)
	fb := domain.FoldSearchText(b)
	if (na == "" && fa == "") || (nb == "" && fb == "") {
		return 0
	}
	if (na != "" && na == nb) || (fa != "" && fa == fb) {
		return 1.0
	}
	best := tokenJaccardSimilarity(na, nb)
	if s := tokenJaccardSimilarity(fa, fb); s > best {
		best = s
	}
	// For single-token / CJK / no-space strings, combine with rune-bigram similarity
	// so minor punctuation or script variations do not drop immediately to 0.0.
	if len(strings.Fields(na)) <= 1 || len(strings.Fields(nb)) <= 1 ||
		len(strings.Fields(fa)) <= 1 || len(strings.Fields(fb)) <= 1 {
		if s := runeBigramSimilarity(na, nb); s > best {
			best = s
		}
		if s := runeBigramSimilarity(fa, fb); s > best {
			best = s
		}
	}
	return best
}

func tokenJaccardSimilarity(a, b string) float64 {
	ta := strings.Fields(a)
	tb := strings.Fields(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	setA := make(map[string]bool, len(ta))
	for _, tok := range ta {
		setA[tok] = true
	}
	common := 0
	seenB := make(map[string]bool, len(tb))
	for _, tok := range tb {
		if seenB[tok] {
			continue
		}
		seenB[tok] = true
		if setA[tok] {
			common++
		}
	}
	union := len(setA) + len(seenB) - common
	if union == 0 {
		return 0
	}
	return float64(common) / float64(union)
}

func runeBigramSimilarity(a, b string) float64 {
	compact := func(s string) []rune {
		var out []rune
		for _, r := range s {
			if r != ' ' && r != '\t' {
				out = append(out, r)
			}
		}
		return out
	}
	ra := compact(a)
	rb := compact(b)
	if len(ra) == 0 || len(rb) == 0 {
		return 0
	}
	if len(ra) == 1 && len(rb) == 1 {
		if ra[0] == rb[0] {
			return 1.0
		}
		return 0
	}
	if len(ra) < 2 || len(rb) < 2 {
		return 0
	}
	counts := make(map[string]int, len(ra)-1)
	for i := 0; i < len(ra)-1; i++ {
		counts[string(ra[i:i+2])]++
	}
	common := 0
	for i := 0; i < len(rb)-1; i++ {
		bg := string(rb[i : i+2])
		if counts[bg] > 0 {
			counts[bg]--
			common++
		}
	}
	total := (len(ra) - 1) + (len(rb) - 1)
	if total == 0 {
		return 0
	}
	return float64(2*common) / float64(total)
}
