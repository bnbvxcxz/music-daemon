package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func (w *Worker) reuseExistingReleaseTracks(ctx context.Context, rel domain.Release, profile judge.QualityProfile, prefs ReleasePreferences, hyg HygieneConfig) ([]string, map[string]string, bool) {
	if len(rel.Tracks) == 0 {
		return nil, nil, false
	}
	var srcMap map[int]string
	if !prefs.CrossReleaseCopy && prefs.PerReleaseDedupe {
		// In per-release dedupe mode without cross-release copy, only reuse tracks already in this release.
		srcMap, _ = w.allReleaseTracksMeetCutoff(ctx, rel, profile)
	} else {
		srcMap, _ = w.allTracksMeetCutoff(ctx, rel, profile)
	}
	if len(srcMap) == 0 {
		return nil, nil, false
	}
	if !prefs.CrossReleaseCopy {
		if len(srcMap) == len(rel.Tracks) {
			out := make([]string, len(rel.Tracks))
			for i := range rel.Tracks {
				out[i] = srcMap[i]
			}
			return out, nil, true
		}
		return nil, trackIndexMapToRecordingMap(rel, srcMap), false
	}
	copiedMap, err := w.copyExistingTracksMapIntoRelease(ctx, rel, srcMap, hyg)
	if err != nil {
		log.Printf("WARN cross-release copy for %s failed: %v", rel.MBID, err)
		return nil, nil, false
	}
	if len(copiedMap) == len(rel.Tracks) {
		out := make([]string, len(rel.Tracks))
		for i := range rel.Tracks {
			out[i] = copiedMap[i]
		}
		return out, nil, true
	}
	return nil, trackIndexMapToRecordingMap(rel, copiedMap), false
}

func trackIndexMapToRecordingMap(rel domain.Release, byIdx map[int]string) map[string]string {
	out := make(map[string]string, len(byIdx))
	for i, p := range byIdx {
		if i < 0 || i >= len(rel.Tracks) || p == "" {
			continue
		}
		if rec := domain.NormalizeMBID(rel.Tracks[i].RecordingMBID); rec != "" {
			out[rec] = p
		}
	}
	return out
}

func (w *Worker) allReleaseTracksMeetCutoff(ctx context.Context, rel domain.Release, profile judge.QualityProfile) (map[int]string, bool) {
	if !w.st.HasDB() || !domain.IsValidMBID(rel.MBID) {
		return nil, false
	}
	rows, err := w.st.Tracks().ListTracksByReleaseMBID(ctx, domain.NormalizeMBID(rel.MBID))
	if err != nil || len(rows) == 0 {
		return nil, false
	}
	cutoffRank := judge.RankTier(profile.Cutoff, profile)
	reused := make(map[int]string, len(rel.Tracks))
	for i, tr := range rel.Tracks {
		found := ""
		wantRec := domain.NormalizeMBID(tr.RecordingMBID)
		for _, row := range rows {
			if wantRec != "" && domain.NormalizeMBID(row.RecordingMBID) != wantRec {
				if row.TrackNumber != tr.Position || max(row.DiscNumber, 1) != max(tr.DiscNumber, 1) {
					continue
				}
			}
			qr := store.TrackQualityRow{
				Path:         row.Path,
				IgnoreCutoff: row.IgnoreCutoff,
				BitrateKbps:  row.BitrateKbps,
				BitDepth:     row.BitDepth,
				SampleRate:   row.SampleRate,
			}
			if p, ok := w.trackRowSatisfiesCutoff(ctx, qr, profile, cutoffRank); ok {
				found = p
				break
			}
		}
		if found != "" {
			reused[i] = found
		}
	}
	return reused, len(reused) == len(rel.Tracks)
}

func (w *Worker) copyExistingTracksIntoRelease(ctx context.Context, rel domain.Release, srcPaths []string, hyg HygieneConfig) ([]string, error) {
	if len(srcPaths) != len(rel.Tracks) {
		return nil, fmt.Errorf("source track count %d != manifest %d", len(srcPaths), len(rel.Tracks))
	}
	srcMap := make(map[int]string, len(srcPaths))
	for i, p := range srcPaths {
		srcMap[i] = p
	}
	copiedMap, err := w.copyExistingTracksMapIntoRelease(ctx, rel, srcMap, hyg)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(rel.Tracks))
	for i := range rel.Tracks {
		out[i] = copiedMap[i]
	}
	return out, nil
}

