package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

// IsDefaultMonitoredReleaseGroup matches studio Albums and EPs with no secondary types.
func IsDefaultMonitoredReleaseGroup(rg domain.ReleaseGroup) bool {
	pt := strings.TrimSpace(rg.PrimaryType)
	return (strings.EqualFold(pt, "Album") || strings.EqualFold(pt, "EP")) && len(rg.SecondaryTypes) == 0
}

func (w *Worker) lookupDirectArtistRule(ctx context.Context, normArtist string) (*domain.MonitoringRule, bool) {
	if !domain.IsValidMBID(normArtist) {
		return nil, false
	}
	if a, ok, err := w.st.Artists().GetArtistRuleAssignment(ctx, normArtist); err == nil && ok {
		switch domain.RuleMode(strings.ToLower(strings.TrimSpace(string(a.Mode)))) {
		case domain.RuleModeDefault:
			return nil, true
		case domain.RuleModePreset, domain.RuleModeCustom:
			if strings.TrimSpace(string(a.Rule.Scope)) != "" {
				r := a.Rule
				return &r, false
			}
		}
		return nil, false
	}
	if r, ok, err := w.st.Artists().GetArtistRule(ctx, normArtist); err == nil && ok {
		return &r, false
	}
	var legacy domain.MonitoringRule
	if raw, _, ok, err := w.st.State().Get(ctx, "artist_rule:"+normArtist); err == nil && ok && raw != "" && json.Unmarshal([]byte(raw), &legacy) == nil {
		return &legacy, false
	}
	return nil, false
}

func (w *Worker) lookupMonitoringRule(ctx context.Context, artistMBID string) (domain.MonitoringRule, bool) {
	if !w.st.HasDB() {
		return domain.MonitoringRule{}, false
	}
	normArtist := domain.NormalizeMBID(artistMBID)
	directRule, explicitDefault := w.lookupDirectArtistRule(ctx, normArtist)
	var rules map[string]domain.MonitoringRule
	if directRule == nil && !explicitDefault {
		if raw, _, ok, err := w.st.State().Get(ctx, store.StateKeyArtistRules); err == nil && ok && raw != "" {
			_ = json.Unmarshal([]byte(raw), &rules)
		}
	}
	var defRule *domain.MonitoringRule
	if raw, _, ok, err := w.st.State().Get(ctx, store.StateKeyDefaultRule); err == nil && ok && raw != "" {
		var dr domain.MonitoringRule
		if json.Unmarshal([]byte(raw), &dr) == nil {
			defRule = &dr
		}
	}
	if directRule == nil && len(rules) == 0 && defRule == nil && !explicitDefault {
		return domain.MonitoringRule{}, false
	}
	return domain.ResolveArtistRule(normArtist, directRule, rules, defRule), true
}

func shouldMonitorRGWithRule(r domain.MonitoringRule, found bool, rg domain.ReleaseGroup) bool {
	if !found {
		return IsDefaultMonitoredReleaseGroup(rg)
	}
	return domain.ShouldMonitorReleaseGroup(r, rg, time.Now().UTC())
}

func (w *Worker) shouldMonitorRG(ctx context.Context, artistMBID string, rg domain.ReleaseGroup) bool {
	r, found := w.lookupMonitoringRule(ctx, artistMBID)
	return shouldMonitorRGWithRule(r, found, rg)
}

func (w *Worker) handleArtistMonitor(ctx context.Context, p ArtistMonitorPayload) error {
	if ok, reason := w.rootsWritable(); !ok {
		return fmt.Errorf("worker paused: %s", reason)
	}
	if w.mb == nil {
		return fmt.Errorf("musicbrainz client is nil")
	}
	rgs, err := w.cachedListArtistReleaseGroups(ctx, p.ArtistMBID, artistReleaseGroupsCacheTTL)
	if err != nil {
		return err
	}

	domain.Debugf("artist_monitor: mbid=%s artist=%q release_groups=%d", p.ArtistMBID, p.ArtistName, len(rgs))
	ownedRGs, ownedTitles := w.loadOwnedRGAndTitles(ctx, p.ArtistName)
	rule, hasRule := w.lookupMonitoringRule(ctx, p.ArtistMBID)

	for _, rg := range rgs {
		if rg.ArtistMBID == "" {
			rg.ArtistMBID = domain.NormalizeMBID(p.ArtistMBID)
		}
		if !shouldMonitorRGWithRule(rule, hasRule, rg) {
			continue
		}
		if w.st.HasDB() {
			if err := w.enqueueMonitoredReleaseGroup(ctx, p, rg, ownedRGs, ownedTitles); err != nil {
				return err
			}
		}
	}

	if w.st.HasDB() {
		_ = w.st.Artists().TouchArtistChecked(ctx, domain.NormalizeMBID(p.ArtistMBID), time.Now().UTC())
	}
	return nil
}

