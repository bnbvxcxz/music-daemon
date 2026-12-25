package worker

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type rollbackEntry struct {
	dstPath    string
	created    bool
	backupPath string
	origPath   string
	lrcSrc     string
	lrcDst     string
}

func backupFileForRollback(src, stagingRoot string) (string, error) {
	tmpDir := strings.TrimSpace(stagingRoot)
	if tmpDir == "" {
		tmpDir = os.TempDir()
	}
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir rollback dir: %w", err)
	}
	tmp, err := tagger.CreateTempFile(tmpDir, ".md-rollback-")
	if err != nil {
		return "", fmt.Errorf("create rollback temp: %w", err)
	}
	dst := tmp.Name()
	in, err := os.Open(src)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(dst)
		return "", fmt.Errorf("open rollback src: %w", err)
	}
	if _, err := io.Copy(tmp, in); err != nil {
		_ = in.Close()
		_ = tmp.Close()
		_ = os.Remove(dst)
		return "", fmt.Errorf("copy rollback src: %w", err)
	}
	_ = in.Close()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(dst)
		return "", fmt.Errorf("close rollback temp: %w", err)
	}
	return dst, nil
}

func (w *Worker) rollbackCandidate(ctx context.Context, entries []rollbackEntry, musicRoot string) {
	for i := len(entries) - 1; i >= 0; i-- {
		ent := entries[i]
		if ent.lrcSrc != "" && ent.lrcDst != "" {
			w.moveSidecarLRC(ctx, ent.lrcDst, ent.lrcSrc)
		}
		if ent.backupPath != "" && ent.origPath != "" {
			if err := tagger.MoveFileOverwrite(ctx, ent.backupPath, ent.origPath, w.guard); err != nil {
				_ = os.Remove(ent.backupPath)
			}
			continue
		}
		if ent.created && ent.dstPath != "" {
			w.removeWritableFile(ent.dstPath, musicRoot)
		}
	}
}

func cleanupRollbackBackups(entries []rollbackEntry) {
	for _, ent := range entries {
		if ent.backupPath != "" {
			_ = os.Remove(ent.backupPath)
		}
	}
}

func (w *Worker) cleanupRollbackAndSuperseded(ctx context.Context, entries []rollbackEntry) {
	for _, ent := range entries {
		if ent.backupPath != "" {
			_ = os.Remove(ent.backupPath)
		}
		if ent.origPath != "" && w != nil && w.st != nil && w.st.HasDB() {
			if err := w.st.Tracks().DeleteTrackByPath(ctx, ent.origPath); err != nil {
				log.Printf("WARN acquire: delete superseded track %s: %v", ent.origPath, err)
			}
			if err := w.st.Tracks().DeleteTrackMetaByPaths(ctx, []string{ent.origPath}); err != nil {
				log.Printf("WARN acquire: delete superseded track meta %s: %v", ent.origPath, err)
			}
		}
	}
}

func (w *Worker) isTrackCutoffLocked(ctx context.Context, path, recordingMBID string) bool {
	if !w.st.HasDB() {
		return false
	}
	if strings.TrimSpace(path) != "" {
		if rows, err := w.st.Tracks().ListTracksByPaths(ctx, []string{path}); err == nil {
			for _, r := range rows {
				if r.IgnoreCutoff {
					return true
				}
			}
		}
	}
	if domain.IsValidMBID(recordingMBID) {
		if qRows, err := w.st.Tracks().ListTrackQualityByRecording(ctx, recordingMBID); err == nil {
			for _, qr := range qRows {
				if qr.IgnoreCutoff {
					return true
				}
			}
		}
	}
	return false
}

func (w *Worker) existingSuperiorSibling(ctx context.Context, dstPath string, track domain.TrackManifest, inRank int, profile judge.QualityProfile, forceReplace bool) (string, bool) {
	if forceReplace {
		return "", false
	}
	dir := filepath.Dir(dstPath)
	dstBase := strings.TrimSuffix(filepath.Base(dstPath), filepath.Ext(dstPath))
	for _, oldPath := range w.findSupersededSiblings(ctx, dir, dstPath, dstBase, track) {
		if _, err := os.Stat(oldPath); err != nil {
			continue
		}
		if w.isTrackCutoffLocked(ctx, oldPath, "") {
			return oldPath, true
		}
		var exTags tagger.AudioTags
		if w.tagger != nil {
			exTags, _ = w.tagger.ReadTags(ctx, oldPath)
		}
		exTier := judge.ClassifyAdvertisedQuality(oldPath, exTags.BitrateKbps, exTags.BitDepth, exTags.SampleRate)
		if judge.RankTier(exTier, profile) <= inRank {
			return oldPath, true
		}
	}
	return "", false
}