func (w *Worker) copyExistingTracksMapIntoRelease(ctx context.Context, rel domain.Release, srcMap map[int]string, hyg HygieneConfig) (map[int]string, error) {
	if len(srcMap) == 0 {
		return nil, nil
	}
	musicRoot, stagingRoot, _ := w.dirs()
	multiDisc := hasMultipleDiscs(rel.Tracks)
	usedDst := make(map[string]bool, len(rel.Tracks))
	out := make(map[int]string, len(srcMap))
	var outList []string
	var rollbacks []rollbackEntry
	hygOpts := HygieneOptions{SkipReplayGain: true}

	for i, tr := range rel.Tracks {
		src, ok := srcMap[i]
		if !ok || strings.TrimSpace(src) == "" {
			continue
		}
		dstPath := w.computePromotedTrackPath(ctx, src, musicRoot, rel, tr, "", multiDisc, usedDst)
		if _, err := os.Stat(dstPath); err == nil {
			usedDst[dstPath] = true
			out[i] = dstPath
			outList = append(outList, dstPath)
			continue
		}
		staged, copied, err := w.ensureStagedCopy(src)
		if err != nil {
			w.rollbackCandidate(ctx, rollbacks, musicRoot)
			return nil, err
		}
		if !copied {
			w.rollbackCandidate(ctx, rollbacks, musicRoot)
			return nil, fmt.Errorf("expected staged copy for cross-release reuse of %s", src)
		}
		patch := tagger.PlanReleaseTags(rel, tr, nil)
		if _, err := w.tagger.ApplyTags(ctx, staged, patch, tagger.ApplyOptions{ClearStaleEditionFields: true}); err != nil {
			w.removeWritableFile(staged, stagingRoot)
			w.rollbackCandidate(ctx, rollbacks, musicRoot)
			return nil, err
		}
		if err := tagger.MoveFile(ctx, staged, dstPath, w.guard); err != nil {
			w.removeWritableFile(staged, stagingRoot)
			w.rollbackCandidate(ctx, rollbacks, musicRoot)
			return nil, err
		}
		copySidecarLRCIfPresent(ctx, src, dstPath, w.guard)
		if stagingRoot != "" {
			_ = tagger.CleanupEmptyDirs(filepath.Dir(staged), stagingRoot, w.guard)
		}
		rollbacks = append(rollbacks, rollbackEntry{dstPath: dstPath, created: true})
		if hygOpts.Tracks == nil && w.st.HasDB() {
			hygOpts.Tracks = w.st.Tracks()
		}
		if hErr := ApplyTrackHygieneWithOptions(ctx, dstPath, hyg, w.guard, w.tagger.Backend(), hygOpts); hErr != nil {
			log.Printf("WARN apply cross-release track hygiene on %s: %v", dstPath, hErr)
		}
		usedDst[dstPath] = true
		out[i] = dstPath
		outList = append(outList, dstPath)
	}
	if idxErr := w.indexImportedTracks(ctx, outList); idxErr != nil {
		log.Printf("WARN index cross-release tracks: %v", idxErr)
	}
	w.cleanupRollbackAndSuperseded(ctx, rollbacks)
	return out, nil
}

func copySidecarLRCIfPresent(ctx context.Context, srcAudio, dstAudio string, guard *tagger.PathGuard) {
	srcLRC := strings.TrimSuffix(srcAudio, filepath.Ext(srcAudio)) + ".lrc"
	raw, err := os.ReadFile(srcLRC)
	if err != nil || len(raw) == 0 {
		return
	}
	dstLRC := strings.TrimSuffix(dstAudio, filepath.Ext(dstAudio)) + ".lrc"
	if guard != nil {
		if _, gErr := guard.AssertWritablePath(dstLRC); gErr != nil {
			return
		}
	}
	_ = tagger.AtomicWriteFile(ctx, dstLRC, raw, 0o644, guard)
}

func (w *Worker) trackRowSatisfiesCutoff(ctx context.Context, qr store.TrackQualityRow, profile judge.QualityProfile, cutoffRank int) (string, bool) {
	p := strings.TrimSpace(qr.Path)
	if p == "" {
		return "", false
	}
	if info, sErr := os.Stat(p); sErr != nil || info.IsDir() {
		return "", false
	}
	if qr.IgnoreCutoff {
		return p, true
	}
	tier := judge.ClassifyAdvertisedQuality(p, qr.BitrateKbps, qr.BitDepth, qr.SampleRate)
	if tier == judge.TierUnknown && w.tagger != nil {
		if tags, rErr := w.tagger.ReadTags(ctx, p); rErr == nil {
			tier = judge.ClassifyAdvertisedQuality(p, tags.BitrateKbps, tags.BitDepth, tags.SampleRate)
		}
	}
	if judge.RankTier(tier, profile) <= cutoffRank {
		return p, true
	}
	return "", false
}

func (w *Worker) allTracksMeetCutoff(ctx context.Context, rel domain.Release, profile judge.QualityProfile) (map[int]string, bool) {
	if len(rel.Tracks) == 0 {
		return nil, false
	}
	reusedPaths := make(map[int]string, len(rel.Tracks))
	for i, tr := range rel.Tracks {
		if !domain.IsValidMBID(tr.RecordingMBID) {
			continue
		}
		ep, ok := w.findExistingTrackMeetingCutoff(ctx, tr.RecordingMBID, tr.DurationMS, profile)
		if ok {
			reusedPaths[i] = ep
		}
	}
	return reusedPaths, len(reusedPaths) == len(rel.Tracks)
}

