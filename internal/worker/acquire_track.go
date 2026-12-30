package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func (w *Worker) findExistingTrackMeetingCutoff(ctx context.Context, recordingMBID string, expectedDurationMS int, profile judge.QualityProfile) (string, bool) {
	if !w.st.HasDB() || !domain.IsValidMBID(recordingMBID) {
		return "", false
	}
	qRows, err := w.st.Tracks().ListTrackQualityByRecording(ctx, recordingMBID)
	if err != nil {
		return "", false
	}
	cutoffRank := judge.RankTier(profile.Cutoff, profile)
	for _, qr := range qRows {
		p, bps, depth, sr := qr.Path, qr.BitrateKbps, qr.BitDepth, qr.SampleRate
		if strings.TrimSpace(p) == "" {
			continue
		}
		if info, sErr := os.Stat(p); sErr != nil || info.IsDir() {
			continue
		}
		if expectedDurationMS > 0 && qr.DurationMS > 0 {
			diff := expectedDurationMS - qr.DurationMS
			if diff < 0 {
				diff = -diff
			}
			if diff > 10_000 {
				continue
			}
		}
		if qr.IgnoreCutoff {
			return p, true
		}
		tier := judge.ClassifyAdvertisedQuality(p, bps, depth, sr)
		if tier == judge.TierUnknown && w.tagger != nil {
			if tags, rErr := w.tagger.ReadTags(ctx, p); rErr == nil {
				tier = judge.ClassifyAdvertisedQuality(p, tags.BitrateKbps, tags.BitDepth, tags.SampleRate)
			}
		}
		if judge.RankTier(tier, profile) <= cutoffRank {
			return p, true
		}
	}
	return "", false
}

func (w *Worker) removeWritableFile(path, cleanRoot string) {
	if strings.TrimSpace(path) == "" || w.guard == nil {
		return
	}
	if p, err := w.guard.AssertWritablePath(path); err == nil {
		_ = os.Remove(p)
		if cleanRoot != "" {
			_ = tagger.CleanupEmptyDirs(filepath.Dir(p), cleanRoot, w.guard)
		}
	}
}

func stripCollisionSuffix(p string) (string, bool) {
	ext := filepath.Ext(p)
	base := strings.TrimSuffix(filepath.Base(p), ext)
	if !strings.HasSuffix(base, ")") {
		return p, false
	}
	openIdx := strings.LastIndex(base, " (")
	if openIdx <= 0 {
		return p, false
	}
	numStr := base[openIdx+2 : len(base)-1]
	if numStr == "" {
		return p, false
	}
	for _, r := range numStr {
		if r < '0' || r > '9' {
			return p, false
		}
	}
	return filepath.Join(filepath.Dir(p), base[:openIdx]+ext), true
}

// reclaimCanonicalTrackPath hardlinks+unlinks a suffixed track file (e.g. "07 - Title (2).flac")
// back to its canonical path ("07 - Title.flac") when the canonical path is absent.
func reclaimCanonicalTrackPath(dstPath string, guard *tagger.PathGuard) string {
	canonical, ok := stripCollisionSuffix(dstPath)
	if !ok || canonical == dstPath {
		return dstPath
	}
	if guard != nil {
		if _, err := guard.AssertWritablePath(dstPath); err != nil {
			return dstPath
		}
		if _, err := guard.AssertWritablePath(canonical); err != nil {
			return dstPath
		}
	}
	if _, err := os.Stat(canonical); !errors.Is(err, os.ErrNotExist) {
		return dstPath
	}
	if err := os.Link(dstPath, canonical); err != nil {
		return dstPath
	}
	if err := os.Remove(dstPath); err != nil {
		_ = os.Remove(canonical)
		return dstPath
	}
	return canonical
}

func disambiguateAlbumTrackDst(dstPath string, track domain.TrackManifest, usedDst map[string]bool) string {
	if usedDst == nil || !usedDst[dstPath] {
		return dstPath
	}
	ext := filepath.Ext(dstPath)
	base := strings.TrimSuffix(dstPath, ext)
	disc := track.DiscNumber
	if disc <= 0 {
		disc = 1
	}
	if track.Position > 0 {
		cand := fmt.Sprintf("%s (Disc %d Track %02d)%s", base, disc, track.Position, ext)
		if !usedDst[cand] {
			return cand
		}
	}
	for n := 2; ; n++ {
		cand := fmt.Sprintf("%s (%d)%s", base, n, ext)
		if !usedDst[cand] {
			return cand
		}
	}
}

