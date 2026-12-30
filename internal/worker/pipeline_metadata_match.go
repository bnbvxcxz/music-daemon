package worker

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

const (
	// MetadataMatchCooldownsStateKey stores per-album backoff timers in daemon_state.
	MetadataMatchCooldownsStateKey = "metadata_match_cooldowns"
	// MetadataMatchLastSummaryStateKey stores the most recent RunMetadataMatch batch summary in daemon_state.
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
	metadataMatchMaxCandidates       = 3
	metadataMatchDurationTolMS       = 3000
	metadataMatchSevereDurDiffMS     = 10000
	metadataMatchMinDurAlignPct      = 0.80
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

// RunMetadataMatch executes one conservative background MBID auto-matching batch.
func (w *Worker) RunMetadataMatch(ctx context.Context, p MetadataMatchPayload) (MetadataMatchSummary, error) {
	var sum MetadataMatchSummary
	if w.st == nil || !w.st.HasDB() || w.mb == nil {
		return sum, nil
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
		sum.DeferredMBOutage = 1
		w.recordMetadataMatchSummary(ctx, sum, now)
		return sum, &httpclient.CircuitOpenError{Host: "musicbrainz.org", Until: until}
	}

	cooldowns := w.loadMetadataMatchCooldowns(ctx, now)
	cooldownDirty := false
	processed := 0
	anyMatched := false
	var breakerErr error
	var carry localAlbumGroup
	hasCarry := false
	offset := 0

	evalGroup := func(grp localAlbumGroup) bool {
		if ctx.Err() != nil || processed >= limit {
			return false
		}
		if grp.allIgnored {
			sum.SkippedIgnored++
			return true
		}
		if isAlbumAlreadyFullyMatched(grp.tracks) {
			return true
		}
		if ent, ok := cooldowns[grp.key]; ok && ent.CooldownUntil.After(now) {
			return true
		}
		processed++

		matched, dirty, bErr := w.processMetadataMatchGroup(ctx, grp, cooldowns, now, &sum)
		if dirty {
			cooldownDirty = true
		}
		if matched {
			anyMatched = true
			for _, tr := range grp.tracks {
				if !domain.IsValidMBID(tr.ReleaseMBID) && offset > 0 {
					offset--
				}
			}
		}
		if bErr != nil {
			breakerErr = bErr
			return false
		}
		return processed < limit
	}

	seenAny := false
	for processed < limit && ctx.Err() == nil && breakerErr == nil {
		rows, err := w.st.Tracks().ListTracksMissingReleaseMBIDPage(ctx, metadataMatchPageSize, offset)
		if err != nil {
			if cooldownDirty {
				w.saveMetadataMatchCooldowns(ctx, cooldowns)
			}
			if anyMatched {
				_ = w.st.Tracks().RefreshLibrarySummaries(ctx)
			}
			return sum, fmt.Errorf("metadata_match list missing: %w", err)
		}
		if len(rows) == 0 {
			if hasCarry {
				evalGroup(carry)
				hasCarry = false
			}
			break
		}
		seenAny = true
		offset += len(rows)
		eof := len(rows) < metadataMatchPageSize
		pageGroups := groupUnmatchedLocalAlbums(rows)

		var ready []localAlbumGroup
		if hasCarry {
			mergedIdx := -1
			for i := range pageGroups {
				if pageGroups[i].key == carry.key {
					pageGroups[i] = mergeLocalAlbumGroups(carry, pageGroups[i])
					mergedIdx = i
					break
				}
			}
			if mergedIdx == -1 {
				ready = append(ready, carry)
			}
			hasCarry = false
		}
		if !eof && len(pageGroups) > 0 {
			carry = pageGroups[len(pageGroups)-1]
			hasCarry = true
			pageGroups = pageGroups[:len(pageGroups)-1]
		}
		ready = append(ready, pageGroups...)

		keepGoing := true
		for _, grp := range ready {
			if !evalGroup(grp) {
				keepGoing = false
				break
			}
		}
		if eof || !keepGoing {
			break
		}
	}
	if hasCarry && processed < limit && ctx.Err() == nil && breakerErr == nil {
		evalGroup(carry)
	}

	if !seenAny {
		w.recordMetadataMatchSummary(ctx, sum, time.Now().UTC())
		return sum, nil
	}

	if cooldownDirty {
		w.saveMetadataMatchCooldowns(ctx, cooldowns)
	}
	if anyMatched {
		if err := w.st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
			log.Printf("WARN metadata_match: refresh library summaries: %v", err)
		}
	}
	w.recordMetadataMatchSummary(ctx, sum, time.Now().UTC())
	return sum, breakerErr
}