func (w *Worker) enqueueMonitoredReleaseGroup(ctx context.Context, p ArtistMonitorPayload, rg domain.ReleaseGroup, ownedRGs, ownedTitles map[string]bool) error {
	normRG := domain.NormalizeMBID(rg.MBID)
	isOwned := false
	if normRG != "" {
		isOwned = ownedRGs[normRG] && w.isReleaseGroupCompleteInLibrary(ctx, normRG)
	} else {
		isOwned = ownedTitles[strings.ToLower(strings.TrimSpace(rg.Title))]
	}
	if isOwned {
		_, err := w.upsertMonitoredReleaseGroup(ctx, rg)
		return err
	}
	var wantedID int64
	var needEnqueue bool
	if err := w.st.InTx(ctx, "artist monitor queue rg", func(tx *store.Store) error {
		inserted, err := tx.Artists().UpsertNewMonitoredReleaseGroup(ctx, rg)
		if err != nil || !inserted {
			return err
		}
		id, err := tx.Wanted().InsertWanted(ctx, store.WantedInsert{
			Kind:             "release",
			ReleaseGroupMBID: rg.MBID,
			ArtistName:       p.ArtistName,
			Title:            rg.Title,
			Status:           string(domain.WantedStatusPending),
			RequestedBy:      "artist_monitor",
		})
		if err != nil {
			return fmt.Errorf("insert wanted_item for rg %s: %w", rg.MBID, err)
		}
		wantedID = id
		needEnqueue = true
		return nil
	}); err != nil {
		return err
	}
	if !needEnqueue {
		return nil
	}
	if _, err := w.queue.EnqueueIdempotent(ctx, JobKindReleaseAcquire, ReleaseAcquirePayload{
		WantedID:         wantedID,
		ReleaseGroupMBID: rg.MBID,
		ArtistName:       p.ArtistName,
		Title:            rg.Title,
		Origin:           "artist_monitor",
		AutoQueued:       true,
	}, "release_group_mbid", rg.MBID, time.Now().UTC()); err != nil {
		return err
	}
	domain.Debugf("artist_monitor: queued wanted=%d rg=%s title=%q", wantedID, rg.MBID, rg.Title)
	return nil
}

const (
	// ArtistSyncTTL defines the ~6-month cache window for background artist metadata enrichment.
	ArtistSyncTTL     = 180 * 24 * time.Hour
	artistSyncSpacing = 2 * time.Second
)

// ArtistSyncPayload configures a gentle background artist metadata caching batch.
type ArtistSyncPayload struct {
	Limit int `json:"limit"`
}

func (w *Worker) handleArtistSync(ctx context.Context, p ArtistSyncPayload) error {
	if w.mb == nil || w.st == nil || !w.st.HasDB() {
		return nil
	}
	limit := p.Limit
	if limit <= 0 || limit > 10 {
		limit = 5
	}
	mbids, err := w.st.Artists().ListLibraryArtistMBIDsNeedingSync(ctx, ArtistSyncTTL, limit)
	if err != nil {
		return err
	}
	for i, mbid := range mbids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if i > 0 {
			t := time.NewTimer(artistSyncSpacing)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		rgs, err := w.cachedListArtistReleaseGroups(ctx, mbid, ArtistSyncTTL)
		if err != nil {
			if isUpstreamBreakerErr(JobKindArtistSync, err) {
				return err
			}
			domain.Debugf("artist_sync: mbid=%s err=%v", mbid, err)
			continue
		}
		domain.Debugf("artist_sync: cached mbid=%s release_groups=%d", mbid, len(rgs))
	}
	return nil
}

// NeedsCanonicalTracklist reports whether rel is a pseudo-release or has
// missing/unindexed track metadata that should be hydrated from an official pressing.
func NeedsCanonicalTracklist(rel domain.Release) bool {
	if !domain.IsValidMBID(rel.ReleaseGroupMBID) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(rel.Status), "Pseudo-Release") || len(rel.Tracks) == 0 {
		return true
	}
	for _, tr := range rel.Tracks {
		if tr.RecordingMBID == "" || tr.DurationMS == 0 {
			return true
		}
	}
	return false
}