func (w *Worker) promoteStagedTrack(ctx context.Context, localSrc string, rel domain.Release, track domain.TrackManifest, albumDirOverride string, multiDisc bool, usedDst map[string]bool) (string, bool, error) {
	return w.promoteStagedTrackWithHygiene(ctx, localSrc, rel, track, albumDirOverride, multiDisc, usedDst, HygieneOptions{SkipReplayGain: true})
}

func (w *Worker) promoteStagedTrackWithHygiene(ctx context.Context, localSrc string, rel domain.Release, track domain.TrackManifest, albumDirOverride string, multiDisc bool, usedDst map[string]bool, hygOpts HygieneOptions) (string, bool, error) {
	return w.promoteStagedTrackInternal(ctx, localSrc, rel, track, albumDirOverride, multiDisc, usedDst, hygOpts, false, nil)
}

func (w *Worker) validateAndTagStaged(ctx context.Context, localSrc string, rel domain.Release, track domain.TrackManifest, quarantineDir string) error {
	if w.validator != nil {
		if probe, err := w.validator.ValidateWithContext(ctx, localSrc, track.DurationMS, track.Title); err != nil {
			if reviewErr := w.checkDurationReviewBand(ctx, localSrc, rel, track, probe, err); reviewErr != nil {
				return reviewErr
			}
			_, _ = QuarantineArtifactGuarded(localSrc, quarantineDir, w.guard)
			return err
		}
	}
	if err := w.checkStagedIdentity(ctx, localSrc, rel, track, quarantineDir); err != nil {
		return err
	}
	patch := tagger.PlanReleaseTags(rel, track, nil)
	if _, err := w.tagger.ApplyTags(ctx, localSrc, patch, tagger.ApplyOptions{}); err != nil {
		if quarantineDir != "" {
			_, _ = QuarantineArtifactGuarded(localSrc, quarantineDir, w.guard)
		}
		return err
	}
	return nil
}

func (w *Worker) checkDurationReviewBand(ctx context.Context, localSrc string, rel domain.Release, track domain.TrackManifest, probe StreamProbe, err error) error {
	if !errors.Is(err, ErrDurationMismatch) || track.DurationMS <= 0 || probe.DurationMS <= 0 || w.tagger == nil {
		return nil
	}
	diff := probe.DurationMS - track.DurationMS
	if diff < 0 {
		diff = -diff
	}
	if diff > max(90000, track.DurationMS) {
		return nil
	}
	if inTags, rErr := w.tagger.ReadTags(ctx, localSrc); rErr == nil {
		if verdict, _ := VerifyStagedIdentity(rel, track, inTags); verdict == IdentityVerified {
			return fmt.Errorf("%w: %w", ErrDurationReview, err)
		}
	}
	return nil
}

func (w *Worker) checkStagedIdentity(ctx context.Context, localSrc string, rel domain.Release, track domain.TrackManifest, quarantineDir string) error {
	if w.tagger == nil {
		return nil
	}
	if inTags, rErr := w.tagger.ReadTags(ctx, localSrc); rErr == nil {
		if verdict, reason := VerifyStagedIdentity(rel, track, inTags); verdict != IdentityVerified {
			if verdict == IdentityConflicted {
				_, _ = QuarantineArtifactGuarded(localSrc, quarantineDir, w.guard)
			}
			return fmt.Errorf("%w (%s): %s", ErrIdentityConflict, verdict, reason)
		}
	}
	return nil
}

