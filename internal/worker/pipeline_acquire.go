package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func (w *Worker) handleReleaseAcquire(ctx context.Context, p ReleaseAcquirePayload) error {
	if w.active != nil && w.active.IsCanceled(p.WantedID, 0) {
		return context.Canceled
	}
	if ok, reason := w.acquisitionRootsWritable(); !ok {
		return fmt.Errorf("%w: %s", ErrRootsNotWritable, reason)
	}
	musicRoot, stagingRoot, _ := w.dirs()
	if err := w.checkAcquisitionDiskSpace(stagingRoot, musicRoot); err != nil {
		return err
	}
	slskdCli, _, _ := w.liveClients()
	if slskdCli == nil {
		return ErrNoDownloaderConfigured
	}
	if w.mb == nil || w.tagger == nil {
		return fmt.Errorf("release_acquire dependencies not configured")
	}
	if err := w.slskdUnavailableForAcquire(); err != nil {
		return err
	}
	profile := w.liveQualityProfile(ctx)
	domain.Debugf("acquire: start wanted=%d release_mbid=%s rg_mbid=%s artist=%q title=%q force_replace=%t", p.WantedID, p.ReleaseMBID, p.ReleaseGroupMBID, p.ArtistName, p.Title, p.ForceReplace)

	if w.shouldSkipDisallowedAutoAcquire(ctx, p, domain.Release{}) {
		return nil
	}

	rel, officialTitle, err := w.resolveReleaseForAcquire(ctx, p)
	if err != nil {
		if _, deferMB := musicBrainzBreakerDeferUntil(err, time.Now().UTC()); deferMB || isTransientSlskdErr(err) {
			return err
		}
		w.markWantedFailed(ctx, p.WantedID, "", err)
		return err
	}

	if w.shouldSkipDisallowedAutoAcquire(ctx, p, rel) {
		return nil
	}

	prefs := w.liveReleasePrefs(ctx)
	hyg := w.loadHygieneConfig(ctx)
	if !p.ForceReplace {
		reusedPaths, partialMap, allReused := w.reuseExistingReleaseTracks(ctx, rel, profile, prefs, hyg)
		if allReused {
			domain.Debugf("acquire: reused %d existing track(s) for release=%s", len(reusedPaths), rel.MBID)
			w.postProcessRelease(ctx, rel, reusedPaths, hyg)
			return w.finalizeImported(ctx, p.WantedID, "", reusedPaths)
		}
		p.ReusedTracksByRec = partialMap
	}

	failedPeers := w.loadFailedPeers(ctx, p.WantedID)
	searchCache := make(map[string]slskd.Search)

	importedPaths, matchedAny, lastPeer, lastErr := w.tryAcquireRelease(ctx, p, rel, officialTitle, slskdCli, profile, &failedPeers, searchCache, hyg)
	if len(importedPaths) > 0 {
		if ctx.Err() != nil || (w.active != nil && w.active.IsCanceled(p.WantedID, 0)) {
			return context.Canceled
		}
		w.postProcessRelease(ctx, rel, importedPaths, hyg)
		return w.finalizeImported(ctx, p.WantedID, "", importedPaths)
	}

	if matchedAny || !domain.IsValidMBID(rel.ReleaseGroupMBID) {
		return w.finishReleaseAcquireFailure(ctx, p, rel, matchedAny, lastPeer, lastErr)
	}
	altRel, altPaths, altMatched, altPeer, altErr := w.tryFallbackEditions(ctx, p, rel, officialTitle, slskdCli, profile, &failedPeers, searchCache, hyg)
	if altMatched {
		matchedAny = true
	}
	if altPeer != "" {
		lastPeer = altPeer
	}
	if altErr != nil {
		lastErr = altErr
	}
	if len(altPaths) > 0 {
		if ctx.Err() != nil || (w.active != nil && w.active.IsCanceled(p.WantedID, 0)) {
			return context.Canceled
		}
		w.persistFallbackRelease(ctx, p.WantedID, altRel)
		w.postProcessRelease(ctx, altRel, altPaths, hyg)
		return w.finalizeImported(ctx, p.WantedID, "", altPaths)
	}
	return w.finishReleaseAcquireFailure(ctx, p, rel, matchedAny, lastPeer, lastErr)
}