func (w *Worker) processMetadataMatchGroup(ctx context.Context, grp localAlbumGroup, cooldowns map[string]MetadataMatchCooldownEntry, now time.Time, sum *MetadataMatchSummary) (matched, cooldownDirty bool, breakerErr error) {
	cand, ok, matchErr := w.findConfidentAlbumMatch(ctx, grp)
	if matchErr != nil {
		if _, isBreaker := musicBrainzBreakerDeferUntil(matchErr, time.Now().UTC()); isBreaker {
			sum.DeferredMBOutage++
			return false, false, matchErr
		}
		domain.Debugf("metadata_match: lookup error for %q (%s): %v", grp.title, grp.artist, matchErr)
		recordMetadataMatchCooldown(cooldowns, grp.key, now)
		sum.SkippedLowConfidence++
		return false, true, nil
	}
	if !ok {
		recordMetadataMatchCooldown(cooldowns, grp.key, now)
		sum.SkippedLowConfidence++
		return false, true, nil
	}
	tagFails, applyErr := w.applyMetadataMatch(ctx, grp, cand.rel)
	if applyErr != nil {
		log.Printf("WARN metadata_match: failed to persist match for %q (%s) -> %s: %v", grp.title, grp.artist, cand.rel.MBID, applyErr)
		recordMetadataMatchCooldown(cooldowns, grp.key, now)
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
	log.Printf("metadata_match batch: matched=%d skipped_low_confidence=%d skipped_ignored=%d deferred_mb_outage=%d",
		sum.Matched, sum.SkippedLowConfidence, sum.SkippedIgnored, sum.DeferredMBOutage)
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

func (w *Worker) findConfidentAlbumMatch(ctx context.Context, grp localAlbumGroup) (metadataMatchCandidate, bool, error) {
	// Strategy (a): existing valid release_group_mbid -> score editions.
	if domain.IsValidMBID(grp.rgMBID) {
		if lister, ok := w.mb.(ReleaseGroupLister); ok {
			editions, err := w.cachedGetReleaseGroupReleases(ctx, lister, grp.rgMBID, releaseGroupCacheTTL)
			if err != nil {
				return metadataMatchCandidate{}, false, err
			}
			if best, ok := selectStrictBestCandidate(grp, editions, false, 0); ok {
				return best, true, nil
			}
		}
	}

	// Strategy (b): text search MusicBrainz for candidate releases, fetch full tracklists for top 3.
	if best, ok, err := w.findMatchViaTextSearch(ctx, grp); err != nil || ok {
		return best, ok, err
	}

	// Strategy (c): optional AcoustID fallback when configured (sample first + last track).
	if w.acoustid != nil && strings.TrimSpace(w.acoustid.APIKey) != "" && len(grp.tracks) > 0 {
		return w.findMatchViaAcoustID(ctx, grp)
	}

	return metadataMatchCandidate{}, false, nil
}

func (w *Worker) findMatchViaTextSearch(ctx context.Context, grp localAlbumGroup) (metadataMatchCandidate, bool, error) {
	searcher, ok := w.mb.(ReleaseSearcher)
	if !ok || grp.title == "" || grp.artist == "" {
		return metadataMatchCandidate{}, false, nil
	}
	q := fmt.Sprintf(`artist:"%s" AND release:"%s"`, escapeMBQueryTerm(grp.artist), escapeMBQueryTerm(grp.title))
	hits, err := searcher.SearchReleases(ctx, q, 5)
	if err != nil {
		return metadataMatchCandidate{}, false, err
	}
	var full []domain.Release
	for _, h := range hits {
		if len(full) >= metadataMatchMaxCandidates || !isPlausibleReleaseHit(grp, h) {
			continue
		}
		rel, rErr := w.cachedGetRelease(ctx, h.MBID, releaseCacheTTL)
		if rErr != nil {
			if _, isBreaker := musicBrainzBreakerDeferUntil(rErr, time.Now().UTC()); isBreaker {
				return metadataMatchCandidate{}, false, rErr
			}
			continue
		}
		if rel.ReleaseGroupMBID == "" && domain.IsValidMBID(h.ReleaseGroupMBID) {
			rel.ReleaseGroupMBID = domain.NormalizeMBID(h.ReleaseGroupMBID)
		}
		full = append(full, rel)
	}
	best, ok := selectStrictBestCandidate(grp, full, false, 0)
	return best, ok, nil
}

func isPlausibleReleaseHit(grp localAlbumGroup, h domain.Release) bool {
	if !domain.IsValidMBID(h.MBID) {
		return false
	}
	if h.TrackCount > 0 && h.TrackCount != len(grp.tracks) {
		return false
	}
	return metadataNameSimilarity(grp.artist, h.ArtistCredit) >= metadataMatchMinArtistSim &&
		metadataNameSimilarity(grp.title, h.Title) >= metadataMatchMinAlbumSim
}

type acoustIDVotedRelease struct {
	mbid  string
	votes int
	score float64
}

func (w *Worker) collectAcoustIDReleaseVotes(ctx context.Context, samples []store.LibraryTrackRow) []acoustIDVotedRelease {
	releaseScores := make(map[string]float64)
	releaseVotes := make(map[string]int)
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
	return ranked
}

func (w *Worker) findMatchViaAcoustID(ctx context.Context, grp localAlbumGroup) (metadataMatchCandidate, bool, error) {
	samples := []store.LibraryTrackRow{grp.tracks[0]}
	if len(grp.tracks) > 1 {
		samples = append(samples, grp.tracks[len(grp.tracks)-1])
	}
	ranked := w.collectAcoustIDReleaseVotes(ctx, samples)
	var full []domain.Release
	var bestAcoust float64
	for i := 0; i < len(ranked) && i < metadataMatchMaxCandidates; i++ {
		if len(samples) > 1 && ranked[i].votes < len(samples) {
			continue
		}
		rel, err := w.cachedGetRelease(ctx, ranked[i].mbid, releaseCacheTTL)
		if err != nil {
			if _, isBreaker := musicBrainzBreakerDeferUntil(err, time.Now().UTC()); isBreaker {
				return metadataMatchCandidate{}, false, err
			}
			continue
		}
		if ranked[i].score > bestAcoust {
			bestAcoust = ranked[i].score
		}
		full = append(full, rel)
	}
	cand, ok := selectStrictBestCandidate(grp, full, true, bestAcoust)
	return cand, ok, nil
}

func selectStrictBestCandidate(grp localAlbumGroup, candidates []domain.Release, viaAcoustID bool, acoustScore float64) (metadataMatchCandidate, bool) {
	if len(candidates) == 0 || len(grp.tracks) == 0 {
		return metadataMatchCandidate{}, false
	}
	var scored []metadataMatchCandidate
	for _, rel := range candidates {
		if !domain.IsValidMBID(rel.MBID) || len(rel.Tracks) == 0 {
			continue
		}
		sc, ok := scoreStrictReleaseMatch(grp, rel, viaAcoustID, acoustScore)
		if !ok {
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
		return metadataMatchCandidate{}, false
	}
	sort.Slice(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	best := scored[0]
	if best.score < metadataMatchMinScore {
		return metadataMatchCandidate{}, false
	}
	// Reject ambiguous ties across different release groups.
	for i := 1; i < len(scored); i++ {
		alt := scored[i]
		if best.score-alt.score <= metadataMatchAmbiguityMargin {
			bestRG := domain.NormalizeMBID(best.rel.ReleaseGroupMBID)
			altRG := domain.NormalizeMBID(alt.rel.ReleaseGroupMBID)
			if bestRG != "" && altRG != "" && bestRG != altRG {
				return metadataMatchCandidate{}, false
			}
		}
	}
	return best, true
}

func scoreStrictReleaseMatch(grp localAlbumGroup, rel domain.Release, viaAcoustID bool, acoustScore float64) (int, bool) {
	if len(grp.tracks) != len(rel.Tracks) {
		return 0, false
	}
	if !viaAcoustID {
		if metadataNameSimilarity(grp.artist, rel.ArtistCredit) < metadataMatchMinArtistSim {
			return 0, false
		}
		if metadataNameSimilarity(grp.title, rel.Title) < metadataMatchMinAlbumSim {
			return 0, false
		}
	} else if acoustScore < metadataMatchMinAcoustID {
		return 0, false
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
				return 0, false
			}
			if diff <= metadataMatchDurationTolMS {
				alignedDur++
				score += 8
			}
		}
	}
	if withDur > 0 && float64(alignedDur)/float64(withDur) < metadataMatchMinDurAlignPct {
		return 0, false
	}
	if viaAcoustID && acoustScore >= metadataMatchMinAcoustID {
		score += 20
	}
	return score, true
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

func recordMetadataMatchCooldown(m map[string]MetadataMatchCooldownEntry, key string, now time.Time) {
	ent := m[key]
	ent.Attempts++
	ent.UpdatedAt = now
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

func metadataNameSimilarity(a, b string) float64 {
	na := matcher.NormalizeText(a)
	nb := matcher.NormalizeText(b)
	if na == "" || nb == "" {
		return 0
	}
	if na == nb {
		return 1.0
	}
	ta := strings.Fields(na)
	tb := strings.Fields(nb)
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