func (w *Worker) computePromotedTrackPath(ctx context.Context, localSrc, musicRoot string, rel domain.Release, track domain.TrackManifest, albumDirOverride string, multiDisc bool, usedDst map[string]bool) string {
	albumArtist := strings.TrimSpace(rel.ArtistCredit)
	if albumArtist == "" {
		albumArtist = strings.TrimSpace(track.ArtistCredit)
	}
	if albumArtist == "" {
		albumArtist = "Unknown Artist"
	}
	albumTitle := domain.FirstNonEmpty(albumDirOverride, rel.Title, "Unknown Album")
	patch := tagger.PlanReleaseTags(rel, track, nil)
	relType := ""
	if patch.ReleaseType != nil {
		relType = strings.TrimSpace(*patch.ReleaseType)
	}
	if matcher.IsVariousArtists(albumArtist) {
		relType = "Compilation"
	}
	rules := w.livePathRules(ctx)
	tmpl := tagger.SelectTemplateForTags(rules, tagger.AudioTags{
		AlbumArtist: albumArtist,
		Album:       albumTitle,
		TrackNumber: track.Position,
		ReleaseType: relType,
	})
	dstPath := tagger.ReuseNormalizedParentDirs(musicRoot, tagger.FormatPathTemplate(musicRoot, tmpl, tagger.PathTemplateData{
		AlbumArtist: albumArtist,
		Artist:      domain.FirstNonEmpty(track.ArtistCredit, albumArtist),
		Album:       albumTitle,
		Title:       domain.FirstNonEmpty(track.Title, "Unknown Track"),
		DiscNumber:  track.DiscNumber,
		TrackNumber: track.Position,
		MultiDisc:   multiDisc,
		ReleaseType: relType,
	}, filepath.Ext(localSrc)))
	return disambiguateAlbumTrackDst(dstPath, track, usedDst)
}

func (w *Worker) checkExistingPromotionConflict(ctx context.Context, localSrc, dstPath string, track domain.TrackManifest, inTags tagger.AudioTags, incomingTier judge.QualityTier, inRank int, profile judge.QualityProfile, forceReplace bool, stagingRoot string, usedDst map[string]bool) (string, bool, bool) {
	if !forceReplace && w.isTrackCutoffLocked(ctx, dstPath, track.RecordingMBID) {
		w.removeWritableFile(localSrc, stagingRoot)
		if usedDst != nil {
			usedDst[dstPath] = true
		}
		return dstPath, false, true
	}
	_, statErr := os.Stat(dstPath)
	existedBefore := statErr == nil
	if existedBefore {
		exTags, _ := w.tagger.ReadTags(ctx, dstPath)
		existingTier := judge.ClassifyAdvertisedQuality(dstPath, exTags.BitrateKbps, exTags.BitDepth, exTags.SampleRate)
		exRank := judge.RankTier(existingTier, profile)
		isLosslessDowngrade := existingTier == incomingTier &&
			((exTags.BitDepth > 0 && inTags.BitDepth > 0 && inTags.BitDepth < exTags.BitDepth) ||
				(exTags.SampleRate > 0 && inTags.SampleRate > 0 && inTags.SampleRate < exTags.SampleRate))
		if !forceReplace && (exRank <= inRank || isLosslessDowngrade) {
			w.removeWritableFile(localSrc, stagingRoot)
			if usedDst != nil {
				usedDst[dstPath] = true
			}
			return dstPath, true, true
		}
		return "", true, false
	}
	if keeper, keep := w.existingSuperiorSibling(ctx, dstPath, track, inRank, profile, forceReplace); keep {
		w.removeWritableFile(localSrc, stagingRoot)
		if usedDst != nil {
			usedDst[keeper] = true
		}
		return keeper, false, true
	}
	return "", false, false
}

func backupDestinationForOverwrite(dstPath, stagingRoot string, existedBefore, trackRollback bool) (string, error) {
	if !existedBefore || !trackRollback {
		return "", nil
	}
	backupPath, err := backupFileForRollback(dstPath, stagingRoot)
	if err != nil {
		return "", fmt.Errorf("backup %s for rollback: %w", dstPath, err)
	}
	return backupPath, nil
}

func (w *Worker) maybeTranscodeStagedAudio(ctx context.Context, localSrc string, hyg HygieneConfig) (string, error) {
	mode := NormalizeOnDiskTranscodeMode(hyg.OnDiskTranscode)
	if mode == TranscodeModeOff {
		return localSrc, nil
	}
	inTagsPre, _ := w.tagger.ReadTags(ctx, localSrc)
	ffmpegBin := "ffmpeg"
	if w.tagger != nil {
		if ffBackend, ok := w.tagger.Backend().(*FFmpegTagBackend); ok && strings.TrimSpace(ffBackend.FFmpegBin) != "" {
			ffmpegBin = ffBackend.FFmpegBin
		}
	}
	return TranscodeStagedAudio(ctx, ffmpegBin, localSrc, mode, inTagsPre, w.guard)
}

