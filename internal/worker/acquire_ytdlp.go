package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

func (w *Worker) checkRecordingAcquirePrereqs(p RecordingAcquirePayload) error {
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
	if w.tagger == nil {
		return fmt.Errorf("tagger is nil")
	}
	slskdCli, ytCli, _ := w.liveClients()
	if slskdCli == nil && ytCli == nil {
		return ErrNoDownloaderConfigured
	}
	return nil
}

func (w *Worker) handleRecordingAcquire(ctx context.Context, p RecordingAcquirePayload) error {
	if err := w.checkRecordingAcquirePrereqs(p); err != nil {
		return err
	}
	if err := w.enrichRecordingPayloadFromMB(ctx, &p); err != nil {
		if _, deferMB := musicBrainzBreakerDeferUntil(err, time.Now().UTC()); deferMB || isTransientSlskdErr(err) {
			return err
		}
		w.markWantedFailed(ctx, p.WantedID, "", err)
		return err
	}
	if !p.ForceReplace && domain.IsValidMBID(p.RecordingMBID) {
		profile := w.liveQualityProfile(ctx)
		prefs := w.liveReleasePrefs(ctx)
		if existingPath, ok := w.findExistingTrackMeetingCutoff(ctx, p.RecordingMBID, p.DurationMS, profile); ok && (!prefs.PerReleaseDedupe || p.AlbumName == "") {
			return w.finalizeImported(ctx, p.WantedID, existingPath, nil)
		} else if ok && prefs.CrossReleaseCopy {
			copyRel := domain.Release{Title: domain.FirstNonEmpty(p.AlbumName, "Singles"), ArtistCredit: p.ArtistName}
			copyTr := domain.TrackManifest{Position: 1, DiscNumber: 1, RecordingMBID: p.RecordingMBID, Title: p.Title, ArtistCredit: p.ArtistName}
			if copied, cErr := w.copyExistingTracksIntoRelease(ctx, domain.Release{MBID: copyRel.MBID, Title: copyRel.Title, ArtistCredit: copyRel.ArtistCredit, Tracks: []domain.TrackManifest{copyTr}}, []string{existingPath}, w.loadHygieneConfig(ctx)); cErr == nil && len(copied) == 1 {
				return w.finalizeImported(ctx, p.WantedID, copied[0], nil)
			}
		}
	}
	req := matcher.TrackRequest{
		Title:         p.Title,
		AlbumName:     p.AlbumName,
		Artists:       []string{p.ArtistName},
		ArtistAliases: p.ArtistAliases,
		DurationMS:    p.DurationMS,
		RecordingMBID: p.RecordingMBID,
	}

	rel := domain.Release{
		Title:        domain.FirstNonEmpty(p.AlbumName, p.Title),
		ArtistCredit: p.ArtistName,
	}
	tr := domain.TrackManifest{
		DiscNumber:    1,
		Position:      1,
		RecordingMBID: p.RecordingMBID,
		Title:         p.Title,
		ArtistCredit:  p.ArtistName,
	}

	slskdCli, ytdlpCli, _ := w.liveClients()
	var peerUsed string
	if !p.PreferYtdlp && slskdCli != nil {
		var dstPath string
		var slskdErr error
		dstPath, peerUsed, slskdErr = w.trySlskdRecordingAndPromote(ctx, p, req, rel, tr)
		if dstPath != "" {
			return w.finalizeImported(ctx, p.WantedID, dstPath, []string{dstPath})
		}
		if slskdErr != nil && isTransientSlskdErr(slskdErr) {
			return slskdErr
		}
	}

	return w.acquireRecordingViaYtdlp(ctx, ytdlpCli, p, req, rel, tr, peerUsed)
}