func (w *Worker) tryFallbackEditions(
	ctx context.Context,
	p ReleaseAcquirePayload,
	rel domain.Release,
	officialTitle string,
	slskdCli SlskdClient,
	profile judge.QualityProfile,
	failedPeers *[]string,
	searchCache map[string]slskd.Search,
	hyg HygieneConfig,
) (domain.Release, []string, bool, string, error) {
	lister, ok := w.mb.(ReleaseGroupLister)
	if !ok {
		return domain.Release{}, nil, false, "", nil
	}
	candidates, gErr := w.cachedGetReleaseGroupReleases(ctx, lister, rel.ReleaseGroupMBID, releaseGroupCacheTTL)
	if gErr != nil {
		candidates = nil
	}

	const maxFallbackEditions = 5
	tried := 0
	var matchedAny bool
	var lastPeer string
	var lastErr error

	for _, cand := range mb.SortReleasesByPriority(candidates) {
		if cand.MBID == "" || cand.MBID == rel.MBID || !strings.EqualFold(strings.TrimSpace(cand.Status), "Official") {
			continue
		}
		tried++
		if tried > maxFallbackEditions {
			break
		}
		altRel, rErr := w.cachedGetRelease(ctx, cand.MBID, releaseCacheTTL)
		if rErr != nil || len(altRel.Tracks) == 0 {
			continue
		}
		altPaths, altMatched, altPeer, altErr := w.tryAcquireRelease(ctx, p, altRel, officialTitle, slskdCli, profile, failedPeers, searchCache, hyg)
		if altMatched {
			matchedAny = true
		}
		if altPeer != "" {
			lastPeer = altPeer
		}
		if altErr != nil {
			lastErr = altErr
			if isTransientSlskdErr(altErr) {
				return domain.Release{}, nil, matchedAny, lastPeer, altErr
			}
		}
		if len(altPaths) > 0 {
			return altRel, altPaths, matchedAny, lastPeer, lastErr
		}
	}
	return domain.Release{}, nil, matchedAny, lastPeer, lastErr
}

func (w *Worker) persistFallbackRelease(ctx context.Context, wantedID int64, altRel domain.Release) {
	if !w.st.HasDB() {
		return
	}
	_ = w.persistResolvedRelease(ctx, altRel)
	if wantedID > 0 {
		_ = w.st.Wanted().UpdateWantedReleaseMBID(ctx, wantedID, altRel.MBID)
	}
}

type scoredReleaseCandidate struct {
	folder  slskd.FolderCandidate
	verdict judge.ReleaseVerdict
	qRank   int
	rel     domain.Release
}

type pairedReleaseTrack struct {
	manifestTrack domain.TrackManifest
	remotePath    string
}

func (w *Worker) tryAcquireRelease(
	ctx context.Context,
	p ReleaseAcquirePayload,
	rel domain.Release,
	officialTitle string,
	slskdCli SlskdClient,
	profile judge.QualityProfile,
	failedPeers *[]string,
	searchCache map[string]slskd.Search,
	hyg HygieneConfig,
) ([]string, bool, string, error) {
	manifest := judge.ManifestFromRelease(rel)
	tiers := buildReleaseSearchTiers(rel, officialTitle)
	if customQ := strings.TrimSpace(p.SearchQuery); customQ != "" {
		tiers = append([]slskd.SearchTier{{Queries: []string{customQ}}}, tiers...)
	}

	if cooldownPeers := w.LoadCooldownPeers(ctx); len(cooldownPeers) > 0 {
		*failedPeers = append(*failedPeers, cooldownPeers...)
	}
	repScores := w.LoadPeerReputationScores(ctx)

	const maxSlskdSearchQueries = 6
	var lastErr error
	var lastPeer string
	matchedAny := false
	sawPlainResponses := false

	for _, tier := range tiers {
		if shouldSkipReleaseTier(tier, sawPlainResponses, matchedAny) {
			continue
		}
		for _, q := range tier.Queries {
			qKey := strings.ToLower(strings.TrimSpace(q))
			if qKey == "" {
				continue
			}
			if _, cached := searchCache[qKey]; !cached && len(searchCache) >= maxSlskdSearchQueries {
				return nil, matchedAny, lastPeer, lastErr
			}
			importedPaths, peer, planned, hadResp, sErr := w.tryReleaseQuery(ctx, p, q, manifest, rel, slskdCli, profile, failedPeers, searchCache, repScores, hyg)
			if !tier.BroadFallback && hadResp {
				sawPlainResponses = true
			}
			if planned {
				matchedAny = true
			}
			if peer != "" {
				lastPeer = peer
			}
			if sErr != nil {
				if isTransientSlskdErr(sErr) {
					w.reportSlskdBanOrDisconnect(sErr)
					return nil, matchedAny, lastPeer, sErr
				}
				lastErr = sErr
				continue
			}
			if len(importedPaths) > 0 {
				return importedPaths, true, lastPeer, nil
			}
		}
	}
	return nil, matchedAny, lastPeer, lastErr
}