func (w *Worker) promoteStagedTrackInternal(ctx context.Context, localSrc string, rel domain.Release, track domain.TrackManifest, albumDirOverride string, multiDisc bool, usedDst map[string]bool, hygOpts HygieneOptions, forceReplace bool, rollbackBackups *[]rollbackEntry) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	musicRoot, stagingRoot, quarantineDir := w.dirs()
	if err := w.checkAcquisitionDiskSpace(stagingRoot, musicRoot); err != nil {
		return "", false, err
	}
	if staged, copied, err := w.ensureStagedCopy(localSrc); err != nil {
		return "", false, err
	} else if copied {
		localSrc = staged
		defer func() { w.removeWritableFile(localSrc, stagingRoot) }()
	}
	if err := w.validateAndTagStaged(ctx, localSrc, rel, track, quarantineDir); err != nil {
		return "", false, err
	}
	hyg := w.loadHygieneConfig(ctx)
	transcodedPath, tErr := w.maybeTranscodeStagedAudio(ctx, localSrc, hyg)
	if tErr != nil {
		return "", false, tErr
	}
	localSrc = transcodedPath
	dstPath := w.computePromotedTrackPath(ctx, localSrc, musicRoot, rel, track, albumDirOverride, multiDisc, usedDst)

	if w.scanner != nil {
		unlockScan := w.scanner.RLockMutation()
		defer unlockScan()
	}
	unlockAlbum := w.lockAlbumDir(filepath.Dir(dstPath))
	defer unlockAlbum()
	if err := ctx.Err(); err != nil {
		return "", false, err
	}

	profile := w.liveQualityProfile(ctx)
	if info, sErr := os.Stat(localSrc); sErr != nil || info.Size() == 0 {
		return "", false, fmt.Errorf("staged file missing or empty: %s", localSrc)
	}
	inTags, _ := w.tagger.ReadTags(ctx, localSrc)
	incomingTier := judge.ClassifyAdvertisedQuality(localSrc, inTags.BitrateKbps, inTags.BitDepth, inTags.SampleRate)
	inRank := judge.RankTier(incomingTier, profile)

	keeper, existedBefore, skip := w.checkExistingPromotionConflict(ctx, localSrc, dstPath, track, inTags, incomingTier, inRank, profile, forceReplace, stagingRoot, usedDst)
	if skip {
		domain.Debugf("promote: skipped src=%s (kept superior/locked %s)", localSrc, keeper)
		return keeper, false, nil
	}
	domain.Debugf("promote: src=%s -> dst=%s tier=%s overwrite=%t", localSrc, dstPath, incomingTier, existedBefore)

	backupPath, err := backupDestinationForOverwrite(dstPath, stagingRoot, existedBefore, rollbackBackups != nil)
	if err != nil {
		return "", false, err
	}
	moveFn := tagger.MoveFile
	if existedBefore {
		moveFn = tagger.MoveFileOverwrite
	}
	if err := moveFn(ctx, localSrc, dstPath, w.guard); err != nil {
		if backupPath != "" {
			_ = os.Remove(backupPath)
		}
		return "", false, err
	}
	if rollbackBackups != nil {
		*rollbackBackups = append(*rollbackBackups, rollbackEntry{
			dstPath:    dstPath,
			created:    !existedBefore,
			backupPath: backupPath,
			origPath:   dstPath,
		})
	}
	w.preserveUpgradeSidecarAndCleanup(ctx, dstPath, track, incomingTier, profile, forceReplace, stagingRoot, rollbackBackups)
	if reclaimed := reclaimCanonicalTrackPath(dstPath, w.guard); reclaimed != dstPath {
		if usedDst != nil {
			delete(usedDst, dstPath)
		}
		dstPath = reclaimed
		if rollbackBackups != nil && len(*rollbackBackups) > 0 {
			(*rollbackBackups)[len(*rollbackBackups)-1].dstPath = dstPath
		}
	}
	if usedDst != nil {
		usedDst[dstPath] = true
	}
	if stagingRoot != "" {
		_ = tagger.CleanupEmptyDirs(filepath.Dir(localSrc), stagingRoot, w.guard)
	}
	if hygOpts.Tracks == nil && w.st.HasDB() {
		hygOpts.Tracks = w.st.Tracks()
	}
	w.mu.RLock()
	onHyg := w.onHygieneWrite
	w.mu.RUnlock()
	if onHyg != nil {
		onHyg()
	}
	if hErr := ApplyTrackHygieneWithOptions(ctx, dstPath, hyg, w.guard, w.tagger.Backend(), hygOpts); hErr != nil {
		log.Printf("WARN apply track hygiene on %s: %v", dstPath, hErr)
	}
	return dstPath, !existedBefore, nil
}