func (w *Worker) acquireRecordingViaYtdlp(ctx context.Context, ytdlpCli YtdlpClient, p RecordingAcquirePayload, req matcher.TrackRequest, rel domain.Release, tr domain.TrackManifest, peerUsed string) error {
	if ytdlpCli == nil {
		err := fmt.Errorf("no slskd match and ytdlp client is nil for %s - %s", p.ArtistName, p.Title)
		w.markWantedFailed(ctx, p.WantedID, peerUsed, err)
		return err
	}
	_, stagingRoot, quarantineDir := w.dirs()
	outDir, mkErr := os.MkdirTemp(stagingRoot, "ytdlp-*")
	if mkErr != nil {
		outDir = filepath.Join(stagingRoot, fmt.Sprintf("ytdlp-%d", time.Now().UnixNano()))
	}
	defer os.RemoveAll(outDir)
	outcome, err := ytdlpCli.DownloadRecording(ctx, req, ytdlp.QueryContext{
		TrackName:     p.Title,
		ArtistName:    p.ArtistName,
		ArtistAliases: p.ArtistAliases,
	}, outDir)
	if err != nil {
		if !isYtdlpCooldownErr(err) {
			w.markWantedFailed(ctx, p.WantedID, peerUsed, err)
		}
		return err
	}
	if err := ytdlp.VerifyIdentity(outcome.Result, req); err != nil {
		_, _ = QuarantineArtifactGuarded(outcome.FilePath, quarantineDir, w.guard)
		idErr := fmt.Errorf("%w: %w", ErrIdentityConflict, err)
		w.markWantedFailed(ctx, p.WantedID, peerUsed, idErr)
		return idErr
	}
	if err := w.verifyYtdlpAcoustID(ctx, outcome.FilePath, p, quarantineDir); err != nil {
		w.markWantedFailed(ctx, p.WantedID, peerUsed, err)
		return err
	}
	if ctx.Err() != nil || (w.active != nil && w.active.IsCanceled(p.WantedID, 0)) {
		return context.Canceled
	}
	dstPath, _, err := w.promoteStagedTrackInternal(ctx, outcome.FilePath, rel, tr, domain.FirstNonEmpty(p.AlbumName, "Singles"), false, nil, HygieneOptions{SkipReplayGain: true}, p.ForceReplace, nil)
	if err != nil {
		if !isYtdlpCooldownErr(err) {
			w.markWantedFailed(ctx, p.WantedID, peerUsed, err)
		}
		return err
	}
	return w.finalizeImported(ctx, p.WantedID, dstPath, []string{dstPath})
}

func (w *Worker) acoustIDClient(ctx context.Context) *AcoustIDClient {
	w.mu.RLock()
	custom := w.acoustid
	key := strings.TrimSpace(w.cfg.AcoustIDAPIKey)
	fpcalc := strings.TrimSpace(w.cfg.FpcalcBin)
	secretKey := w.secretKey
	w.mu.RUnlock()
	if savedKey := w.loadSavedAcoustIDKey(ctx, secretKey); savedKey != "" {
		key = savedKey
	}
	if custom != nil && (key == "" || custom.APIKey == key) {
		return custom
	}
	if key == "" {
		return nil
	}
	cli := NewAcoustIDClient(key, fpcalc)
	if w.st != nil && w.st.HasDB() {
		cli.Budget = w.st.ProviderBudget()
	}
	w.mu.Lock()
	if w.acoustid == nil || (w.acoustid.APIKey != key && key != "") {
		w.acoustid = cli
	} else {
		cli = w.acoustid
	}
	w.mu.Unlock()
	return cli
}

func (w *Worker) loadSavedAcoustIDKey(ctx context.Context, secretKey []byte) string {
	if w.st == nil || !w.st.HasDB() {
		return ""
	}
	var saved struct {
		AcoustIDAPIKey string `json:"acoustid_api_key"`
	}
	if ok, _ := w.st.State().GetJSON(ctx, store.StateKeyDownloaderConfig, &saved); !ok {
		return ""
	}
	raw := strings.TrimSpace(saved.AcoustIDAPIKey)
	if raw == "" {
		return ""
	}
	if len(secretKey) == 32 {
		if dec, decErr := store.DecryptSecret(secretKey, raw); decErr == nil {
			return dec
		}
	}
	return raw
}

func (w *Worker) verifyYtdlpAcoustID(ctx context.Context, path string, p RecordingAcquirePayload, quarantineDir string) error {
	cli := w.acoustIDClient(ctx)
	if cli == nil {
		return nil
	}
	matches, err := cli.LookupFile(ctx, path)
	if err == nil && len(matches) > 0 {
		wantRec := domain.NormalizeMBID(p.RecordingMBID)
		artists := make([]string, 0, 1+len(p.ArtistAliases))
		if strings.TrimSpace(p.ArtistName) != "" {
			artists = append(artists, p.ArtistName)
		}
		artists = append(artists, p.ArtistAliases...)
		for _, m := range matches {
			if m.Score < 0.60 {
				continue
			}
			if wantRec != "" && domain.NormalizeMBID(m.RecordingMBID) == wantRec {
				return nil
			}
			if namesCompatible(m.Title, p.Title) && acArtistCompatible(m.Artist, artists) {
				return nil
			}
		}
		top := matches[0]
		if top.Score >= 0.80 && (strings.TrimSpace(top.Artist) != "" || strings.TrimSpace(top.Title) != "") {
			_, _ = QuarantineArtifactGuarded(path, quarantineDir, w.guard)
			return fmt.Errorf("%w: AcoustID identified %s - %s (score %.2f), expected %s - %s",
				ErrIdentityConflict, domain.FirstNonEmpty(top.Artist, "Unknown"), domain.FirstNonEmpty(top.Title, "Unknown"), top.Score, p.ArtistName, p.Title)
		}
	}
	return nil
}

func acArtistCompatible(candidate string, targets []string) bool {
	if strings.TrimSpace(candidate) == "" || len(targets) == 0 {
		return false
	}
	for _, t := range targets {
		if namesCompatible(candidate, t) {
			return true
		}
	}
	return false
}