// ErrNoMatchingRelease indicates no matching release was found on slskd for the requested album.
var ErrNoMatchingRelease = errors.New("no matching release found on slskd")

// ErrMissingReleaseMBID indicates a release_acquire payload lacks both release and release-group MBIDs and fallback tracks.
var ErrMissingReleaseMBID = errors.New("release_mbid or release_group_mbid required")

func (w *Worker) finishReleaseAcquireFailure(ctx context.Context, p ReleaseAcquirePayload, rel domain.Release, matchedAny bool, lastPeer string, lastErr error) error {
	if !matchedAny && lastErr == nil {
		lastErr = fmt.Errorf("%w for %s - %s", ErrNoMatchingRelease, rel.ArtistCredit, rel.Title)
	} else if lastErr == nil {
		lastErr = fmt.Errorf("all matched peers failed for %s - %s", rel.ArtistCredit, rel.Title)
	}
	if isTransientSlskdErr(lastErr) {
		return lastErr
	}
	w.markWantedFailed(ctx, p.WantedID, lastPeer, lastErr)
	return lastErr
}

func (w *Worker) resolveReleaseForAcquire(ctx context.Context, p ReleaseAcquirePayload) (domain.Release, string, error) {
	var rel domain.Release
	var err error
	switch {
	case domain.IsValidMBID(p.ReleaseMBID):
		rel, err = w.cachedGetRelease(ctx, p.ReleaseMBID, releaseCacheTTL)
		mergedOrMissing := (err != nil && isMBNotFoundErr(err)) || (err == nil && (len(rel.Tracks) == 0 || (rel.MBID != "" && domain.NormalizeMBID(rel.MBID) != domain.NormalizeMBID(p.ReleaseMBID))))
		if mergedOrMissing {
			targetRG := domain.FirstNonEmpty(rel.ReleaseGroupMBID, p.ReleaseGroupMBID)
			if !domain.IsValidMBID(targetRG) {
				targetRG = p.ReleaseMBID
			}
			if rgRel, rgErr := w.mb.ResolveBestRelease(ctx, targetRG); rgErr == nil && len(rgRel.Tracks) > 0 {
				rel, err = rgRel, nil
				w.persistFallbackRelease(ctx, p.WantedID, rel)
			}
		}
	case domain.IsValidMBID(p.ReleaseGroupMBID):
		rel, err = w.mb.ResolveBestRelease(ctx, p.ReleaseGroupMBID)
	case len(p.FallbackTracks) > 0 && strings.TrimSpace(p.Title) != "":
		rel = domain.Release{
			ArtistCredit: domain.FirstNonEmpty(p.ArtistName, "Unknown Artist"),
			Title:        p.Title,
			Tracks:       p.FallbackTracks,
		}
	default:
		return domain.Release{}, "", ErrMissingReleaseMBID
	}
	if err != nil {
		return domain.Release{}, "", err
	}
	if rel.ReleaseGroupMBID == "" && domain.IsValidMBID(p.ReleaseGroupMBID) {
		rel.ReleaseGroupMBID = domain.NormalizeMBID(p.ReleaseGroupMBID)
	}

	var officialTitle string
	if NeedsCanonicalTracklist(rel) {
		if officialRel, oErr := w.mb.ResolveBestRelease(ctx, rel.ReleaseGroupMBID); oErr == nil && len(officialRel.Tracks) > 0 {
			officialTitle = officialRel.Title
			rel = MergeCanonicalTracklist(rel, officialRel)
		}
	}

	if w.st.HasDB() {
		if err := w.persistResolvedRelease(ctx, rel); err != nil {
			return domain.Release{}, "", err
		}
		if p.WantedID > 0 {
			_ = w.st.Wanted().UpdateWantedReleaseMBID(ctx, p.WantedID, rel.MBID)
			_ = w.st.Wanted().UpdateWantedStatus(ctx, p.WantedID, domain.WantedStatusSearching, "")
		}
	}
	domain.Debugf("acquire: resolved release=%s rg=%s title=%q tracks=%d official_title=%q", rel.MBID, rel.ReleaseGroupMBID, rel.Title, len(rel.Tracks), officialTitle)
	return rel, officialTitle, nil
}

func isMBNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *mb.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return true
	}
	if strings.Contains(err.Error(), "status=404") || strings.Contains(err.Error(), "status 404") || strings.Contains(err.Error(), "http 404") {
		return true
	}
	return false
}

func (w *Worker) liveReleasePrefs(ctx context.Context) ReleasePreferences {
	if !w.st.HasDB() {
		return ReleasePreferences{}
	}
	var prefs ReleasePreferences
	_, _ = w.st.State().GetJSON(ctx, store.StateKeyReleasePrefs, &prefs)
	return prefs
}

func (w *Worker) postProcessRelease(ctx context.Context, rel domain.Release, importedPaths []string, hyg HygieneConfig) {
	w.applyReleaseCoverArt(ctx, rel, importedPaths, hyg)
}

func (w *Worker) finalizeImported(ctx context.Context, wantedID int64, stagedPath string, importedPaths []string) error {
	domain.Debugf("acquire: finalized wanted=%d imported=%d", wantedID, len(importedPaths))
	var stateErrs []error
	if err := w.indexImportedTracks(ctx, importedPaths); err != nil {
		log.Printf("ERROR acquire: index imported tracks failed (wanted=%d): %v", wantedID, err)
		stateErrs = append(stateErrs, err)
	}
	wasImported := false
	if w.st.HasDB() && wantedID > 0 && len(stateErrs) == 0 {
		if prev, ok, gErr := w.st.Wanted().GetWanted(ctx, wantedID); gErr == nil && ok && prev.Status == string(domain.WantedStatusImported) {
			wasImported = true
		}
		if err := w.st.Wanted().UpdateWantedStaged(ctx, wantedID, stagedPath); err != nil {
			log.Printf("ERROR acquire: update wanted staged failed (wanted=%d path=%q): %v", wantedID, stagedPath, err)
			stateErrs = append(stateErrs, fmt.Errorf("update wanted staged: %w", err))
		}
		if err := w.st.Wanted().UpdateWantedStatus(ctx, wantedID, domain.WantedStatusImported, ""); err != nil {
			log.Printf("ERROR acquire: update wanted status imported failed (wanted=%d): %v", wantedID, err)
			stateErrs = append(stateErrs, fmt.Errorf("update wanted status imported: %w", err))
		}
	}
	if len(stateErrs) == 0 {
		w.dispatchImportedSideEffects(ctx, wantedID, importedPaths, wasImported)
	}
	return errors.Join(stateErrs...)
}

func (w *Worker) dispatchImportedSideEffects(ctx context.Context, wantedID int64, importedPaths []string, wasImported bool) {
	_, _, sub := w.liveClients()
	if sub != nil {
		sub.TriggerScan()
	}
	w.mu.RLock()
	sched := w.scheduler
	w.mu.RUnlock()
	if sched != nil && !wasImported {
		if err := sched.FireWebhook(ctx, "imported", map[string]any{"wanted_id": wantedID, "paths": importedPaths}); err != nil {
			log.Printf("WARN acquire: fire imported webhook failed (wanted=%d): %v", wantedID, err)
		}
	}
	if len(importedPaths) == 0 || w.queue == nil {
		return
	}
	var err error
	if wantedID > 0 {
		_, err = w.queue.EnqueueIdempotent(ctx, JobKindLyricsBackfill, LyricsBackfillPayload{Paths: importedPaths}, "wanted_id", strconv.FormatInt(wantedID, 10), time.Now().UTC())
	} else {
		_, err = w.queue.Enqueue(ctx, JobKindLyricsBackfill, LyricsBackfillPayload{Paths: importedPaths}, time.Now().UTC())
	}
	if err != nil {
		log.Printf("WARN acquire: enqueue lyrics backfill failed (wanted=%d): %v", wantedID, err)
	}
}