func (w *Worker) preserveUpgradeSidecarAndCleanup(ctx context.Context, dstPath string, track domain.TrackManifest, incomingTier judge.QualityTier, profile judge.QualityProfile, forceReplace bool, stagingRoot string, rollbackBackups *[]rollbackEntry) {
	dir := filepath.Dir(dstPath)
	dstBase := strings.TrimSuffix(filepath.Base(dstPath), filepath.Ext(dstPath))
	dstLRC := filepath.Join(dir, dstBase+".lrc")

	superseded := w.findSupersededSiblings(ctx, dir, dstPath, dstBase, track)
	if len(superseded) == 0 {
		return
	}
	inRank := judge.RankTier(incomingTier, profile)
	seen := make(map[string]bool, len(superseded))
	for _, oldPath := range superseded {
		if seen[oldPath] {
			continue
		}
		seen[oldPath] = true
		w.migrateSidecarAndDeleteOld(ctx, oldPath, dstLRC, inRank, profile, forceReplace, stagingRoot, rollbackBackups)
	}
}

func (w *Worker) findSupersededSiblings(ctx context.Context, dir, dstPath, dstBase string, track domain.TrackManifest) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var superseded []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		full := filepath.Join(dir, name)
		if full == dstPath || !matcher.IsAudioFile(name) {
			continue
		}
		base := strings.TrimSuffix(name, filepath.Ext(name))
		if strings.EqualFold(base, dstBase) {
			superseded = append(superseded, full)
		}
	}
	if w.st.HasDB() && domain.IsValidMBID(track.RecordingMBID) {
		if paths, qErr := w.st.Tracks().ListPathsByRecordingMBID(ctx, track.RecordingMBID); qErr == nil {
			for _, p := range paths {
				if p != "" && p != dstPath && filepath.Dir(p) == dir {
					superseded = append(superseded, p)
				}
			}
		}
	}
	return superseded
}

func (w *Worker) migrateSidecarAndDeleteOld(ctx context.Context, oldPath, dstLRC string, inRank int, profile judge.QualityProfile, forceReplace bool, stagingRoot string, rollbackBackups *[]rollbackEntry) {
	if _, err := os.Stat(oldPath); err != nil {
		return
	}
	if !forceReplace && w.isTrackCutoffLocked(ctx, oldPath, "") {
		return
	}
	var exTags tagger.AudioTags
	if w.tagger != nil {
		exTags, _ = w.tagger.ReadTags(ctx, oldPath)
	}
	exTier := judge.ClassifyAdvertisedQuality(oldPath, exTags.BitrateKbps, exTags.BitDepth, exTags.SampleRate)
	if !forceReplace && judge.RankTier(exTier, profile) <= inRank {
		return
	}
	if w.guard == nil {
		return
	}
	if _, gErr := w.guard.AssertWritablePath(oldPath); gErr != nil {
		return
	}
	var backupPath string
	if rollbackBackups != nil {
		var bErr error
		backupPath, bErr = backupFileForRollback(oldPath, stagingRoot)
		if bErr != nil {
			log.Printf("WARN acquire: rollback backup failed for %s, keeping old file: %v", oldPath, bErr)
			return
		}
	}
	if os.Remove(oldPath) != nil {
		if backupPath != "" {
			_ = os.Remove(backupPath)
		}
		return
	}
	oldLRC := strings.TrimSuffix(oldPath, filepath.Ext(oldPath)) + ".lrc"
	movedLRC := w.moveSidecarLRC(ctx, oldLRC, dstLRC)
	if rollbackBackups != nil {
		ent := rollbackEntry{backupPath: backupPath, origPath: oldPath}
		if movedLRC {
			ent.lrcSrc = oldLRC
			ent.lrcDst = dstLRC
		}
		*rollbackBackups = append(*rollbackBackups, ent)
		return
	}
	if w.st.HasDB() {
		if err := w.st.Tracks().DeleteTrackByPath(ctx, oldPath); err != nil {
			log.Printf("WARN acquire: delete superseded track %s: %v", oldPath, err)
		}
		if err := w.st.Tracks().DeleteTrackMetaByPaths(ctx, []string{oldPath}); err != nil {
			log.Printf("WARN acquire: delete superseded track meta %s: %v", oldPath, err)
		}
	}
}

func (w *Worker) moveSidecarLRC(ctx context.Context, oldLRC, dstLRC string) bool {
	if _, err := os.Stat(oldLRC); err != nil {
		return false
	}
	if _, dstErr := os.Stat(dstLRC); !os.IsNotExist(dstErr) {
		return false
	}
	if w.guard == nil {
		if data, rErr := os.ReadFile(oldLRC); rErr == nil {
			if tagger.AtomicWriteFile(ctx, dstLRC, data, 0o644, nil) == nil {
				_ = os.Remove(oldLRC)
				return true
			}
		}
		return false
	}
	return tagger.MoveFile(ctx, oldLRC, dstLRC, w.guard) == nil
}