func (w *Worker) trySlskdRecordingAndPromote(ctx context.Context, p RecordingAcquirePayload, req matcher.TrackRequest, rel domain.Release, tr domain.TrackManifest) (string, string, error) {
	slskdCli, _, _ := w.liveClients()
	if slskdCli == nil {
		return "", "", nil
	}
	profile := w.liveQualityProfile(ctx)
	failedPeers := w.loadFailedPeers(ctx, p.WantedID)
	failedPeers = append(failedPeers, w.LoadCooldownPeers(ctx)...)
	tiers := slskd.BuildTrackSearchTiers(slskd.TrackSearchContext{
		ArtistName:    p.ArtistName,
		AlbumName:     p.AlbumName,
		TrackName:     p.Title,
		ArtistAliases: p.ArtistAliases,
		TitleAliases:  tr.Aliases,
		Compilation:   matcher.IsVariousArtists(p.ArtistName),
	})

	const maxRecordingQueries = 4
	queriesRun := 0
	sawPlainResponses := false
	searched := make(map[string]bool)
	var peer string
	for _, tier := range tiers {
		if tier.BroadFallback && sawPlainResponses {
			continue
		}
		for _, q := range tier.Queries {
			qKey := strings.ToLower(strings.TrimSpace(q))
			if qKey == "" || searched[qKey] {
				continue
			}
			if queriesRun >= maxRecordingQueries {
				return "", peer, nil
			}
			searched[qKey] = true
			queriesRun++
			search, err := slskdCli.SearchAndPoll(ctx, q, slskd.SearchOptions{BypassCache: p.ForceReplace})
			if err != nil {
				if isTransientSlskdErr(err) {
					w.reportSlskdBanOrDisconnect(err)
					return "", peer, err
				}
				continue
			}
			if !tier.BroadFallback && len(search.Responses) > 0 {
				sawPlainResponses = true
			}
			dstPath, chosenUser := w.tryRecordingSearchCandidates(ctx, p, slskdCli, req, rel, tr, profile, search.Responses, &failedPeers, &peer)
			if dstPath != "" {
				return dstPath, chosenUser, nil
			}
		}
	}
	return "", peer, nil
}

func (w *Worker) tryRecordingSearchCandidates(
	ctx context.Context,
	p RecordingAcquirePayload,
	slskdCli SlskdClient,
	req matcher.TrackRequest,
	rel domain.Release,
	tr domain.TrackManifest,
	profile judge.QualityProfile,
	responses []slskd.SearchResponse,
	failedPeers *[]string,
	lastPeer *string,
) (string, string) {
	for attempt := 0; attempt < 3; attempt++ {
		groups := slskd.GroupSearchResults(responses, *failedPeers)
		chosenUser, chosenFile, ok := selectSlskdRecordingCandidate(groups, req, profile, p.PreferredPeer, p.PreferredFilename)
		if !ok {
			return "", ""
		}
		localPath, transferID, dlOK := w.downloadSlskdRecordingCandidate(ctx, p.WantedID, slskdCli, chosenUser, chosenFile, failedPeers)
		*lastPeer = chosenUser
		if !dlOK {
			continue
		}
		dstPath, _, pErr := w.promoteStagedTrackInternal(ctx, localPath, rel, tr, domain.FirstNonEmpty(p.AlbumName, "Singles"), false, nil, HygieneOptions{SkipReplayGain: true}, p.ForceReplace, nil)
		if pErr == nil {
			var cleanedAt *time.Time
			if w.loadHygieneConfig(ctx).CleanupSlskdDownloads && transferID != "" {
				cleanupSlskdTransfers(ctx, slskdCli, chosenUser, []string{transferID})
				now := time.Now().UTC()
				cleanedAt = &now
			}
			w.recordSlskdTransferHistory(ctx, store.SlskdTransferHistoryRow{
				WantedID:         p.WantedID,
				Username:         chosenUser,
				RemoteFilename:   chosenFile.Filename,
				TransferID:       transferID,
				Status:           "imported",
				SourcePath:       localPath,
				FinalPath:        dstPath,
				ActualDurationMS: tr.DurationMS,
				CleanedAt:        cleanedAt,
			})
			w.RecordPeerOutcome(ctx, chosenUser, true, false, "")
			return dstPath, chosenUser
		}
		w.recordSlskdTransferHistory(ctx, store.SlskdTransferHistoryRow{
			WantedID:       p.WantedID,
			Username:       chosenUser,
			RemoteFilename: chosenFile.Filename,
			TransferID:     transferID,
			Status:         "failed",
			Reason:         pErr.Error(),
			SourcePath:     localPath,
		})
		*failedPeers = append(*failedPeers, chosenUser)
		w.recordCandidateFailure(ctx, p.WantedID, chosenUser, p.RecordingMBID, pErr, isQuarantineStageErr(pErr))
	}
	return "", ""
}