func shouldSkipReleaseTier(tier slskd.SearchTier, sawPlainResponses, matchedAny bool) bool {
	if !tier.BroadFallback {
		return false
	}
	if strings.HasPrefix(tier.Name, "wildcard_") && sawPlainResponses {
		return true
	}
	return matchedAny
}

func (w *Worker) tryReleaseQuery(
	ctx context.Context,
	p ReleaseAcquirePayload,
	q string,
	manifest judge.ReleaseManifest,
	rel domain.Release,
	slskdCli SlskdClient,
	profile judge.QualityProfile,
	failedPeers *[]string,
	searchCache map[string]slskd.Search,
	repScores map[string]int,
	hyg HygieneConfig,
) ([]string, string, bool, bool, error) {
	candidates, hadResp, ok, sErr := w.searchScoredReleaseCandidates(ctx, q, manifest, rel, slskdCli, profile, *failedPeers, searchCache, repScores, p.ForceReplace)
	if sErr != nil || !ok {
		return nil, "", false, hadResp, sErr
	}
	prioritizePreferredReleaseCandidate(candidates, p.PreferredPeer, p.PreferredDir)
	candidates = slskd.DiversifyByPeer(candidates, func(c scoredReleaseCandidate) string { return c.folder.Username })
	importedPaths, peer, planned, err := w.tryAcquireScoredCandidates(ctx, p, rel, candidates, slskdCli, failedPeers, hyg)
	return importedPaths, peer, planned, hadResp, err
}

func (w *Worker) tryAcquireScoredCandidates(
	ctx context.Context,
	p ReleaseAcquirePayload,
	rel domain.Release,
	candidates []scoredReleaseCandidate,
	slskdCli SlskdClient,
	failedPeers *[]string,
	hyg HygieneConfig,
) ([]string, string, bool, error) {
	var lastErr error
	var lastPeer string
	matchedAny := false
	for _, cand := range candidates {
		importedPaths, peer, planned, err := w.attemptCandidateDownload(ctx, p, rel, cand, slskdCli, failedPeers, hyg)
		if planned {
			matchedAny = true
		}
		if err != nil {
			if isTransientSlskdErr(err) {
				return nil, lastPeer, matchedAny, err
			}
			lastErr, lastPeer = err, peer
			continue
		}
		if len(importedPaths) > 0 {
			return importedPaths, lastPeer, true, nil
		}
	}
	return nil, lastPeer, matchedAny, lastErr
}

func buildReleaseSearchTiers(rel domain.Release, officialTitle string) []slskd.SearchTier {
	tiers := slskd.BuildAlbumSearchTiers(slskd.TrackSearchContext{
		ArtistName:  rel.ArtistCredit,
		AlbumName:   rel.Title,
		Compilation: matcher.IsVariousArtists(rel.ArtistCredit),
		ReleaseYear: rel.ReleaseDate,
	})
	if officialTitle != "" && !strings.EqualFold(strings.TrimSpace(officialTitle), strings.TrimSpace(rel.Title)) {
		tiers = append(tiers, slskd.BuildAlbumSearchTiers(slskd.TrackSearchContext{
			ArtistName:  rel.ArtistCredit,
			AlbumName:   officialTitle,
			Compilation: matcher.IsVariousArtists(rel.ArtistCredit),
			ReleaseYear: rel.ReleaseDate,
		})...)
	}
	return tiers
}

func (w *Worker) searchScoredReleaseCandidates(
	ctx context.Context,
	q string,
	manifest judge.ReleaseManifest,
	rel domain.Release,
	slskdCli SlskdClient,
	profile judge.QualityProfile,
	failedPeers []string,
	searchCache map[string]slskd.Search,
	repScores map[string]int,
	bypassCache bool,
) ([]scoredReleaseCandidate, bool, bool, error) {
	qKey := strings.ToLower(strings.TrimSpace(q))
	search, ok := searchCache[qKey]
	if !ok {
		var sErr error
		search, sErr = slskdCli.SearchAndPoll(ctx, q, slskd.SearchOptions{BypassCache: bypassCache})
		if sErr != nil {
			return nil, false, false, sErr
		}
		searchCache[qKey] = search
	}
	hadResponses := len(search.Responses) > 0
	groups := slskd.GroupSearchResults(search.Responses, failedPeers)

	var (
		altLoaded bool
		altRels   []domain.Release
		altManifs []judge.ReleaseManifest
	)
	loadAlts := func() ([]domain.Release, []judge.ReleaseManifest) {
		if altLoaded {
			return altRels, altManifs
		}
		altLoaded = true
		altRels, altManifs = w.loadAlternatePressingsForJudge(ctx, rel)
		return altRels, altManifs
	}

	var candidates []scoredReleaseCandidate
	for i := range groups {
		v := judge.Release(manifest, groups[i].Listing, matcher.DefaultPolicy)
		candRel := rel
		if v.Kind != judge.VerdictExact && (v.Reason == judge.RejectMissingTracks || v.Reason == judge.RejectImplausibleFile) {
			alts, mans := loadAlts()
			if len(mans) > 0 {
				var altIdx int
				v, altIdx = judge.EvaluateReleaseWithPressings(manifest, mans, groups[i].Listing, matcher.DefaultPolicy)
				if altIdx >= 0 && altIdx < len(alts) {
					candRel = alts[altIdx]
				}
			}
		}
		if v.Kind != judge.VerdictExact || w.IsSourceInCooldown(ctx, "slskd:"+groups[i].Username+":"+candRel.MBID) {
			continue
		}
		if qRank, ok := folderQualityRank(groups[i], v, profile); ok {
			candidates = append(candidates, scoredReleaseCandidate{folder: groups[i], verdict: v, qRank: qRank, rel: candRel})
		}
	}
	if len(candidates) == 0 {
		return nil, hadResponses, false, nil
	}
	sortScoredReleaseCandidates(candidates, repScores)
	return candidates, hadResponses, true, nil
}