func (w *Worker) indexImportedTracks(ctx context.Context, importedPaths []string) error {
	if len(importedPaths) == 0 || !w.st.HasDB() || w.tagger == nil {
		return nil
	}
	indexed := make([]scanner.ScannedTrack, 0, len(importedPaths))
	for _, p := range importedPaths {
		tags, err := w.tagger.ReadTags(ctx, p)
		if err != nil {
			continue
		}
		ro := false
		if w.guard != nil {
			ro, _ = w.guard.IsReadOnlyPath(p)
		}
		yr := tags.Year
		if yr == 0 && len(tags.Date) >= 4 {
			_, _ = fmt.Sscanf(tags.Date[:4], "%d", &yr)
		}
		indexed = append(indexed, scanner.ScannedTrack{
			Path:             p,
			Filename:         filepath.Base(p),
			ReleaseMBID:      domain.NormalizeMBID(tags.ReleaseMBID),
			RecordingMBID:    domain.NormalizeMBID(tags.RecordingMBID),
			ReleaseGroupMBID: domain.NormalizeMBID(tags.ReleaseGroupMBID),
			ReleaseTrackMBID: domain.NormalizeMBID(tags.ReleaseTrackMBID),
			ArtistCredit:     tags.Artist,
			AlbumArtist:      tags.AlbumArtist,
			AlbumTitle:       tags.Album,
			TrackTitle:       tags.Title,
			DiscNumber:       tags.DiscNumber,
			TrackNumber:      tags.TrackNumber,
			DurationMS:       tags.DurationMS,
			ReadOnly:         ro,
			Tier:             judge.ClassifyAdvertisedQuality(p, tags.BitrateKbps, tags.BitDepth, tags.SampleRate),
			BitrateKbps:      tags.BitrateKbps,
			BitDepth:         tags.BitDepth,
			SampleRate:       tags.SampleRate,
			Genres:           tags.Genres,
			Year:             yr,
		})
	}
	if len(indexed) == 0 {
		return nil
	}
	if err := scanner.PersistTracks(ctx, w.st, indexed); err != nil {
		return fmt.Errorf("persist imported tracks: %w", err)
	}
	if metaErr := scanner.PersistTrackMeta(ctx, w.st, indexed); metaErr != nil {
		log.Printf("WARN persist imported track meta: %v", metaErr)
	}
	if refErr := w.st.Tracks().RefreshLibrarySummaries(ctx); refErr != nil {
		log.Printf("WARN refresh library summaries: %v", refErr)
	}
	return nil
}

func (w *Worker) loadFailedPeers(ctx context.Context, wantedID int64) []string {
	if !w.st.HasDB() || wantedID <= 0 {
		return nil
	}
	peers, _ := w.st.Wanted().ListWantedFailedPeers(ctx, wantedID)
	return peers
}

