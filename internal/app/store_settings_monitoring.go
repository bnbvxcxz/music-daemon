package app

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

// SavePathRules implements SavePathRules.
func (b *StoreBackend) SavePathRules(ctx context.Context, rules tagger.PathRulesConfig, defaultRule domain.MonitoringRule) error {
	if err := tagger.ValidatePathRules(rules); err != nil {
		return err
	}
	b.mu.Lock()
	b.pathRules = rules
	b.defaultRule = defaultRule
	b.defaultRuleLoaded = true
	b.artistAssignments = make(map[string]domain.ArtistRuleAssignment)
	b.mu.Unlock()
	b.invalidateSettingsCache()
	if err := stateSet(ctx, b, store.StateKeyPathRules, rules); err != nil {
		return err
	}
	if err := stateSet(ctx, b, store.StateKeyDefaultRule, defaultRule); err != nil {
		return err
	}
	b.recordAudit(ctx, "settings_update", "path_rules", "updated path rules and default monitoring rule")
	log.Printf("settings updated: path_rules (actor=%s)", domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	if pruned, pErr := b.PruneDisallowedWanted(ctx); pErr != nil {
		log.Printf("WARN auto-prune disallowed wanted after SavePathRules: %v", pErr)
	} else if pruned > 0 {
		log.Printf("auto-pruned %d disallowed wanted item(s) after SavePathRules", pruned)
	}
	return nil
}

func (b *StoreBackend) countLegacyMonitoringRules(ctx context.Context) (customCount, scopeAllCount, albumEPCount int) {
	if b.st == nil || !b.st.HasDB() {
		return 0, 0, 0
	}
	assignments, err := b.st.Artists().ListArtistRuleAssignments(ctx)
	if err != nil {
		return 0, 0, 0
	}
	for _, a := range assignments {
		if strings.EqualFold(strings.TrimSpace(string(a.Mode)), string(domain.RuleModeCustom)) {
			customCount++
			if isAlbumEPOnlyRule(a.Rule) {
				albumEPCount++
			}
		}
		if strings.EqualFold(strings.TrimSpace(string(a.Rule.Scope)), string(domain.ScopeAll)) && !strings.EqualFold(strings.TrimSpace(string(a.Mode)), string(domain.RuleModeDefault)) {
			scopeAllCount++
		}
	}
	return customCount, scopeAllCount, albumEPCount
}

func isAlbumEPOnlyRule(r domain.MonitoringRule) bool {
	if len(r.SecondaryTypes) > 0 {
		return false
	}
	if len(r.PrimaryTypes) == 0 || len(r.PrimaryTypes) > 2 {
		return false
	}
	for _, pt := range r.PrimaryTypes {
		if !strings.EqualFold(strings.TrimSpace(pt), "Album") && !strings.EqualFold(strings.TrimSpace(pt), "EP") {
			return false
		}
	}
	return true
}

// ResetLegacyCustomArtistsToDefault switches legacy custom (or scope="all") artist rules to Default mode.
func (b *StoreBackend) ResetLegacyCustomArtistsToDefault(ctx context.Context, albumEPOnly bool) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, nil
	}
	assignments, err := b.st.Artists().ListArtistRuleAssignments(ctx)
	if err != nil {
		return 0, err
	}
	var targets []string
	for mbid, a := range assignments {
		isCustom := strings.EqualFold(strings.TrimSpace(string(a.Mode)), string(domain.RuleModeCustom))
		isScopeAll := strings.EqualFold(strings.TrimSpace(string(a.Rule.Scope)), string(domain.ScopeAll)) && !strings.EqualFold(strings.TrimSpace(string(a.Mode)), string(domain.RuleModeDefault))
		if albumEPOnly {
			if !isCustom || !isAlbumEPOnlyRule(a.Rule) {
				continue
			}
		} else if !isCustom && !isScopeAll {
			continue
		}
		targets = append(targets, domain.NormalizeMBID(mbid))
	}
	if len(targets) == 0 {
		return 0, nil
	}
	defaultAssignment := domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}
	effRule, _, _, _ := resolveFromAssignment(defaultAssignment, b.getDefaultRule(ctx))
	monitored := !strings.EqualFold(string(effRule.Scope), string(domain.ScopeNone)) && !strings.EqualFold(string(effRule.Scope), string(domain.ScopeUnmonitored))

	if err := b.st.InTx(ctx, "reset legacy artist rules", func(tx *store.Store) error {
		for _, norm := range targets {
			if err := tx.Artists().UpsertArtistRuleAssignment(ctx, norm, defaultAssignment); err != nil {
				return err
			}
			if err := tx.Artists().SetArtistMonitored(ctx, norm, monitored); err != nil {
				return err
			}
			if !monitored {
				if err := tx.Artists().CancelUnstartedForArtist(ctx, norm); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}

	b.mu.Lock()
	for _, norm := range targets {
		b.artistAssignments[norm] = defaultAssignment
	}
	b.mu.Unlock()
	b.invalidateSettingsCache()
	return len(targets), nil
}

// PreviewOrganize implements PreviewOrganize.
func (b *StoreBackend) PreviewOrganize(ctx context.Context) (tagger.OrganizePlan, error) {
	if b.guard == nil || b.tagBackend == nil {
		return tagger.OrganizePlan{}, nil
	}
	b.mu.RLock()
	rules := b.pathRules
	b.mu.RUnlock()
	if err := tagger.ValidatePathRules(rules); err != nil {
		return tagger.OrganizePlan{}, err
	}
	wRoots, _ := b.guard.Roots()
	return tagger.PlanOrganize(ctx, wRoots, rules, b.tagBackend, b.guard, matcher.IsAudioFile)
}

// TriggerOrganizeAsync enqueues a manual library_organize job with actor context preserved.
func (b *StoreBackend) TriggerOrganizeAsync(ctx context.Context) error {
	if b.queue == nil {
		return fmt.Errorf("job queue is not configured")
	}
	actor := domain.ActorFromContext(ctx)
	payload := worker.LibraryOrganizePayload{
		Source: "manual",
		Actor:  actor,
	}
	if _, err := b.queue.EnqueueIdempotent(ctx, worker.JobKindLibraryOrganize, payload, "source", "manual", time.Now().UTC()); err != nil {
		return fmt.Errorf("enqueue library organize: %w", err)
	}
	log.Printf("library organize enqueued (actor=%s)", domain.FirstNonEmpty(actor, "system"))
	return nil
}

// RunOrganizeJob executes ExecuteOrganize and updates organize status metadata for worker jobs.
func (b *StoreBackend) RunOrganizeJob(ctx context.Context, actor string) (int, error) {
	b.diag.mu.Lock()
	b.diag.organizeRunning = true
	b.diag.lastOrganizeErr = ""
	b.diag.mu.Unlock()
	defer func() {
		b.diag.mu.Lock()
		b.diag.organizeRunning = false
		b.diag.mu.Unlock()
	}()
	runCtx := ctx
	if actor != "" {
		runCtx = domain.WithActor(runCtx, actor)
	}
	moved, err := b.ExecuteOrganize(runCtx)
	b.diag.mu.Lock()
	b.diag.lastOrganizeAt = time.Now().UTC()
	if err != nil {
		b.diag.lastOrganizeErr = err.Error()
		b.diag.mu.Unlock()
		return 0, err
	}
	b.diag.lastOrganizeMoved = moved
	b.diag.mu.Unlock()
	b.InvalidateCatalogCaches()
	return moved, nil
}

// OrganizeStatus returns the current or most recent background library organization status.
func (b *StoreBackend) OrganizeStatus() (running bool, lastMoved int, lastErr string, lastAt time.Time) {
	b.diag.mu.RLock()
	defer b.diag.mu.RUnlock()
	return b.diag.organizeRunning, b.diag.lastOrganizeMoved, b.diag.lastOrganizeErr, b.diag.lastOrganizeAt
}

func (b *StoreBackend) recordOrganizeMove(ctx context.Context, act tagger.OrganizeAction) (bool, error) {
	if _, srcErr := os.Stat(act.Src); !os.IsNotExist(srcErr) {
		return false, nil //nolint:nilerr // source still exists or stat failed for another reason; skip recording move
	}
	if _, dstErr := os.Stat(act.Dst); dstErr != nil {
		return false, nil //nolint:nilerr // destination missing; move did not land
	}
	hash, _ := worker.FileSHA256(act.Dst)
	if txErr := b.st.InTx(ctx, "organize_move tx", func(txSt *store.Store) error {
		if uErr := txSt.Tracks().UpdateTrackPathByOldPath(ctx, act.Src, act.Dst); uErr != nil {
			return uErr
		}
		if uErr := txSt.Tracks().UpdateTrackMetaPath(ctx, act.Src, act.Dst); uErr != nil {
			return uErr
		}
		_, aErr := b.audit.RecordWithStore(ctx, txSt, "organize_move", act.Dst, "moved from "+act.Src, worker.UndoKindMoveBack, worker.MoveBackPayload{
			CurrentPath:    act.Dst,
			OriginalPath:   act.Src,
			ExpectedSHA256: hash,
		})
		return aErr
	}); txErr != nil {
		return false, txErr
	}
	return true, nil
}

// ExecuteOrganize implements ExecuteOrganize.
func (b *StoreBackend) ExecuteOrganize(ctx context.Context) (int, error) {
	b.organizeMu.Lock()
	defer b.organizeMu.Unlock()

	plan, err := b.PreviewOrganize(ctx)
	if err != nil {
		return 0, err
	}
	preExistingDst := make(map[string]bool, len(plan.Actions))
	for _, act := range plan.Actions {
		if act.Status == "move" && act.Src != act.Dst {
			if _, statErr := os.Stat(act.Dst); statErr == nil {
				preExistingDst[act.Dst] = true
			}
		}
	}
	moved, err := tagger.ExecuteOrganize(ctx, plan, b.guard)
	if moved > 0 {
		if b.st != nil && b.st.HasDB() {
			b.recordOrganizeMoves(ctx, plan.Actions, moved, preExistingDst)
		}
		b.triggerSubsonicScan(ctx)
	}
	if err != nil {
		return moved, err
	}
	return moved, nil
}

func (b *StoreBackend) recordOrganizeMoves(ctx context.Context, actions []tagger.OrganizeAction, moved int, preExistingDst map[string]bool) {
	recorded := 0
	for _, act := range actions {
		if act.Status != "move" || act.Src == act.Dst || preExistingDst[act.Dst] {
			continue
		}
		if recorded >= moved {
			break
		}
		didRecord, recErr := b.recordOrganizeMove(ctx, act)
		if recErr != nil {
			log.Printf("WARN record organize move %s -> %s: %v", act.Src, act.Dst, recErr)
			return
		}
		if didRecord {
			recorded++
		}
	}
	if recorded > 0 {
		if rErr := b.st.Tracks().RefreshLibrarySummaries(ctx); rErr != nil {
			log.Printf("WARN organize summary refresh: %v", rErr)
		}
	}
}

func (b *StoreBackend) loadUpgradePolicy(ctx context.Context) UpgradePolicy {
	return b.loadUpgradePolicyWithStates(ctx, nil)
}

func (b *StoreBackend) loadUpgradePolicyWithStates(ctx context.Context, preloaded map[string]string) UpgradePolicy {
	pol := DefaultUpgradePolicy()
	if saved, ok, _ := stateGet[UpgradePolicy](ctx, b, preloaded, store.StateKeyUpgradePolicy); ok {
		pol = saved
	}
	if pol.MaxPerRun <= 0 {
		pol.MaxPerRun = 5
	}
	if pol.CooldownHours <= 0 {
		pol.CooldownHours = 72
	}
	return pol
}

// SaveUpgradePolicy implements SaveUpgradePolicy.
func (b *StoreBackend) SaveUpgradePolicy(ctx context.Context, policy UpgradePolicy) error {
	if policy.MaxPerRun <= 0 {
		policy.MaxPerRun = 5
	}
	if policy.CooldownHours <= 0 {
		policy.CooldownHours = 72
	}
	b.invalidateSettingsCache()
	if err := stateSet(ctx, b, store.StateKeyUpgradePolicy, policy); err != nil {
		return err
	}
	b.recordAudit(ctx, "settings_update", "upgrade_policy", fmt.Sprintf("enabled=%t max_per_run=%d", policy.Enabled, policy.MaxPerRun))
	log.Printf("settings updated: upgrade_policy enabled=%t max_per_run=%d (actor=%s)", policy.Enabled, policy.MaxPerRun, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

const upgradeTrackCooldown = 7 * 24 * time.Hour

// QueueQualityUpgrades queues eligible quality upgrades up to the configured per-run policy cap.
func (b *StoreBackend) QueueQualityUpgrades(ctx context.Context) (int, error) {
	pol := b.loadUpgradePolicy(ctx)
	return b.queueQualityUpgrades(ctx, max(pol.MaxPerRun, 1))
}

// QueueAllQualityUpgrades queues all eligible quality upgrades without a per-run cap.
func (b *StoreBackend) QueueAllQualityUpgrades(ctx context.Context) (int, error) {
	return b.queueQualityUpgrades(ctx, 0)
}

func (b *StoreBackend) queueQualityUpgrades(ctx context.Context, maxRun int) (int, error) {
	if b.st == nil || !b.st.HasDB() || b.queue == nil {
		return 0, nil
	}
	if b.health != nil {
		if sl := b.health.Slskd(); sl.Configured && sl.NotSharing {
			log.Printf("upgrade queue pass skipped: slskd reports 0 shared files (anti-leech guard)")
			return 0, nil
		}
	}
	pol := b.loadUpgradePolicy(ctx)
	cooldown := max(pol.CooldownHours, 1)

	b.mu.RLock()
	defProf := QualityProfileForRule(b.defaultRule)
	b.mu.RUnlock()
	tracks, err := b.loadUpgradeCandidateTracks(ctx, pol, defProf)
	if err != nil {
		return 0, err
	}
	monitoredReleases := b.loadMonitoredReleaseSet(ctx)
	activeWanted := b.loadActiveWantedMBIDSet(ctx)
	okTitleArtist := buildCutoffSatisfiedTrackSet(tracks)

	queued := 0
	seenRel := make(map[string]bool)
	for _, tr := range tracks {
		if maxRun > 0 && queued >= maxRun {
			break
		}
		if !tr.NeedsUpgrade {
			continue
		}
		relNorm := domain.NormalizeMBID(tr.ReleaseMBID)
		if relNorm == "" || activeWanted[relNorm] || !monitoredReleases[relNorm] {
			continue
		}
		if b.ShouldSkipUpgradeTrack(ctx, tr, pol, defProf, seenRel, okTitleArtist) {
			continue
		}
		seenRel[tr.ReleaseMBID] = true
		wantTitle := domain.FirstNonEmpty(tr.AlbumTitle, tr.Title)
		if _, err := b.AddWanted(ctx, domain.WantedKindRelease, tr.ReleaseMBID, tr.ArtistCredit, wantTitle); err == nil {
			b.recordUpgradeAttempt(ctx, tr.ReleaseMBID, tracks)
			queued++
		}
	}
	if maxRun > 0 {
		log.Printf("upgrade queue pass: queued %d release(s) (cap %d, min_age=%dd, cooldown=%dh)", queued, maxRun, pol.MinAgeDays, cooldown)
	} else {
		log.Printf("upgrade queue pass: queued %d release(s) (uncapped, min_age=%dd, cooldown=%dh)", queued, pol.MinAgeDays, cooldown)
	}
	return queued, nil
}

// EnqueueMetadataMatch queues an idempotent background metadata_match job.
func (b *StoreBackend) EnqueueMetadataMatch(ctx context.Context) (int64, error) {
	if b.st == nil || !b.st.HasDB() || b.queue == nil {
		return 0, nil
	}
	return b.queue.EnqueueIdempotent(ctx, worker.JobKindMetadataMatch, worker.MetadataMatchPayload{
		Limit:  12,
		Source: "manual",
	}, "source", "manual", time.Now().UTC())
}

// ResetMetadataMatchCooldowns clears per-album metadata_match retry backoff timers without touching ignore_mb_matching.
func (b *StoreBackend) ResetMetadataMatchCooldowns(ctx context.Context) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, nil
	}
	cooldowns := make(map[string]worker.MetadataMatchCooldownEntry)
	if _, err := b.st.State().GetJSON(ctx, worker.MetadataMatchCooldownsStateKey, &cooldowns); err != nil {
		return 0, err
	}
	cleared := len(cooldowns)
	if cleared == 0 {
		return 0, nil
	}
	if err := b.st.State().SetJSON(ctx, worker.MetadataMatchCooldownsStateKey, map[string]worker.MetadataMatchCooldownEntry{}); err != nil {
		return 0, err
	}
	return cleared, nil
}

// ResetMetadataMatchAlbumCooldown clears a single album's metadata_match cooldown timer.
func (b *StoreBackend) ResetMetadataMatchAlbumCooldown(ctx context.Context, albumKey string) (bool, error) {
	if b.st == nil || !b.st.HasDB() || strings.TrimSpace(albumKey) == "" {
		return false, nil
	}
	cooldowns := make(map[string]worker.MetadataMatchCooldownEntry)
	if _, err := b.st.State().GetJSON(ctx, worker.MetadataMatchCooldownsStateKey, &cooldowns); err != nil {
		return false, err
	}
	if _, exists := cooldowns[albumKey]; !exists {
		return false, nil
	}
	delete(cooldowns, albumKey)
	if err := b.st.State().SetJSON(ctx, worker.MetadataMatchCooldownsStateKey, cooldowns); err != nil {
		return false, err
	}
	return true, nil
}

func (b *StoreBackend) loadUpgradeCandidateTracks(ctx context.Context, pol UpgradePolicy, defProf judge.QualityProfile) ([]TrackRow, error) {
	excludeLossless := MeetsQualityCutoff(judge.TierFLACStandard, defProf) && MeetsQualityCutoff(judge.TierOtherLossless, defProf)
	dbRows, err := b.st.Tracks().ListTracksCandidateCutoff(ctx, "", excludeLossless)
	if err != nil {
		return nil, err
	}
	var minAgeCutoff time.Time
	if pol.MinAgeDays > 0 {
		minAgeCutoff = time.Now().UTC().AddDate(0, 0, -pol.MinAgeDays)
	}
	tracks := make([]TrackRow, 0, len(dbRows))
	for _, r := range dbRows {
		if !minAgeCutoff.IsZero() && !r.CreatedAt.IsZero() && r.CreatedAt.After(minAgeCutoff) {
			continue
		}
		tracks = append(tracks, mapStoreTrackToWebTrackRow(r, defProf))
	}
	return tracks, nil
}

func (b *StoreBackend) loadActiveWantedMBIDSet(ctx context.Context) map[string]bool {
	activeWanted := make(map[string]bool)
	wanted, err := b.ListWanted(ctx, "")
	if err != nil {
		return activeWanted
	}
	for _, w := range wanted {
		if w.Status == domain.WantedStatusPending || w.Status == domain.WantedStatusSearching || w.Status == domain.WantedStatusDownloading {
			if mbid := domain.NormalizeMBID(w.ActiveMBID()); mbid != "" {
				activeWanted[mbid] = true
			}
		}
	}
	return activeWanted
}

func (b *StoreBackend) recordUpgradeAttempt(ctx context.Context, releaseMBID string, tracks []TrackRow) {
	now := time.Now().UTC()
	_ = stateSet(ctx, b, "upgrade_attempt:"+releaseMBID, now)
	for _, relTr := range tracks {
		if !relTr.NeedsUpgrade || !strings.EqualFold(relTr.ReleaseMBID, releaseMBID) {
			continue
		}
		if relTr.ID > 0 {
			_ = stateSet(ctx, b, "upgrade_attempt_track:"+strconv.FormatInt(relTr.ID, 10), now)
		}
		if domain.IsValidMBID(relTr.RecordingMBID) {
			_ = stateSet(ctx, b, "upgrade_attempt_rec:"+domain.NormalizeMBID(relTr.RecordingMBID), now)
		}
	}
}

func (b *StoreBackend) loadMonitoredReleaseSet(ctx context.Context) map[string]bool {
	out := make(map[string]bool)
	if b.st == nil || !b.st.HasDB() {
		return out
	}
	rgs, err := b.st.Artists().ListMonitoredReleaseGroupsWithCounts(ctx)
	if err != nil || len(rgs) == 0 {
		return out
	}
	monitoredRGs := make(map[string]bool, len(rgs))
	for _, rg := range rgs {
		monitoredRGs[domain.NormalizeMBID(rg.ReleaseGroupMBID)] = true
	}
	relToRG, err := b.st.Artists().ListReleaseToRGMap(ctx)
	if err != nil {
		return out
	}
	for relMBID, rgMBID := range relToRG {
		if monitoredRGs[domain.NormalizeMBID(rgMBID)] {
			out[domain.NormalizeMBID(relMBID)] = true
		}
	}
	return out
}

func buildCutoffSatisfiedTrackSet(tracks []TrackRow) map[string]bool {
	out := make(map[string]bool)
	for _, tr := range tracks {
		if tr.NeedsUpgrade && !tr.IgnoreCutoff {
			continue
		}
		if tr.Path != "" {
			if _, err := os.Stat(tr.Path); err != nil {
				continue
			}
		}
		k := matcher.IdentityKey(tr.ArtistCredit, tr.Title)
		if k != "|" {
			out[k] = true
		}
	}
	return out
}

// ShouldSkipUpgradeTrack reports whether an existing track should be skipped during upgrade evaluation.
func (b *StoreBackend) ShouldSkipUpgradeTrack(ctx context.Context, tr TrackRow, pol UpgradePolicy, prof judge.QualityProfile, seenRel map[string]bool, okTitleArtist map[string]bool) bool {
	if pol.SkipReadOnly && tr.ReadOnly {
		return true
	}
	if tr.ReleaseMBID == "" || seenRel[tr.ReleaseMBID] {
		return true
	}
	if pol.RequireReleaseMBID && !domain.IsValidMBID(tr.ReleaseMBID) {
		return true
	}
	if tr.IgnoreCutoff {
		return true
	}
	if tr.RecordingMBID == "" && isLosslessExt(tr.Path) && strings.Contains(strings.ToLower(tr.QualityLabel), "unverified") {
		return true
	}
	if okTitleArtist[matcher.IdentityKey(tr.ArtistCredit, tr.Title)] {
		return true
	}
	if b.hasExistingRecordingMeetingCutoff(ctx, tr.RecordingMBID, tr.Path, prof) {
		return true
	}
	if active, _ := b.st.Wanted().HasActiveWantedForRelease(ctx, tr.ReleaseMBID); active {
		return true
	}
	if tr.RecordingMBID != "" {
		if active, _ := b.st.Wanted().HasNonFailedWantedForRecording(ctx, tr.RecordingMBID, tr.ArtistCredit, tr.Title); active {
			return true
		}
	}
	if pol.MinAgeDays > 0 {
		if row, ok, err := b.st.Tracks().GetTrackByID(ctx, tr.ID); err == nil && ok {
			if time.Since(row.CreatedAt) < time.Duration(pol.MinAgeDays)*24*time.Hour {
				return true
			}
		}
	}
	return b.isUpgradeCooldownActive(ctx, tr, pol)
}

func (b *StoreBackend) isUpgradeCooldownActive(ctx context.Context, tr TrackRow, pol UpgradePolicy) bool {
	var lastAttempt time.Time
	cooldown := max(pol.CooldownHours, 1)
	if ok, _ := b.getStateJSON(ctx, "upgrade_attempt:"+tr.ReleaseMBID, &lastAttempt); ok {
		if time.Since(lastAttempt) < time.Duration(cooldown)*time.Hour {
			return true
		}
	}
	if tr.ID > 0 {
		var trackAttempt time.Time
		if ok, _ := b.getStateJSON(ctx, "upgrade_attempt_track:"+strconv.FormatInt(tr.ID, 10), &trackAttempt); ok {
			if time.Since(trackAttempt) < upgradeTrackCooldown {
				return true
			}
		}
	}
	if domain.IsValidMBID(tr.RecordingMBID) {
		var recAttempt time.Time
		if ok, _ := b.getStateJSON(ctx, "upgrade_attempt_rec:"+domain.NormalizeMBID(tr.RecordingMBID), &recAttempt); ok {
			if time.Since(recAttempt) < upgradeTrackCooldown {
				return true
			}
		}
	}
	return false
}

func (b *StoreBackend) hasExistingRecordingMeetingCutoff(ctx context.Context, recordingMBID, currentPath string, prof judge.QualityProfile) bool {
	if !domain.IsValidMBID(recordingMBID) {
		return false
	}
	qRows, err := b.st.Tracks().ListTrackQualityByRecording(ctx, recordingMBID)
	if err != nil {
		return false
	}
	for _, qr := range qRows {
		if qr.Path == "" {
			continue
		}
		if _, err := os.Stat(qr.Path); err != nil {
			continue
		}
		if qr.IgnoreCutoff {
			return true
		}
		tier := judge.ClassifyAdvertisedQuality(qr.Path, qr.BitrateKbps, qr.BitDepth, qr.SampleRate)
		if qr.Path != currentPath && MeetsQualityCutoff(tier, prof) {
			return true
		}
	}
	return false
}