func sortScoredReleaseCandidates(candidates []scoredReleaseCandidate, repScores map[string]int) {
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.qRank != b.qRank {
			return a.qRank < b.qRank
		}
		if a.verdict.Fit != b.verdict.Fit {
			return a.verdict.Fit > b.verdict.Fit
		}
		if repScores[a.folder.Username] != repScores[b.folder.Username] {
			return repScores[a.folder.Username] > repScores[b.folder.Username]
		}
		if a.folder.HasFreeUploadSlot != b.folder.HasFreeUploadSlot {
			return a.folder.HasFreeUploadSlot
		}
		if a.folder.QueueLength != b.folder.QueueLength {
			return a.folder.QueueLength < b.folder.QueueLength
		}
		return a.folder.UploadSpeed > b.folder.UploadSpeed
	})
}

func (w *Worker) loadAlternatePressingsForJudge(ctx context.Context, rel domain.Release) ([]domain.Release, []judge.ReleaseManifest) {
	if !domain.IsValidMBID(rel.ReleaseGroupMBID) {
		return nil, nil
	}
	lister, ok := w.mb.(ReleaseGroupLister)
	if !ok || lister == nil {
		return nil, nil
	}
	candidates, err := w.cachedGetReleaseGroupReleases(ctx, lister, rel.ReleaseGroupMBID, releaseGroupCacheTTL)
	if err != nil || len(candidates) == 0 {
		return nil, nil
	}
	const maxPressingFallbacks = 5
	var altRels []domain.Release
	var altMans []judge.ReleaseManifest
	for _, cand := range mb.SortReleasesByPriority(candidates) {
		if cand.MBID == "" || cand.MBID == rel.MBID || !strings.EqualFold(strings.TrimSpace(cand.Status), "Official") {
			continue
		}
		hydrated, rErr := w.cachedGetRelease(ctx, cand.MBID, releaseCacheTTL)
		if rErr != nil || len(hydrated.Tracks) == 0 {
			continue
		}
		altRels = append(altRels, hydrated)
		altMans = append(altMans, judge.ManifestFromRelease(hydrated))
		if len(altRels) >= maxPressingFallbacks {
			break
		}
	}
	return altRels, altMans
}

func buildCandidateEnqueuePlan(rel domain.Release, cand scoredReleaseCandidate) (enqueueFiles []slskd.EnqueueFile, paired []pairedReleaseTrack, isCue bool, cueRemote, imgRemote string) {
	fileByPath := make(map[string]slskd.SearchFile, len(cand.folder.Files))
	for _, sf := range cand.folder.Files {
		fileByPath[strings.ReplaceAll(strings.TrimSpace(sf.Filename), "\\", "/")] = sf
	}
	isCue = cand.verdict.CueImage && cand.verdict.CueFile != nil && cand.verdict.ImageFile != nil
	if isCue {
		cueSF, okCue := fileByPath[cand.verdict.CueFile.Path]
		imgSF, okImg := fileByPath[cand.verdict.ImageFile.Path]
		if okCue && okImg {
			cueRemote = cueSF.Filename
			imgRemote = imgSF.Filename
			enqueueFiles = append(enqueueFiles,
				slskd.EnqueueFile{Filename: cueSF.Filename, Size: cueSF.Size},
				slskd.EnqueueFile{Filename: imgSF.Filename, Size: imgSF.Size},
			)
		}
		return enqueueFiles, nil, true, cueRemote, imgRemote
	}
	for idx, afIdx := range cand.verdict.FileForTrack {
		if afIdx < 0 || afIdx >= len(cand.verdict.AudioFiles) || idx >= len(rel.Tracks) {
			continue
		}
		sf, ok := fileByPath[cand.verdict.AudioFiles[afIdx].Path]
		if !ok {
			continue
		}
		enqueueFiles = append(enqueueFiles, slskd.EnqueueFile{Filename: sf.Filename, Size: sf.Size})
		paired = append(paired, pairedReleaseTrack{manifestTrack: rel.Tracks[idx], remotePath: sf.Filename})
	}
	return enqueueFiles, paired, false, "", ""
}