func selectSlskdRecordingCandidate(groups []slskd.FolderCandidate, req matcher.TrackRequest, profile judge.QualityProfile, prefPeer, prefFile string) (string, slskd.SearchFile, bool) {
	prefPeer = strings.TrimSpace(prefPeer)
	prefFile = strings.TrimSpace(prefFile)
	if prefPeer != "" {
		for _, g := range groups {
			if !strings.EqualFold(strings.TrimSpace(g.Username), prefPeer) {
				continue
			}
			for _, f := range g.Files {
				if matcher.IsAudioFile(f.Filename) && (prefFile == "" || strings.EqualFold(f.Filename, prefFile)) {
					return g.Username, f, true
				}
			}
		}
	}
	type candMeta struct {
		user string
		file slskd.SearchFile
	}
	var candidates []matcher.Candidate
	var metas []candMeta
	for _, g := range groups {
		for _, f := range g.Files {
			if !matcher.IsAudioFile(f.Filename) {
				continue
			}
			t := judge.ClassifyAdvertisedQuality(f.Filename, f.BitRate, f.BitDepth, f.SampleRate)
			if !judge.IsTierEligible(t, profile) {
				continue
			}
			candidates = append(candidates, slskd.CandidateFromSearchFile(g.Username, f))
			metas = append(metas, candMeta{user: g.Username, file: f})
		}
	}
	dec := matcher.DecideRecording(req, candidates, matcher.DefaultPolicy)
	if dec.Decision != matcher.DecisionSelectable || dec.SelectedIndex < 0 {
		return "", slskd.SearchFile{}, false
	}
	chosen := metas[dec.SelectedIndex]
	return chosen.user, chosen.file, true
}

type peerFairnessClient interface {
	AcquirePeer(ctx context.Context, username string) (func(), error)
}

func acquirePeerSlot(ctx context.Context, cli SlskdClient, user string) (func(), error) {
	if pfc, ok := cli.(peerFairnessClient); ok {
		return pfc.AcquirePeer(ctx, user)
	}
	return func() {}, nil
}

func (w *Worker) downloadSlskdRecordingCandidate(ctx context.Context, wantedID int64, slskdCli SlskdClient, user string, file slskd.SearchFile, failedPeers *[]string) (string, string, bool) {
	releasePeer, pErr := acquirePeerSlot(ctx, slskdCli, user)
	if pErr != nil {
		*failedPeers = append(*failedPeers, user)
		return "", "", false
	}
	defer releasePeer()
	enq, err := slskdCli.EnqueueBatch(ctx, user, []slskd.EnqueueFile{{Filename: file.Filename, Size: file.Size}})
	if err != nil || len(enq.Transfers) == 0 {
		if !isTransientSlskdErr(err) && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
			*failedPeers = append(*failedPeers, user)
			w.blacklistPeer(ctx, wantedID, user, err)
		}
		return "", "", false
	}
	transferID := enq.Transfers[0].ID
	if w.active != nil {
		w.active.TrackTransfers(ctx, wantedID, slskdCli, user, []string{transferID})
	}
	if _, err := slskdCli.WaitForTransfers(ctx, user, []string{transferID}); err != nil {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_ = slskdCli.DeleteTransfer(cleanCtx, user, transferID, true)
		cancel()
		w.recordSlskdTransferHistory(ctx, store.SlskdTransferHistoryRow{
			WantedID:       wantedID,
			Username:       user,
			RemoteFilename: file.Filename,
			TransferID:     transferID,
			Status:         "failed",
			Reason:         err.Error(),
		})
		if !isTransientSlskdErr(err) && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
			*failedPeers = append(*failedPeers, user)
			w.blacklistPeer(ctx, wantedID, user, err)
		}
		return "", "", false
	}
	if ctx.Err() != nil || (w.active != nil && w.active.IsCanceled(wantedID, 0)) {
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_ = slskdCli.DeleteTransfer(cleanCtx, user, transferID, true)
		cancel()
		return "", "", false
	}
	localPath, err := slskdCli.TranslatePath(file.Filename)
	if err != nil {
		*failedPeers = append(*failedPeers, user)
		w.blacklistPeer(ctx, wantedID, user, err)
		return "", "", false
	}
	return localPath, transferID, true
}