func (w *Worker) blacklistPeerWanted(ctx context.Context, wantedID int64, peer string, err error) string {
	if !w.st.HasDB() || strings.TrimSpace(peer) == "" {
		return ""
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if wantedID > 0 {
		_ = w.st.Wanted().AppendWantedFailedPeer(ctx, wantedID, peer)
		if msg != "" {
			_ = w.st.Wanted().UpdateWantedStatus(ctx, wantedID, "", msg)
		}
	}
	return msg
}

func (w *Worker) blacklistPeer(ctx context.Context, wantedID int64, peer string, err error) {
	if !w.st.HasDB() || strings.TrimSpace(peer) == "" {
		return
	}
	msg := w.blacklistPeerWanted(ctx, wantedID, peer, err)
	w.RecordPeerOutcome(ctx, peer, false, false, msg)
}

func (w *Worker) markWantedFailed(ctx context.Context, wantedID int64, peer string, err error) {
	log.Printf("ERROR wanted #%d failed (peer=%s): %v", wantedID, peer, err)
	if !w.st.HasDB() || wantedID <= 0 {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if strings.TrimSpace(peer) != "" {
		w.blacklistPeer(ctx, wantedID, peer, err)
	}
	_ = w.st.Wanted().UpdateWantedStatus(ctx, wantedID, domain.WantedStatusFailed, msg)
}

// SweepOrphanedStaging implements SweepOrphanedStaging.
func (w *Worker) SweepOrphanedStaging(ctx context.Context, maxAge time.Duration) int {
	_, stagingRoot, _ := w.dirs()
	root := strings.TrimSpace(stagingRoot)
	if root == "" {
		return 0
	}
	if maxAge <= 0 {
		maxAge = 24 * time.Hour
	}
	if ok, _ := w.rootsWritable(); !ok {
		return 0
	}
	activePaths := make(map[string]bool)
	if w.st.HasDB() {
		if paths, err := w.st.Wanted().ListActiveStagedPaths(ctx); err == nil {
			for _, sp := range paths {
				activePaths[filepath.Clean(sp)] = true
			}
		}
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	for _, ent := range entries {
		if w.sweepStagingRootEntry(ent, root, cutoff, activePaths) {
			removed++
		}
	}
	removed += w.sweepSlskdStageDir(filepath.Join(root, "slskd-stage"), cutoff, activePaths)
	return removed
}

func (w *Worker) sweepStagingRootEntry(ent os.DirEntry, root string, cutoff time.Time, activePaths map[string]bool) bool {
	full := filepath.Join(root, ent.Name())
	if activePaths[filepath.Clean(full)] {
		return false
	}
	info, iErr := ent.Info()
	if iErr != nil || info.ModTime().After(cutoff) {
		return false
	}
	if w.guard != nil {
		if _, gErr := w.guard.AssertWritablePath(full); gErr != nil {
			return false
		}
	}
	if ent.IsDir() {
		name := ent.Name()
		if strings.HasPrefix(name, "cue-split-") || strings.HasPrefix(name, "ytdlp-") || strings.HasPrefix(name, ".ytdlp-attempt-") || strings.HasPrefix(name, "md-") || strings.HasPrefix(name, "tmp-") {
			return os.RemoveAll(full) == nil
		}
		return false
	}
	if strings.HasPrefix(ent.Name(), ".music-daemon-") || strings.HasPrefix(ent.Name(), ".__mdtmp_") {
		return os.Remove(full) == nil
	}
	return false
}

func (w *Worker) sweepSlskdStageDir(slskdStageDir string, cutoff time.Time, activePaths map[string]bool) int {
	stageEntries, err := os.ReadDir(slskdStageDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, ent := range stageEntries {
		if ent.IsDir() {
			continue
		}
		full := filepath.Join(slskdStageDir, ent.Name())
		if activePaths[filepath.Clean(full)] {
			continue
		}
		info, iErr := ent.Info()
		if iErr != nil || info.ModTime().After(cutoff) {
			continue
		}
		if w.guard != nil {
			if _, gErr := w.guard.AssertWritablePath(full); gErr != nil {
				continue
			}
		}
		if os.Remove(full) == nil {
			removed++
		}
	}
	return removed
}

func isTransientSlskdErr(err error) bool {
	if errors.Is(err, slskd.ErrTransientOutage) ||
		errors.Is(err, slskd.ErrRateLimited) ||
		errors.Is(err, slskd.ErrSearchConflict) ||
		slskd.IsConnectingError(err) ||
		slskd.IsBanOrLogoutError(err) {
		return true
	}
	if err != nil {
		var apiErr *slskd.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusInternalServerError &&
			strings.Contains(apiErr.Endpoint, "/api/v0/transfers/downloads/") &&
			strings.Contains(strings.ToLower(apiErr.Body), "the wait timed out") {
			return true
		}
	}
	return false
}

func (w *Worker) isAutoQueuedAcquire(ctx context.Context, p ReleaseAcquirePayload) bool {
	if p.Manual || strings.EqualFold(strings.TrimSpace(p.Origin), "manual") {
		return false
	}
	if p.AutoQueued {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(p.Origin)) {
	case "artist_monitor", "bulk_missing":
		return true
	}
	if p.WantedID > 0 && w.st.HasDB() {
		if row, ok, err := w.st.Wanted().GetWanted(ctx, p.WantedID); err == nil && ok {
			req := strings.ToLower(strings.TrimSpace(row.RequestedBy))
			return req == "" || req == "artist_monitor" || req == "bulk_missing"
		}
	}
	return false
}

func (w *Worker) shouldSkipDisallowedAutoAcquire(ctx context.Context, p ReleaseAcquirePayload, rel domain.Release) bool {
	if !w.st.HasDB() || !w.isAutoQueuedAcquire(ctx, p) {
		return false
	}
	rgMBID := domain.NormalizeMBID(domain.FirstNonEmpty(rel.ReleaseGroupMBID, p.ReleaseGroupMBID))
	rg, artistMBIDs := w.collectAutoAcquireArtists(ctx, p, rel, rgMBID)
	if len(artistMBIDs) == 0 {
		return false
	}
	var cancelReason string
	var cancelArtist string
	for _, aMBID := range artistMBIDs {
		rule, hasRule := w.lookupMonitoringRule(ctx, aMBID)
		dec := EvaluateAcquireEligibility(rule, hasRule, rg, p.Origin, p.Manual, time.Now().UTC())
		if dec.Allowed {
			return false
		}
		if cancelReason == "" {
			cancelReason = dec.CancelReason
			cancelArtist = aMBID
		}
	}
	domain.Debugf("acquire: %s wanted=%d rg=%s artist=%s", cancelReason, p.WantedID, rgMBID, cancelArtist)
	if p.WantedID > 0 {
		_ = w.st.Wanted().UpdateWantedStatus(ctx, p.WantedID, domain.WantedStatusCanceled, cancelReason)
	}
	return true
}

func (w *Worker) collectAutoAcquireArtists(ctx context.Context, p ReleaseAcquirePayload, rel domain.Release, rgMBID string) (domain.ReleaseGroup, []string) {
	var rg domain.ReleaseGroup
	var artistMBIDs []string
	seen := make(map[string]bool)
	addArtist := func(mbid string) {
		n := domain.NormalizeMBID(mbid)
		if domain.IsValidMBID(n) && !seen[n] {
			seen[n] = true
			artistMBIDs = append(artistMBIDs, n)
		}
	}
	if domain.IsValidMBID(rgMBID) {
		if rgRow, ok, err := w.st.Artists().GetReleaseGroup(ctx, rgMBID); err == nil && ok {
			addArtist(rgRow.ArtistMBID)
			rg = domain.ReleaseGroup{
				MBID:             rgRow.MBID,
				ArtistMBID:       domain.NormalizeMBID(rgRow.ArtistMBID),
				Title:            rgRow.Title,
				PrimaryType:      rgRow.PrimaryType,
				SecondaryTypes:   rgRow.SecondaryTypes,
				FirstReleaseDate: rgRow.FirstReleaseDate,
			}
		}
	}
	for _, am := range rel.ArtistMBIDs {
		addArtist(am)
	}
	if len(artistMBIDs) == 0 {
		for _, id := range w.findArtistMBIDsByName(ctx, domain.FirstNonEmpty(rel.ArtistCredit, p.ArtistName)) {
			addArtist(id)
		}
	}
	if rg.MBID == "" && len(artistMBIDs) > 0 {
		rg = domain.ReleaseGroup{
			MBID:             rgMBID,
			ArtistMBID:       artistMBIDs[0],
			Title:            domain.FirstNonEmpty(rel.Title, p.Title),
			FirstReleaseDate: rel.ReleaseDate,
		}
	}
	return rg, artistMBIDs
}

func (w *Worker) findArtistMBIDsByName(ctx context.Context, rawName string) []string {
	name := strings.TrimSpace(rawName)
	if name == "" {
		return nil
	}
	rows, err := w.st.Artists().ListArtists(ctx, name)
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range rows {
		if strings.EqualFold(strings.TrimSpace(a.Name), name) {
			out = append(out, a.MBID)
		}
	}
	return out
}