func filterReusedEnqueuePlan(enqueueFiles []slskd.EnqueueFile, paired []pairedReleaseTrack, reusedByRec map[string]string) ([]slskd.EnqueueFile, []pairedReleaseTrack, []string) {
	if len(reusedByRec) == 0 || len(enqueueFiles) != len(paired) {
		return enqueueFiles, paired, nil
	}
	var keptFiles []slskd.EnqueueFile
	var keptPaired []pairedReleaseTrack
	var reused []string
	for i, pt := range paired {
		rec := domain.NormalizeMBID(pt.manifestTrack.RecordingMBID)
		if rp := reusedByRec[rec]; rp != "" {
			reused = append(reused, rp)
			continue
		}
		keptFiles = append(keptFiles, enqueueFiles[i])
		keptPaired = append(keptPaired, pt)
	}
	return keptFiles, keptPaired, reused
}

func (w *Worker) attemptCandidateDownload(
	ctx context.Context,
	p ReleaseAcquirePayload,
	rel domain.Release,
	cand scoredReleaseCandidate,
	slskdCli SlskdClient,
	failedPeers *[]string,
	hyg HygieneConfig,
) ([]string, string, bool, error) {
	targetRel := cand.rel
	if targetRel.MBID == "" {
		targetRel = rel
	}
	enqueueFiles, paired, isCue, cueRemotePath, imgRemotePath := buildCandidateEnqueuePlan(targetRel, cand)
	var partialReusedPaths []string
	if !isCue && targetRel.MBID == rel.MBID {
		enqueueFiles, paired, partialReusedPaths = filterReusedEnqueuePlan(enqueueFiles, paired, p.ReusedTracksByRec)
	}
	if len(enqueueFiles) == 0 {
		if len(partialReusedPaths) == len(targetRel.Tracks) && len(partialReusedPaths) > 0 {
			return partialReusedPaths, "", true, nil
		}
		return nil, "", false, nil
	}

	releasePeer, pErr := acquirePeerSlot(ctx, slskdCli, cand.folder.Username)
	if pErr != nil {
		return nil, cand.folder.Username, true, pErr
	}
	defer releasePeer()

	enq, err := slskdCli.EnqueueBatch(ctx, cand.folder.Username, enqueueFiles)
	if err != nil {
		if isTransientSlskdErr(err) {
			return nil, cand.folder.Username, true, err
		}
		w.recordCandidateFailure(ctx, p.WantedID, cand.folder.Username, targetRel.MBID, err, false)
		*failedPeers = append(*failedPeers, cand.folder.Username)
		return nil, cand.folder.Username, true, err
	}
	if len(enq.Failed) > 0 || len(enq.Transfers) != len(enqueueFiles) {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		for _, tr := range enq.Transfers {
			_ = slskdCli.DeleteTransfer(cleanCtx, cand.folder.Username, tr.ID, true)
		}
		cancel()
		pErr := fmt.Errorf("partial slskd enqueue for %s (%d/%d transfers, %d failed)", cand.folder.Username, len(enq.Transfers), len(enqueueFiles), len(enq.Failed))
		w.recordCandidateFailure(ctx, p.WantedID, cand.folder.Username, targetRel.MBID, pErr, false)
		*failedPeers = append(*failedPeers, cand.folder.Username)
		return nil, cand.folder.Username, true, pErr
	}
	if w.st.HasDB() && p.WantedID > 0 {
		_ = w.st.Wanted().UpdateWantedSearch(ctx, p.WantedID, "", cand.folder.Username)
		_ = w.st.Wanted().UpdateWantedStatus(ctx, p.WantedID, domain.WantedStatusDownloading, "")
	}

	ids := make([]string, len(enq.Transfers))
	for i, tr := range enq.Transfers {
		ids[i] = tr.ID
	}
	if w.active != nil {
		w.active.TrackTransfers(ctx, p.WantedID, slskdCli, cand.folder.Username, ids)
	}
	if _, err := slskdCli.WaitForTransfers(ctx, cand.folder.Username, ids); err != nil {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		cleanupSlskdTransfers(cleanCtx, slskdCli, cand.folder.Username, ids)
		cancel()
		w.recordAlbumTransferHistory(ctx, slskdCli, p.WantedID, cand.folder.Username, ids, enqueueFiles, nil, "failed", err.Error(), nil)
		if isTransientSlskdErr(err) || errors.Is(err, context.Canceled) {
			return nil, cand.folder.Username, true, err
		}
		*failedPeers = append(*failedPeers, cand.folder.Username)
		w.recordCandidateFailure(ctx, p.WantedID, cand.folder.Username, targetRel.MBID, err, false)
		return nil, cand.folder.Username, true, err
	}
	if ctx.Err() != nil || (w.active != nil && w.active.IsCanceled(p.WantedID, 0)) {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		cleanupSlskdTransfers(cleanCtx, slskdCli, cand.folder.Username, ids)
		cancel()
		return nil, cand.folder.Username, true, context.Canceled
	}

	var importedPaths []string
	var rollbacks []rollbackEntry
	var stageErr error
	if isCue {
		importedPaths, stageErr = w.promoteCueCandidate(ctx, slskdCli, targetRel, cueRemotePath, imgRemotePath, hyg, p.ForceReplace, &rollbacks)
	} else {
		importedPaths, stageErr = w.promotePairedCandidate(ctx, slskdCli, targetRel, paired, hyg, p.ForceReplace, &rollbacks)
	}
	if stageErr != nil {
		musicRoot, _, _ := w.dirs()
		w.rollbackCandidate(ctx, rollbacks, musicRoot)
		w.recordAlbumTransferHistory(ctx, slskdCli, p.WantedID, cand.folder.Username, ids, enqueueFiles, nil, "failed", stageErr.Error(), nil)
		*failedPeers = append(*failedPeers, cand.folder.Username)
		quarantined := isQuarantineStageErr(stageErr)
		w.recordCandidateFailure(ctx, p.WantedID, cand.folder.Username, targetRel.MBID, stageErr, quarantined)
		return nil, cand.folder.Username, true, stageErr
	}
	w.cleanupRollbackAndSuperseded(ctx, rollbacks)
	var cleanedAt *time.Time
	if hyg.CleanupSlskdDownloads {
		cleanupSlskdTransfers(ctx, slskdCli, cand.folder.Username, ids)
		now := time.Now().UTC()
		cleanedAt = &now
	}
	w.recordAlbumTransferHistory(ctx, slskdCli, p.WantedID, cand.folder.Username, ids, enqueueFiles, importedPaths, "imported", "", cleanedAt)
	if len(partialReusedPaths) > 0 {
		importedPaths = append(importedPaths, partialReusedPaths...)
	}
	if len(importedPaths) > 0 && targetRel.MBID != "" && targetRel.MBID != rel.MBID {
		w.persistFallbackRelease(ctx, p.WantedID, targetRel)
	}
	w.RecordPeerOutcome(ctx, cand.folder.Username, true, false, "")
	return importedPaths, cand.folder.Username, true, nil
}