// MergeCanonicalTracklist enriches a pseudo-release or sparse release with
// canonical track MBIDs, durations, and title aliases from an official pressing
// while preserving the selected release's metadata and disc/track numbering.
func mergeTrackAliases(dst *domain.TrackManifest, ot domain.TrackManifest) {
	for _, alias := range append([]string{ot.Title}, ot.Aliases...) {
		alias = strings.TrimSpace(alias)
		if alias == "" || strings.EqualFold(alias, dst.Title) || domain.ContainsFold(dst.Aliases, alias) {
			continue
		}
		dst.Aliases = append(dst.Aliases, alias)
	}
}

// MergeCanonicalTracklist performs MergeCanonicalTracklist.
func MergeCanonicalTracklist(rel, official domain.Release) domain.Release {
	if len(official.Tracks) == 0 || (official.MBID != "" && official.MBID == rel.MBID) {
		return rel
	}
	if len(rel.Tracks) == 0 {
		rel.Tracks = append([]domain.TrackManifest(nil), official.Tracks...)
		return rel
	}
	bySlot := make(map[string]domain.TrackManifest, len(official.Tracks))
	for _, ot := range official.Tracks {
		d := ot.DiscNumber
		if d <= 0 {
			d = 1
		}
		bySlot[fmt.Sprintf("%d:%d", d, ot.Position)] = ot
	}
	for i := range rel.Tracks {
		d := rel.Tracks[i].DiscNumber
		if d <= 0 {
			d = 1
		}
		ot, ok := bySlot[fmt.Sprintf("%d:%d", d, rel.Tracks[i].Position)]
		if !ok && len(official.Tracks) == len(rel.Tracks) {
			ot = official.Tracks[i]
			ok = true
		}
		if !ok {
			continue
		}
		if rel.Tracks[i].RecordingMBID == "" {
			rel.Tracks[i].RecordingMBID = ot.RecordingMBID
		}
		if rel.Tracks[i].DurationMS == 0 {
			rel.Tracks[i].DurationMS = ot.DurationMS
		}
		if rel.Tracks[i].ArtistCredit == "" {
			rel.Tracks[i].ArtistCredit = ot.ArtistCredit
		}
		mergeTrackAliases(&rel.Tracks[i], ot)
	}
	return rel
}

func (w *Worker) upsertMonitoredReleaseGroup(ctx context.Context, rg domain.ReleaseGroup) (bool, error) {
	return w.st.Artists().UpsertNewMonitoredReleaseGroup(ctx, rg)
}

func (w *Worker) persistResolvedRelease(ctx context.Context, rel domain.Release) error {
	return w.st.Artists().UpsertRelease(ctx, rel, rel.ReleaseGroupMBID)
}

func (w *Worker) loadOwnedRGAndTitles(ctx context.Context, artistName string) (map[string]bool, map[string]bool) {
	ownedRGs := make(map[string]bool)
	ownedTitles := make(map[string]bool)
	if !w.st.HasDB() {
		return ownedRGs, ownedTitles
	}
	if rgs, err := w.st.Tracks().ListDistinctOwnedReleaseGroupMBIDs(ctx); err == nil {
		ownedRGs = rgs
	}
	if titles, err := w.st.Tracks().ListOwnedAlbumTitlesByArtist(ctx, artistName); err == nil {
		ownedTitles = titles
	}
	return ownedRGs, ownedTitles
}

// IsSilenceTrack reports whether a MusicBrainz track title represents a silent or hidden gap track.
func IsSilenceTrack(title string) bool {
	low := strings.ToLower(strings.TrimSpace(title))
	return low == "" || low == "[silence]" || low == "(silence)" || low == "silence" || low == "[hidden track]"
}

func (w *Worker) isReleaseGroupCompleteInLibrary(ctx context.Context, rgMBID string) bool {
	if !w.st.HasDB() || !domain.IsValidMBID(rgMBID) {
		return true
	}
	paths, err := w.st.Tracks().ListPathsByReleaseGroupMBID(ctx, rgMBID)
	if err != nil {
		return true
	}
	if len(paths) == 0 {
		return false
	}
	if w.mb == nil {
		return true
	}
	rel, err := w.cachedResolveBestRelease(ctx, rgMBID, releaseGroupCacheTTL)
	if err != nil || len(rel.Tracks) == 0 {
		return true
	}
	expected := 0
	for _, tr := range rel.Tracks {
		if !IsSilenceTrack(tr.Title) {
			expected++
		}
	}
	if expected == 0 {
		return true
	}
	return len(paths) >= expected
}