func (w *Worker) ensureStagedCopy(src string) (string, bool, error) {
	if ok, reason := w.acquisitionRootsWritable(); !ok {
		return "", false, fmt.Errorf("%w: %s", ErrRootsNotWritable, reason)
	}
	_, stagingRoot, _ := w.dirs()
	if strings.TrimSpace(stagingRoot) == "" {
		return src, false, nil
	}
	cleanSrc := filepath.Clean(src)
	cleanStage := filepath.Clean(stagingRoot)
	if cleanSrc == cleanStage || strings.HasPrefix(cleanSrc, cleanStage+string(filepath.Separator)) {
		return src, false, nil
	}
	stageDir := filepath.Join(cleanStage, "slskd-stage")
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return "", false, fmt.Errorf("create slskd stage dir: %w", err)
	}
	ext := filepath.Ext(cleanSrc)
	tmp, err := os.CreateTemp(stageDir, "stage-*"+ext)
	if err != nil {
		return "", false, fmt.Errorf("create staged copy: %w", err)
	}
	dst := tmp.Name()
	in, err := os.Open(cleanSrc)
	if err != nil && errors.Is(err, os.ErrNotExist) {
		// Brief settle wait in case the download dir is still flushing after slskd reported completion.
		time.Sleep(1 * time.Second)
		in, err = os.Open(cleanSrc)
	}
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(dst)
		return "", false, fmt.Errorf("open staged source: %w", err)
	}
	if _, err := io.Copy(tmp, in); err != nil {
		_ = in.Close()
		_ = tmp.Close()
		_ = os.Remove(dst)
		return "", false, fmt.Errorf("copy staged source: %w", err)
	}
	_ = in.Close()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(dst)
		return "", false, fmt.Errorf("close staged destination: %w", err)
	}
	return dst, true, nil
}

func (w *Worker) enrichRecordingPayloadFromMB(ctx context.Context, p *RecordingAcquirePayload) error {
	if p == nil || !domain.IsValidMBID(p.RecordingMBID) || w.mb == nil {
		return nil
	}
	if p.DurationMS > 0 && strings.TrimSpace(p.Title) != "" && strings.TrimSpace(p.ArtistName) != "" {
		return nil
	}
	rl, ok := w.mb.(RecordingLookup)
	if !ok {
		return nil
	}
	rec, err := rl.GetRecording(ctx, p.RecordingMBID)
	if err != nil {
		if strings.TrimSpace(p.ArtistName) != "" && strings.TrimSpace(p.Title) != "" {
			domain.Debugf("worker recording %s lookup returned 404/error (%v); proceeding with artist=%q title=%q", p.RecordingMBID, err, p.ArtistName, p.Title)
			return nil
		}
		return err
	}
	if strings.TrimSpace(rec.Title) == "" && strings.TrimSpace(rec.ArtistCredit) == "" {
		if strings.TrimSpace(p.ArtistName) != "" && strings.TrimSpace(p.Title) != "" {
			domain.Debugf("worker recording %s lookup returned empty metadata; proceeding with artist=%q title=%q", p.RecordingMBID, p.ArtistName, p.Title)
			return nil
		}
		return fmt.Errorf("musicbrainz recording %s returned empty metadata", p.RecordingMBID)
	}
	p.Title = domain.FirstNonEmpty(p.Title, rec.Title)
	p.ArtistName = domain.FirstNonEmpty(p.ArtistName, rec.ArtistCredit)
	if p.DurationMS <= 0 && rec.DurationMS > 0 {
		p.DurationMS = rec.DurationMS
	}
	return nil
}