func (w *Worker) recordAlbumTransferHistory(
	ctx context.Context,
	slskdCli SlskdClient,
	wantedID int64,
	username string,
	ids []string,
	enqueueFiles []slskd.EnqueueFile,
	importedPaths []string,
	status string,
	reason string,
	cleanedAt *time.Time,
) {
	for i, id := range ids {
		remoteName := ""
		if i < len(enqueueFiles) {
			remoteName = enqueueFiles[i].Filename
		}
		finalPath := ""
		if i < len(importedPaths) {
			finalPath = importedPaths[i]
		}
		srcPath := ""
		if status == "imported" && slskdCli != nil && remoteName != "" {
			srcPath, _ = slskdCli.TranslatePath(remoteName)
		}
		w.recordSlskdTransferHistory(ctx, store.SlskdTransferHistoryRow{
			WantedID:       wantedID,
			Username:       username,
			RemoteFilename: remoteName,
			TransferID:     id,
			Status:         status,
			Reason:         reason,
			SourcePath:     srcPath,
			FinalPath:      finalPath,
			CleanedAt:      cleanedAt,
		})
	}
}

func (w *Worker) recordSlskdTransferHistory(ctx context.Context, row store.SlskdTransferHistoryRow) {
	if w == nil || w.st == nil || !w.st.HasDB() {
		return
	}
	rCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = w.st.Wanted().RecordSlskdTransferHistory(rCtx, row)
}

func cleanupSlskdTransfers(ctx context.Context, slskdCli SlskdClient, username string, transferIDs []string) {
	if slskdCli == nil || strings.TrimSpace(username) == "" {
		return
	}
	for _, id := range transferIDs {
		if strings.TrimSpace(id) == "" {
			continue
		}
		cCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		if err := slskdCli.DeleteTransfer(cCtx, username, id, true); err != nil {
			log.Printf("WARN slskd post-import cleanup user=%s id=%s err=%v", username, id, err)
		}
		cancel()
	}
}

func (w *Worker) recordCandidateFailure(ctx context.Context, wantedID int64, username, releaseMBID string, err error, quarantined bool) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	w.blacklistPeerWanted(ctx, wantedID, username, err)
	w.RecordPeerOutcome(ctx, username, false, quarantined, msg)
	w.RecordRejectedSource(ctx, "slskd:"+username+":"+releaseMBID, "peer", msg, 6*time.Hour)
}

func isQuarantineStageErr(err error) bool {
	return errors.Is(err, ErrQuarantined) ||
		errors.Is(err, ErrIdentityConflict) ||
		errors.Is(err, ErrImplausibleBitrate) ||
		errors.Is(err, ErrFakeLossless) ||
		errors.Is(err, ErrCorruptAudio) ||
		errors.Is(err, ErrUnsupportedMedia) ||
		errors.Is(err, ErrDurationMismatch)
}

func (w *Worker) promoteCueCandidate(ctx context.Context, slskdCli SlskdClient, rel domain.Release, cueRemote, imgRemote string, _ HygieneConfig, forceReplace bool, rollbacks *[]rollbackEntry) ([]string, error) {
	_, stagingRoot, _ := w.dirs()
	localCue, cErr := slskdCli.TranslatePath(cueRemote)
	localImg, iErr := slskdCli.TranslatePath(imgRemote)
	if cErr != nil || iErr != nil {
		return nil, fmt.Errorf("translate cue/image paths failed")
	}
	defer w.removeWritableFile(localCue, stagingRoot)
	defer w.removeWritableFile(localImg, stagingRoot)

	ffmpegBin := "ffmpeg"
	if fb, ok := w.tagger.Backend().(*FFmpegTagBackend); ok && fb.FFmpegBin != "" {
		ffmpegBin = fb.FFmpegBin
	}
	splitDir := filepath.Join(stagingRoot, fmt.Sprintf("cue-split-%d", time.Now().UnixNano()))
	defer os.RemoveAll(splitDir)

	splitPaths, sErr := SplitCueImage(ctx, ffmpegBin, localCue, localImg, splitDir)
	if sErr != nil {
		return nil, sErr
	}
	multiDisc := hasMultipleDiscs(rel.Tracks)
	usedDst := make(map[string]bool, len(splitPaths))
	hygOpts := HygieneOptions{SkipReplayGain: true}
	var importedPaths []string
	for i, sp := range splitPaths {
		if i >= len(rel.Tracks) {
			break
		}
		dstPath, _, pErr := w.promoteStagedTrackInternal(ctx, sp, rel, rel.Tracks[i], "", multiDisc, usedDst, hygOpts, forceReplace, rollbacks)
		if pErr != nil {
			return importedPaths, pErr
		}
		importedPaths = append(importedPaths, dstPath)
	}
	return importedPaths, nil
}

func (w *Worker) promotePairedCandidate(ctx context.Context, slskdCli SlskdClient, rel domain.Release, paired []pairedReleaseTrack, _ HygieneConfig, forceReplace bool, rollbacks *[]rollbackEntry) ([]string, error) {
	multiDisc := hasMultipleDiscs(rel.Tracks)
	usedDst := make(map[string]bool, len(paired))
	hygOpts := HygieneOptions{SkipReplayGain: true}
	var importedPaths []string
	for i, pt := range paired {
		localSrc, err := slskdCli.TranslatePath(pt.remotePath)
		if err != nil {
			return importedPaths, err
		}
		dstPath, _, err := w.promoteStagedTrackInternal(ctx, localSrc, rel, pt.manifestTrack, "", multiDisc, usedDst, hygOpts, forceReplace, rollbacks)
		if err != nil {
			_, stagingRoot, _ := w.dirs()
			for _, rem := range paired[i+1:] {
				if remSrc, rErr := slskdCli.TranslatePath(rem.remotePath); rErr == nil {
					w.removeWritableFile(remSrc, stagingRoot)
				}
			}
			return importedPaths, err
		}
		importedPaths = append(importedPaths, dstPath)
	}
	return importedPaths, nil
}

// SetValidator configures the mandatory staging quarantine validator.
func folderQualityRank(folder slskd.FolderCandidate, verdict judge.ReleaseVerdict, profile judge.QualityProfile) (int, bool) {
	worstRank := 0
	hasAny := false
	for _, afIdx := range verdict.FileForTrack {
		if afIdx < 0 || afIdx >= len(verdict.AudioFiles) {
			continue
		}
		af := verdict.AudioFiles[afIdx]
		name := af.Path
		if name == "" {
			name = af.Filename
		}
		t := judge.ClassifyAdvertisedQuality(name, af.BitrateKbps, af.BitDepth, af.SampleRate)
		r := judge.RankTier(t, profile)
		if r == int(^uint(0)>>1) {
			return r, false
		}
		hasAny = true
		if r > worstRank {
			worstRank = r
		}
	}
	_ = folder
	if !hasAny {
		return 0, false
	}
	return worstRank, true
}

func prioritizePreferredReleaseCandidate(cands []scoredReleaseCandidate, prefPeer, prefDir string) {
	prefPeer = strings.TrimSpace(prefPeer)
	prefDir = strings.TrimSpace(prefDir)
	if prefPeer == "" || len(cands) <= 1 {
		return
	}
	sort.SliceStable(cands, func(i, j int) bool {
		si := preferredCandScore(cands[i].folder, prefPeer, prefDir)
		sj := preferredCandScore(cands[j].folder, prefPeer, prefDir)
		return si > sj
	})
}

func preferredCandScore(folder slskd.FolderCandidate, prefPeer, prefDir string) int {
	if !strings.EqualFold(strings.TrimSpace(folder.Username), prefPeer) {
		return 0
	}
	if prefDir != "" && (strings.EqualFold(folder.DirectoryPath, prefDir) || strings.Contains(strings.ToLower(folder.DirectoryPath), strings.ToLower(prefDir))) {
		return 2
	}
	return 1
}
