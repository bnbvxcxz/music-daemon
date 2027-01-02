package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func (b *StoreBackend) albumRefPaths(ctx context.Context, ref domain.AlbumRef) ([]string, error) {
	ref = ref.Normalized()
	if ref.LocalKey == "" && ref.TrackID == 0 && domain.IsValidMBID(ref.ReleaseMBID) {
		return b.releaseTrackPaths(ctx, ref.ReleaseMBID)
	}
	detail, err := b.GetLocalAlbumDetail(ctx, ref)
	if err != nil {
		if domain.IsValidMBID(ref.ReleaseMBID) {
			return b.releaseTrackPaths(ctx, ref.ReleaseMBID)
		}
		return nil, err
	}
	var paths []string
	for _, tr := range detail.Tracks {
		if tr.Path != "" {
			paths = append(paths, tr.Path)
		}
	}
	return paths, nil
}

// UpdateAlbumTags implements UpdateAlbumTags for both MusicBrainz releases and local albums.
func (b *StoreBackend) UpdateAlbumTags(ctx context.Context, ref domain.AlbumRef, upd AlbumTagUpdate) error {
	paths, err := b.albumRefPaths(ctx, ref)
	if err != nil {
		return err
	}
	if err := b.UpdateAlbumTagsForPaths(ctx, paths, upd); err != nil {
		return err
	}
	if b.st != nil && b.st.HasDB() && domain.IsValidMBID(ref.ReleaseMBID) && (upd.Title != "" || upd.AlbumArtist != "") {
		b.ensureReleaseRow(ctx, ref.ReleaseMBID, "", upd.Title, upd.AlbumArtist)
	}
	return nil
}

// UpdateAlbumTagsForPaths updates tags across the specified album track paths.
func (b *StoreBackend) UpdateAlbumTagsForPaths(ctx context.Context, paths []string, upd AlbumTagUpdate) error {
	if len(paths) == 0 {
		return nil
	}
	var writable, readOnly []string
	for _, p := range paths {
		if b.guard != nil {
			if ro, rErr := b.guard.IsReadOnlyPath(p); rErr == nil && ro {
				readOnly = append(readOnly, p)
				continue
			}
		}
		writable = append(writable, p)
	}
	if len(writable) == 0 {
		return tagger.ErrReadOnlyPath
	}

	patch := tagger.TagPatch{}
	if upd.Title != "" {
		patch.Album = &upd.Title
	}
	if upd.AlbumArtist != "" {
		patch.AlbumArtist = &upd.AlbumArtist
	}
	if upd.Date != "" {
		patch.Date = &upd.Date
	}
	if upd.OriginalDate != "" {
		patch.OriginalDate = &upd.OriginalDate
	}
	if upd.ClearLabel {
		emptySlice := []string{}
		patch.Label = &emptySlice
	} else if upd.Label != "" {
		lbl := []string{upd.Label}
		patch.Label = &lbl
	}
	if upd.CatalogNumber != "" {
		cat := []string{upd.CatalogNumber}
		patch.CatalogNumber = &cat
	}
	if upd.ClearBarcode {
		empty := ""
		patch.Barcode = &empty
	} else if upd.Barcode != "" {
		patch.Barcode = &upd.Barcode
	}
	if upd.ReleaseType != "" {
		patch.ReleaseType = &upd.ReleaseType
	}
	if upd.TotalDiscs > 0 {
		patch.DiscTotal = &upd.TotalDiscs
	}

	if b.tagBackend == nil {
		return fmt.Errorf("tag backend is not configured")
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	var written []string
	var writeErrs []error
	for _, p := range writable {
		prev, _ := b.tagBackend.ReadTags(ctx, p)
		diff, err := tgr.ApplyTags(ctx, p, patch, tagger.ApplyOptions{})
		if err != nil {
			writeErrs = append(writeErrs, fmt.Errorf("%s: %w", filepath.Base(p), err))
			continue
		}
		written = append(written, p)
		if !diff.IsEmpty() {
			b.recordTagAudit(ctx, b.st, "tag_write", p, "album tag update", prev)
		}
	}
	if len(written) > 0 {
		if dbErr := b.persistAlbumTagUpdatesDB(ctx, written, upd); dbErr != nil {
			writeErrs = append(writeErrs, dbErr)
		}
		b.InvalidateLibraryCache()
		b.triggerSubsonicScan(ctx)
	}
	if len(writeErrs) > 0 {
		return fmt.Errorf("updated %d of %d writable track(s); %w", len(written), len(writable), errors.Join(writeErrs...))
	}
	if len(readOnly) > 0 {
		return fmt.Errorf("updated %d writable track(s); skipped %d read-only path(s)", len(written), len(readOnly))
	}
	return nil
}

func (b *StoreBackend) persistAlbumTagUpdatesDB(ctx context.Context, paths []string, upd AlbumTagUpdate) error {
	if b.st == nil || !b.st.HasDB() || len(paths) == 0 {
		return nil
	}
	var year int
	if len(upd.Date) >= 4 {
		if y, err := strconv.Atoi(upd.Date[:4]); err == nil && y > 0 {
			year = y
		}
	}
	return b.st.InTx(ctx, "edit_album tx", func(txSt *store.Store) error {
		for _, p := range paths {
			if upd.Title != "" {
				if err := txSt.Tracks().UpdateTrackAlbumTitleByPath(ctx, p, upd.Title); err != nil {
					return err
				}
			}
			if upd.AlbumArtist != "" || year > 0 {
				if err := txSt.Tracks().UpsertTrackMetaBatchEdit(ctx, p, upd.AlbumArtist, "", year); err != nil {
					return err
				}
			}
		}
		return txSt.Tracks().RefreshLibrarySummaries(ctx)
	})
}

// MatchAlbum implements MatchAlbum.
func (b *StoreBackend) MatchAlbum(ctx context.Context, currentReleaseMBID, newReleaseMBID string) error {
	paths, err := b.releaseTrackPaths(ctx, currentReleaseMBID)
	if err != nil {
		return err
	}
	return b.matchAlbumPathsToRelease(ctx, paths, newReleaseMBID)
}

// MatchAlbumAsync queues MatchAlbum in a tracked background goroutine without blocking HTTP handlers.
func (b *StoreBackend) MatchAlbumAsync(ctx context.Context, currentReleaseMBID, newReleaseMBID string) error {
	paths, err := b.releaseTrackPaths(ctx, currentReleaseMBID)
	if err != nil {
		return err
	}
	normTarget, err := b.validateAlbumMatchTarget(paths, newReleaseMBID)
	if err != nil {
		return err
	}
	return b.runMatchAlbumAsync(ctx, paths, normTarget, "match_album "+currentReleaseMBID)
}

// MatchLocalAlbum matches an untagged local album and its individual tracks to a MusicBrainz release.
func (b *StoreBackend) MatchLocalAlbum(ctx context.Context, ref domain.AlbumRef, newReleaseMBID string) error {
	paths, err := b.albumRefPaths(ctx, ref)
	if err != nil {
		return err
	}
	return b.matchAlbumPathsToRelease(ctx, paths, newReleaseMBID)
}

// MatchLocalAlbumAsync queues MatchLocalAlbum in a tracked background goroutine without blocking HTTP handlers.
func (b *StoreBackend) MatchLocalAlbumAsync(ctx context.Context, ref domain.AlbumRef, newReleaseMBID string) error {
	paths, err := b.albumRefPaths(ctx, ref)
	if err != nil {
		return err
	}
	normTarget, err := b.validateAlbumMatchTarget(paths, newReleaseMBID)
	if err != nil {
		return err
	}
	return b.runMatchAlbumAsync(ctx, paths, normTarget, fmt.Sprintf("match_local_album %+v", ref))
}

func (b *StoreBackend) validateAlbumMatchTarget(paths []string, newReleaseMBID string) (string, error) {
	norm := domain.NormalizeMBID(newReleaseMBID)
	if !domain.IsValidMBID(norm) {
		return "", fmt.Errorf("invalid target release MBID")
	}
	if len(paths) == 0 {
		return "", fmt.Errorf("no owned tracks found for album")
	}
	if b.guard != nil {
		anyWritable := false
		for _, p := range paths {
			if ro, err := b.guard.IsReadOnlyPath(p); err != nil || !ro {
				anyWritable = true
				break
			}
		}
		if !anyWritable {
			return "", tagger.ErrReadOnlyPath
		}
	}
	return norm, nil
}

func (b *StoreBackend) runMatchAlbumAsync(ctx context.Context, paths []string, normTarget, label string) error {
	if b.queue == nil {
		return fmt.Errorf("job queue is not configured")
	}
	payload := worker.ManualAlbumMatchPayload{
		TargetReleaseMBID: normTarget,
		Paths:             append([]string(nil), paths...),
		Source:            "manual",
	}
	if _, err := b.queue.EnqueueIdempotent(ctx, worker.JobKindManualAlbumMatch, payload, "target_release_mbid", normTarget, time.Now().UTC()); err != nil {
		return fmt.Errorf("enqueue manual album match: %w", err)
	}
	log.Printf("%s: enqueued manual_album_match target=%s tracks=%d", label, normTarget, len(paths))
	return nil
}

// MatchAlbumPathsToRelease executes a manual album match against MusicBrainz for the given file paths.
func (b *StoreBackend) MatchAlbumPathsToRelease(ctx context.Context, paths []string, newReleaseMBID string) error {
	return b.matchAlbumPathsToRelease(ctx, paths, newReleaseMBID)
}

func (b *StoreBackend) matchAlbumPathsToRelease(ctx context.Context, paths []string, newReleaseMBID string) error {
	newReleaseMBID = domain.NormalizeMBID(newReleaseMBID)
	var rel domain.Release
	if b.catalog != nil {
		rel, _ = b.catalog.GetRelease(ctx, newReleaseMBID)
	}
	if rel.MBID == "" {
		rel.MBID = newReleaseMBID
	}

	if b.st != nil && b.st.HasDB() && len(paths) > 0 {
		b.ensureReleaseRow(ctx, newReleaseMBID, rel.ReleaseGroupMBID, rel.Title, rel.ArtistCredit)
	}

	tgr := tagger.New(b.guard, b.tagBackend)
	usedTracks := make(map[int]bool, len(rel.Tracks))
	for _, p := range paths {
		if err := b.matchAndSyncOneAlbumPath(ctx, tgr, p, newReleaseMBID, rel, usedTracks); err != nil {
			return err
		}
	}
	if len(paths) > 0 {
		if b.st != nil && b.st.HasDB() {
			_ = b.st.Tracks().RefreshLibrarySummaries(ctx)
		}
		b.triggerSubsonicScan(ctx)
	}
	return nil
}

func (b *StoreBackend) matchAndSyncOneAlbumPath(ctx context.Context, tgr *tagger.Tagger, path, newReleaseMBID string, rel domain.Release, usedTracks map[int]bool) error {
	var trRow store.LibraryTrackRow
	var hasRow bool
	if b.st != nil && b.st.HasDB() {
		trRow, hasRow, _ = b.st.Tracks().GetTrackByPath(ctx, path)
	}
	matchedTrack, hasTrackMatch := matchLocalTrackToReleaseManifest(trRow, rel.Tracks, usedTracks)
	ro, err := b.guard.IsReadOnlyPath(path)
	if err != nil {
		return err
	}
	var prev tagger.AudioTags
	hasTagDiff := false
	if !ro && b.tagBackend != nil {
		patch := buildAlbumMatchPatch(newReleaseMBID, rel, matchedTrack, hasTrackMatch)
		prev, _ = b.tagBackend.ReadTags(ctx, path)
		diff, err := tgr.ApplyTags(ctx, path, patch, tagger.ApplyOptions{})
		if err != nil {
			return err
		}
		hasTagDiff = !diff.IsEmpty()
	}
	return b.st.InTx(ctx, "match_album tx", func(txSt *store.Store) error {
		if err := b.syncMatchedTrackDB(ctx, txSt, path, newReleaseMBID, rel, trRow, matchedTrack, hasRow && hasTrackMatch); err != nil {
			return err
		}
		if hasTagDiff {
			b.recordTagAudit(ctx, txSt, "tag_write", path, "album match to MusicBrainz", prev)
		}
		return nil
	})
}

func (b *StoreBackend) syncMatchedTrackDB(ctx context.Context, txSt *store.Store, path, newReleaseMBID string, rel domain.Release, trRow store.LibraryTrackRow, matchedTrack domain.TrackManifest, matchTrack bool) error {
	if txSt == nil || !txSt.HasDB() {
		return nil
	}
	if err := txSt.Tracks().UpdateTrackReleaseAndGroupMBIDByPath(ctx, path, newReleaseMBID, rel.ReleaseGroupMBID); err != nil {
		return err
	}
	if rel.Title != "" {
		if err := txSt.Tracks().UpdateTrackAlbumTitleByPath(ctx, path, rel.Title); err != nil {
			return err
		}
	}
	if rel.ArtistCredit != "" {
		if err := txSt.Tracks().UpsertTrackAlbumArtist(ctx, path, rel.ArtistCredit); err != nil {
			return err
		}
	}
	albumArtistMBID := firstValidMBID(rel.ArtistMBIDs)
	var trackArtistMBID string
	if matchTrack {
		if err := txSt.Tracks().MatchTrackMBIDs(ctx, trRow.ID, matchedTrack.RecordingMBID, newReleaseMBID); err != nil {
			return err
		}
		if err := txSt.Tracks().UpdateTrackPartialTags(ctx, trRow.ID, matchedTrack.Title, matchedTrack.ArtistCredit, matchedTrack.RecordingMBID, matchedTrack.Position, matchedTrack.DiscNumber); err != nil {
			return err
		}
		trackArtistMBID = firstValidMBID(matchedTrack.ArtistMBIDs)
	}
	if trackArtistMBID == "" && !matcher.IsVariousArtists(rel.ArtistCredit) {
		trackArtistMBID = albumArtistMBID
	}
	if trackArtistMBID != "" || albumArtistMBID != "" {
		if err := txSt.Tracks().UpsertTrackArtistMBIDs(ctx, path, trackArtistMBID, albumArtistMBID); err != nil {
			return err
		}
	}
	return nil
}

func firstValidMBID(mbids []string) string {
	for _, raw := range mbids {
		norm := domain.NormalizeMBID(raw)
		if domain.IsValidMBID(norm) {
			return norm
		}
	}
	return ""
}

func buildAlbumMatchPatch(relMBID string, rel domain.Release, matched domain.TrackManifest, hasTrack bool) tagger.TagPatch {
	if hasTrack {
		patch := tagger.PlanReleaseTags(rel, matched, nil)
		if domain.IsValidMBID(relMBID) {
			norm := domain.NormalizeMBID(relMBID)
			patch.ReleaseMBID = &norm
		}
		return patch
	}
	patch := tagger.PlanReleaseTags(rel, domain.TrackManifest{}, nil)
	if domain.IsValidMBID(relMBID) {
		norm := domain.NormalizeMBID(relMBID)
		patch.ReleaseMBID = &norm
	}
	// Without a matched track manifest, do not overwrite track-level number/disc/artist fields.
	patch.TrackNumber = nil
	patch.DiscNumber = nil
	patch.Artist = nil
	patch.Artists = nil
	patch.ArtistMBIDs = nil
	return patch
}

func matchLocalTrackToReleaseManifest(tr store.LibraryTrackRow, candidates []domain.TrackManifest, used map[int]bool) (domain.TrackManifest, bool) {
	if len(candidates) == 0 {
		return domain.TrackManifest{}, false
	}
	for i, c := range candidates {
		if used[i] || tr.TrackTitle == "" {
			continue
		}
		if matcher.MatchEquivalent(tr.TrackTitle, c.Title) {
			used[i] = true
			return c, true
		}
	}
	if tr.TrackNumber > 0 {
		wantDisc := max(1, tr.DiscNumber)
		for i, c := range candidates {
			if used[i] {
				continue
			}
			if max(1, c.DiscNumber) == wantDisc && c.Position == tr.TrackNumber {
				used[i] = true
				return c, true
			}
		}
	}
	return domain.TrackManifest{}, false
}

func (b *StoreBackend) releaseTrackPaths(ctx context.Context, releaseMBID string) ([]string, error) {
	if b.st == nil || !b.st.HasDB() {
		return nil, nil
	}
	paths, err := b.st.Tracks().ListPathsByReleaseMBID(ctx, releaseMBID)
	if err != nil || len(paths) > 0 {
		return paths, err
	}
	return b.st.Tracks().ListPathsByReleaseGroupMBID(ctx, releaseMBID)
}

// GenerateReleaseSeed implements GenerateReleaseSeed.
func (b *StoreBackend) GenerateReleaseSeed(ctx context.Context, releaseMBID string) (worker.TracklistSeed, error) {
	paths, err := b.releaseTrackPaths(ctx, releaseMBID)
	if err != nil {
		return worker.TracklistSeed{}, err
	}
	return worker.GenerateTracklistSeed(ctx, paths, b.tagBackend)
}

const primaryEditionStatePrefix = "mb_rg_primary:"

// GetPrimaryReleaseGroupEdition returns the designated primary release MBID for rgMBID, if any.
func (b *StoreBackend) GetPrimaryReleaseGroupEdition(ctx context.Context, rgMBID string) string {
	normRG := domain.NormalizeMBID(rgMBID)
	if !domain.IsValidMBID(normRG) {
		return ""
	}
	var rec struct {
		ReleaseMBID string `json:"release_mbid"`
	}
	if ok, _ := b.getStateJSON(ctx, primaryEditionStatePrefix+normRG, &rec); ok && domain.IsValidMBID(rec.ReleaseMBID) {
		return domain.NormalizeMBID(rec.ReleaseMBID)
	}
	return ""
}

// SetPrimaryReleaseGroupEdition persists the designated primary release MBID for rgMBID.
func (b *StoreBackend) SetPrimaryReleaseGroupEdition(ctx context.Context, rgMBID, releaseMBID string) error {
	normRG := domain.NormalizeMBID(rgMBID)
	normRel := domain.NormalizeMBID(releaseMBID)
	if !domain.IsValidMBID(normRG) || !domain.IsValidMBID(normRel) {
		return nil
	}
	return stateSet(ctx, b, primaryEditionStatePrefix+normRG, map[string]string{
		"release_mbid": normRel,
	})
}

// SwitchReleaseEdition implements SwitchReleaseEdition.
func (b *StoreBackend) SwitchReleaseEdition(ctx context.Context, currentReleaseMBID, newReleaseMBID string) error {
	if err := b.MatchAlbum(ctx, currentReleaseMBID, newReleaseMBID); err != nil {
		return err
	}
	normNew := domain.NormalizeMBID(newReleaseMBID)
	if b.catalog != nil {
		if rel, err := b.catalog.GetRelease(ctx, normNew); err == nil && domain.IsValidMBID(rel.ReleaseGroupMBID) {
			_ = b.SetPrimaryReleaseGroupEdition(ctx, rel.ReleaseGroupMBID, normNew)
			return nil
		}
	}
	if b.st != nil && b.st.HasDB() {
		if relRow, ok, err := b.st.Artists().GetRelease(ctx, normNew); err == nil && ok && domain.IsValidMBID(relRow.ReleaseGroupMBID) {
			_ = b.SetPrimaryReleaseGroupEdition(ctx, relRow.ReleaseGroupMBID, normNew)
		}
	}
	return nil
}

type stagedDeleteRecord struct {
	path    string
	payload worker.FileRestorePayload
	deleted bool
}

func (b *StoreBackend) persistReleaseDeleteDB(ctx context.Context, staged []stagedDeleteRecord, deletedPaths []string) error {
	if b.st == nil || !b.st.HasDB() || len(deletedPaths) == 0 {
		return nil
	}
	return b.st.InTx(ctx, "release_delete tx", func(txSt *store.Store) error {
		if err := txSt.Tracks().DeleteTracksByPaths(ctx, deletedPaths); err != nil {
			return err
		}
		if b.audit != nil {
			for _, sd := range staged {
				if sd.deleted {
					if _, err := b.audit.RecordWithStore(ctx, txSt, "release_delete", sd.path, "deleted release file", worker.UndoKindFileRestore, sd.payload); err != nil {
						return err
					}
				}
			}
		}
		return txSt.Tracks().RefreshLibrarySummaries(ctx)
	})
}

// DeleteRelease implements DeleteRelease.
func (b *StoreBackend) DeleteRelease(ctx context.Context, releaseMBID string) (int, error) {
	paths, err := b.releaseTrackPaths(ctx, releaseMBID)
	if err != nil || len(paths) == 0 {
		return 0, err
	}
	resolved := make([]string, 0, len(paths))
	for _, p := range paths {
		if b.guard == nil {
			resolved = append(resolved, p)
			continue
		}
		r, gErr := b.guard.AssertWritablePath(p)
		if gErr != nil {
			return 0, gErr
		}
		resolved = append(resolved, r)
	}
	stagingRoot := b.stagingRootForAudit(ctx)
	staged := make([]stagedDeleteRecord, 0, len(resolved))
	deletedPaths := make([]string, 0, len(resolved))
	for _, r := range resolved {
		payload, deleted, sErr := worker.StageDelete(ctx, r, stagingRoot, b.guard)
		if sErr != nil {
			restoreStagedDeletes(ctx, staged, b.guard)
			return 0, fmt.Errorf("remove track file %s: %w", r, sErr)
		}
		finalPath := r
		if deleted && payload.TargetPath != "" {
			finalPath = payload.TargetPath
		}
		staged = append(staged, stagedDeleteRecord{path: finalPath, payload: payload, deleted: deleted})
		deletedPaths = append(deletedPaths, finalPath)
	}
	if err := b.persistReleaseDeleteDB(ctx, staged, deletedPaths); err != nil {
		restoreStagedDeletes(ctx, staged, b.guard)
		return 0, err
	}
	b.diag.invalidateDups()
	if len(resolved) > 0 {
		b.triggerSubsonicScan(ctx)
	}
	return len(resolved), nil
}

func restoreStagedDeletes(ctx context.Context, staged []stagedDeleteRecord, guard *tagger.PathGuard) {
	for i := len(staged) - 1; i >= 0; i-- {
		ent := staged[i]
		if !ent.deleted || ent.payload.BackupPath == "" || ent.payload.TargetPath == "" {
			continue
		}
		if err := tagger.MoveFileOverwrite(ctx, ent.payload.BackupPath, ent.payload.TargetPath, guard); err != nil {
			log.Printf("WARN restore staged delete %s -> %s: %v", ent.payload.BackupPath, ent.payload.TargetPath, err)
		}
	}
}

// BackfillReleaseLyrics implements BackfillReleaseLyrics.
func (b *StoreBackend) BackfillReleaseLyrics(ctx context.Context, releaseMBID string) error {
	if b.queue == nil {
		return nil
	}
	paths, err := b.releaseTrackPaths(ctx, releaseMBID)
	if err != nil || len(paths) == 0 {
		return err
	}
	_, err = b.queue.Enqueue(ctx, worker.JobKindLyricsBackfill, worker.LyricsBackfillPayload{Paths: paths}, time.Now().UTC())
	return err
}

type mergedTrackUpdate struct {
	path    string
	discNum int
	prev    tagger.AudioTags
	hasDiff bool
}

func (b *StoreBackend) persistOneMergedTrackDB(ctx context.Context, txSt *store.Store, m mergedTrackUpdate, targetTitle, targetAlbumArtist, targetMBID string) error {
	if m.discNum > 0 {
		if err := txSt.Tracks().UpdateTrackDiscNumberByPath(ctx, m.path, m.discNum); err != nil {
			return err
		}
	}
	if targetTitle != "" {
		if err := txSt.Tracks().UpdateTrackAlbumTitleByPath(ctx, m.path, targetTitle); err != nil {
			return err
		}
	}
	if domain.IsValidMBID(targetMBID) {
		if err := txSt.Tracks().UpdateTrackReleaseMBIDByPath(ctx, m.path, targetMBID); err != nil {
			return err
		}
	}
	if targetAlbumArtist != "" {
		if err := txSt.Tracks().UpsertTrackAlbumArtist(ctx, m.path, targetAlbumArtist); err != nil {
			return err
		}
	}
	if m.hasDiff {
		detail := "merge album into " + targetTitle
		if m.discNum > 0 {
			detail = fmt.Sprintf("merge album (disc %d) into %s", m.discNum, targetTitle)
		}
		b.recordTagAudit(ctx, txSt, "tag_write", m.path, detail, m.prev)
	}
	return nil
}

func (b *StoreBackend) persistMergedTracksDB(ctx context.Context, txName string, merged []mergedTrackUpdate, targetTitle, targetAlbumArtist, targetMBID string) error {
	if len(merged) == 0 {
		return nil
	}
	return b.st.InTx(ctx, txName, func(txSt *store.Store) error {
		for _, m := range merged {
			if err := b.persistOneMergedTrackDB(ctx, txSt, m, targetTitle, targetAlbumArtist, targetMBID); err != nil {
				return err
			}
		}
		return txSt.Tracks().RefreshLibrarySummaries(ctx)
	})
}

// MergeAlbums merges multiple local albums into a single album, optionally assigning sequential disc numbers.
func (b *StoreBackend) MergeAlbums(ctx context.Context, albums []domain.AlbumRef, targetTitle, targetAlbumArtist, targetReleaseMBID string, autoDiscs bool) (int, error) {
	if autoDiscs {
		return b.mergeAlbumsAutoDiscs(ctx, albums, targetTitle, targetAlbumArtist, targetReleaseMBID)
	}
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	targetTitle = strings.TrimSpace(targetTitle)
	targetAlbumArtist = strings.TrimSpace(targetAlbumArtist)
	rawMBID := strings.TrimSpace(targetReleaseMBID)
	targetMBID := domain.NormalizeMBID(rawMBID)
	if rawMBID != "" && !domain.IsValidMBID(targetMBID) {
		return 0, fmt.Errorf("invalid target Release MBID %q", rawMBID)
	}
	if targetTitle == "" && !domain.IsValidMBID(targetMBID) {
		return 0, fmt.Errorf("target album title or Release MBID is required")
	}
	pathSet := make(map[string]bool)
	for _, ref := range albums {
		paths, err := b.albumRefPaths(ctx, ref)
		if err != nil {
			continue
		}
		for _, p := range paths {
			pathSet[p] = true
		}
	}
	if len(pathSet) == 0 {
		return 0, fmt.Errorf("no tracks found for selected albums")
	}
	if domain.IsValidMBID(targetMBID) {
		b.ensureReleaseRow(ctx, targetMBID, "", targetTitle, targetAlbumArtist)
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	merged := make([]mergedTrackUpdate, 0, len(pathSet))
	for p := range pathSet {
		ro, err := b.guard.IsReadOnlyPath(p)
		if err != nil {
			return len(merged), err
		}
		var prev tagger.AudioTags
		hasDiff := false
		if !ro && b.tagBackend != nil {
			patch := buildMergePatch(targetTitle, targetAlbumArtist, targetMBID)
			prev, _ = b.tagBackend.ReadTags(ctx, p)
			diff, err := tgr.ApplyTags(ctx, p, patch, tagger.ApplyOptions{})
			if err != nil {
				return len(merged), err
			}
			hasDiff = !diff.IsEmpty()
		}
		merged = append(merged, mergedTrackUpdate{path: p, prev: prev, hasDiff: hasDiff})
	}
	if err := b.persistMergedTracksDB(ctx, "merge_albums tx", merged, targetTitle, targetAlbumArtist, targetMBID); err != nil {
		return 0, err
	}
	if len(merged) > 0 {
		b.InvalidateCatalogCaches()
		b.triggerSubsonicScan(ctx)
	}
	b.recordAudit(ctx, "merge_albums", targetTitle, fmt.Sprintf("merged %d tracks into %s", len(merged), targetTitle))
	return len(merged), nil
}

func buildMergePatch(targetTitle, targetAlbumArtist, targetMBID string) tagger.TagPatch {
	patch := tagger.TagPatch{}
	if targetTitle != "" {
		patch.Album = &targetTitle
	}
	if targetAlbumArtist != "" {
		patch.AlbumArtist = &targetAlbumArtist
	}
	if domain.IsValidMBID(targetMBID) {
		patch.ReleaseMBID = &targetMBID
	}
	return patch
}

func (b *StoreBackend) collectBatchAlbumTargets(ctx context.Context, albums []domain.AlbumRef) (mbids, paths []string) {
	seenMBID := make(map[string]bool)
	seenPath := make(map[string]bool)
	for _, ref := range albums {
		ref = ref.Normalized()
		if domain.IsValidMBID(ref.ReleaseMBID) && !seenMBID[ref.ReleaseMBID] {
			seenMBID[ref.ReleaseMBID] = true
			mbids = append(mbids, ref.ReleaseMBID)
		} else if ref.TrackID > 0 {
			if tr, ok, err := b.st.Tracks().GetTrackByID(ctx, ref.TrackID); err == nil && ok {
				if m := domain.NormalizeMBID(tr.ReleaseMBID); domain.IsValidMBID(m) && !seenMBID[m] {
					seenMBID[m] = true
					mbids = append(mbids, m)
				}
			}
		}
		aps, _ := b.albumRefPaths(ctx, ref)
		for _, p := range aps {
			if !seenPath[p] {
				seenPath[p] = true
				paths = append(paths, p)
			}
		}
	}
	return mbids, paths
}

// BatchAlbumAction implements BatchAlbumAction.
func (b *StoreBackend) BatchAlbumAction(ctx context.Context, albums []domain.AlbumRef, action string) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	switch action {
	case "sync", "lyrics", "backfill_lyrics", "organize", "delete":
	default:
		return 0, fmt.Errorf("unknown batch album action %q", action)
	}
	if len(albums) == 0 {
		return 0, fmt.Errorf("select at least one album")
	}
	mbids, paths := b.collectBatchAlbumTargets(ctx, albums)
	count, failed := 0, 0
	var firstErr error
	recordErr := func(err error) {
		failed++
		if firstErr == nil {
			firstErr = err
		}
	}
	switch action {
	case "sync":
		for _, m := range mbids {
			if err := b.RefreshReleaseDetail(ctx, m); err != nil {
				recordErr(err)
			} else {
				count++
			}
		}
	case "lyrics", "backfill_lyrics":
		for _, m := range mbids {
			if err := b.BackfillReleaseLyrics(ctx, m); err != nil {
				recordErr(err)
			} else {
				count++
			}
		}
	case "organize":
		n, err := b.OrganizePaths(ctx, paths)
		if n > 0 {
			b.InvalidateCatalogCaches()
		}
		return n, err
	case "delete":
		for _, p := range paths {
			tid, err := b.st.Tracks().GetTrackIDByPath(ctx, p)
			if err != nil {
				recordErr(err)
				continue
			}
			if err := b.DeleteTrack(ctx, tid); err != nil {
				recordErr(err)
				continue
			}
			count++
		}
		if count > 0 {
			b.InvalidateCatalogCaches()
		}
	}
	return count, summarizeBatchFailure(action, count, failed, firstErr)
}

// MergePreview implements MergePreview.
func (b *StoreBackend) MergePreview(ctx context.Context, firstTrackIDs []int64, compareMBID string) (MergePreview, error) {
	if b.st == nil || !b.st.HasDB() {
		return MergePreview{}, fmt.Errorf("database unavailable")
	}
	var out MergePreview
	seenPath := make(map[string]bool)
	posMap := make(map[string][]string)

	for _, id := range firstTrackIDs {
		sum, ok := b.summarizeMergeAlbum(ctx, id, seenPath, posMap, &out)
		if !ok {
			continue
		}
		out.Albums = append(out.Albums, sum)
		if out.SuggestedTitle == "" {
			out.SuggestedTitle = sum.Title
		}
		if out.SuggestedArtist == "" {
			out.SuggestedArtist = sum.AlbumArtist
		}
		if out.SuggestedMBID == "" && sum.ReleaseMBID != "" {
			out.SuggestedMBID = sum.ReleaseMBID
		}
	}

	out.Collisions = collectMergeCollisions(posMap)
	b.populateMergeRemotePreview(ctx, compareMBID, &out)
	return out, nil
}

func (b *StoreBackend) loadMergeCardRows(ctx context.Context, firstTrackID int64) (string, []store.LibraryTrackRow, bool) {
	anchor, ok, err := b.st.Tracks().GetTrackByID(ctx, firstTrackID)
	if err != nil || !ok || anchor.Path == "" {
		return "", nil, false
	}
	albumDir := filepath.Dir(anchor.Path)
	dirRows, err := b.st.Tracks().ListTracksByFolderPrefix(ctx, albumDir)
	if err != nil {
		return "", nil, false
	}
	var cardRows []store.LibraryTrackRow
	for _, r := range dirRows {
		if filepath.Dir(r.Path) != albumDir {
			continue
		}
		if anchor.AlbumTitle != "" && r.AlbumTitle != "" && !strings.EqualFold(r.AlbumTitle, anchor.AlbumTitle) {
			continue
		}
		cardRows = append(cardRows, r)
	}
	if len(cardRows) == 0 {
		cardRows = append(cardRows, anchor)
	}
	return albumDir, cardRows, true
}

func (b *StoreBackend) summarizeMergeAlbum(ctx context.Context, firstTrackID int64, seenPath map[string]bool, posMap map[string][]string, out *MergePreview) (MergeAlbumSummary, bool) {
	albumDir, cardRows, ok := b.loadMergeCardRows(ctx, firstTrackID)
	if !ok {
		return MergeAlbumSummary{}, false
	}
	sum := MergeAlbumSummary{
		FirstTrackID: firstTrackID,
		FolderPath:   albumDir,
	}
	formats := make(map[string]bool)
	minDisc, maxDisc := 999, 0
	for _, row := range cardRows {
		p := row.Path
		sum.Title = domain.FirstNonEmpty(sum.Title, row.AlbumTitle)
		sum.AlbumArtist = domain.FirstNonEmpty(sum.AlbumArtist, row.AlbumArtist, row.ArtistCredit)
		sum.ReleaseMBID = domain.FirstNonEmpty(sum.ReleaseMBID, row.ReleaseMBID)
		if sum.Year == 0 && row.Year > 0 {
			sum.Year = row.Year
		}
		if ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(p), ".")); ext != "" {
			formats[ext] = true
		}
		sum.TrackCount++
		if row.ReadOnly {
			sum.ReadOnlyCnt++
		}
		d := max(1, row.DiscNumber)
		minDisc = min(minDisc, d)
		maxDisc = max(maxDisc, d)
		if !seenPath[p] {
			seenPath[p] = true
			out.TotalTracks++
			if row.ReadOnly {
				out.ReadOnlyTracks++
			}
			posKey := fmt.Sprintf("%d:%d", d, row.TrackNumber)
			posMap[posKey] = append(posMap[posKey], row.TrackTitle)
		}
	}
	sum.Format = joinSortedSet(formats, "/")
	sum.DiscRange = formatDiscRange(minDisc, maxDisc)
	return sum, sum.TrackCount > 0
}

func joinSortedSet(set map[string]bool, sep string) string {
	if len(set) == 0 {
		return ""
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, sep)
}

func formatDiscRange(minDisc, maxDisc int) string {
	if minDisc > maxDisc {
		return ""
	}
	if minDisc == maxDisc {
		return fmt.Sprintf("Disc %d", minDisc)
	}
	return fmt.Sprintf("Discs %d-%d", minDisc, maxDisc)
}

func collectMergeCollisions(posMap map[string][]string) []MergeCollision {
	var collisions []MergeCollision
	for k, titles := range posMap {
		if len(titles) <= 1 {
			continue
		}
		var d, t int
		_, _ = fmt.Sscanf(k, "%d:%d", &d, &t)
		collisions = append(collisions, MergeCollision{Disc: d, Track: t, Titles: titles})
	}
	sort.Slice(collisions, func(i, j int) bool {
		if collisions[i].Disc != collisions[j].Disc {
			return collisions[i].Disc < collisions[j].Disc
		}
		return collisions[i].Track < collisions[j].Track
	})
	return collisions
}

func (b *StoreBackend) populateMergeRemotePreview(ctx context.Context, compareMBID string, out *MergePreview) {
	cmpMBID := domain.NormalizeMBID(compareMBID)
	if cmpMBID == "" {
		cmpMBID = out.SuggestedMBID
	}
	if !domain.IsValidMBID(cmpMBID) {
		return
	}
	var cached domain.Release
	if ok, _ := b.getCachedStateJSON(ctx, "mb_release_cache:"+cmpMBID, 7*24*time.Hour, &cached); ok && cached.MBID != "" {
		out.RemoteTitle = cached.Title
		out.RemoteTracks = len(cached.Tracks)
		return
	}
	if rTitle, rCnt, ok, err := b.st.Artists().GetReleaseWithTrackCount(ctx, cmpMBID); err == nil && ok && rTitle != "" {
		out.RemoteTitle = rTitle
		out.RemoteTracks = rCnt
		return
	}
	if compareMBID != "" {
		out.RemoteNote = "Sync this release from its detail page to cache full MusicBrainz tracklist."
	}
}

func (b *StoreBackend) mergeAlbumsAutoDiscs(ctx context.Context, albums []domain.AlbumRef, targetTitle, targetAlbumArtist, targetReleaseMBID string) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	targetTitle = strings.TrimSpace(targetTitle)
	targetAlbumArtist = strings.TrimSpace(targetAlbumArtist)
	targetMBID := domain.NormalizeMBID(targetReleaseMBID)
	if targetTitle == "" && !domain.IsValidMBID(targetMBID) {
		return 0, fmt.Errorf("target album title or Release MBID is required")
	}
	if domain.IsValidMBID(targetMBID) {
		b.ensureReleaseRow(ctx, targetMBID, "", targetTitle, targetAlbumArtist)
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	var merged []mergedTrackUpdate
	seenPath := make(map[string]bool)
	for discIdx, ref := range albums {
		paths, err := b.albumRefPaths(ctx, ref)
		if err != nil {
			continue
		}
		discNum := discIdx + 1
		for _, p := range paths {
			if seenPath[p] {
				continue
			}
			seenPath[p] = true
			ro, _ := b.guard.IsReadOnlyPath(p)
			var prev tagger.AudioTags
			hasDiff := false
			if !ro && b.tagBackend != nil {
				patch := buildMergePatch(targetTitle, targetAlbumArtist, targetMBID)
				patch.DiscNumber = &discNum
				prev, _ = b.tagBackend.ReadTags(ctx, p)
				diff, err := tgr.ApplyTags(ctx, p, patch, tagger.ApplyOptions{})
				if err != nil {
					return len(merged), err
				}
				hasDiff = !diff.IsEmpty()
			}
			merged = append(merged, mergedTrackUpdate{path: p, discNum: discNum, prev: prev, hasDiff: hasDiff})
		}
	}
	if err := b.persistMergedTracksDB(ctx, "merge_auto_discs tx", merged, targetTitle, targetAlbumArtist, targetMBID); err != nil {
		return 0, err
	}
	if len(merged) > 0 {
		b.InvalidateCatalogCaches()
		b.triggerSubsonicScan(ctx)
	}
	b.recordAudit(ctx, "merge_albums", targetTitle, fmt.Sprintf("merged %d tracks (auto-discs) into %s", len(merged), targetTitle))
	return len(merged), nil
}

// UnmatchAlbum implements UnmatchAlbum.
func (b *StoreBackend) UnmatchAlbum(ctx context.Context, releaseMBID string) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	norm := domain.NormalizeMBID(releaseMBID)
	if !domain.IsValidMBID(norm) {
		return 0, fmt.Errorf("invalid release mbid")
	}
	rows, err := b.st.Tracks().ListTracksByReleaseMBID(ctx, norm)
	if err != nil {
		return 0, err
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	empty := ""
	updated := 0
	for _, it := range rows {
		var prev tagger.AudioTags
		hasDiff := false
		if !it.ReadOnly && b.tagBackend != nil {
			prev, _ = b.tagBackend.ReadTags(ctx, it.Path)
			diff, tErr := tgr.ApplyTags(ctx, it.Path, tagger.TagPatch{ReleaseMBID: &empty}, tagger.ApplyOptions{})
			if tErr == nil {
				hasDiff = !diff.IsEmpty()
			}
		}
		if txErr := b.st.InTx(ctx, "unmatch_album_track tx", func(txSt *store.Store) error {
			if err := txSt.Tracks().ClearTrackReleaseMBID(ctx, it.ID); err != nil {
				return err
			}
			if hasDiff {
				b.recordTagAudit(ctx, txSt, "tag_write", it.Path, "unmatched release_mbid "+norm, prev)
			}
			return nil
		}); txErr != nil {
			return updated, txErr
		}
		updated++
	}
	if updated > 0 {
		if rErr := b.st.Tracks().RefreshLibrarySummaries(ctx); rErr != nil {
			return updated, rErr
		}
	}
	b.recordAudit(ctx, "unmatch_album", norm, fmt.Sprintf("cleared release_mbid on %d tracks", updated))
	if updated > 0 {
		b.triggerSubsonicScan(ctx)
	}
	return updated, nil
}

// OrganizePaths reorganizes the specified track files according to path rules.
func (b *StoreBackend) OrganizePaths(ctx context.Context, paths []string) (int, error) {
	if len(paths) == 0 {
		return 0, nil
	}
	plan, err := b.PreviewOrganize(ctx)
	if err != nil {
		return 0, err
	}
	wanted := make(map[string]bool, len(paths))
	for _, p := range paths {
		wanted[filepath.Clean(p)] = true
	}
	var filtered tagger.OrganizePlan
	for _, act := range plan.Actions {
		if act.Status == "move" && wanted[filepath.Clean(act.Src)] {
			filtered.Actions = append(filtered.Actions, act)
		}
	}
	if len(filtered.Actions) == 0 {
		return 0, nil
	}
	if b.scanner != nil {
		unlockScan := b.scanner.RLockMutation()
		defer unlockScan()
	}
	moved, err := tagger.ExecuteOrganize(ctx, filtered, b.guard)
	var dbErr error
	if moved > 0 {
		dbErr = b.recordOrganizeDBUpdates(ctx, filtered.Actions)
		b.triggerSubsonicScan(ctx)
	}
	return moved, errors.Join(err, dbErr)
}

func (b *StoreBackend) recordOrganizeDBUpdates(ctx context.Context, actions []tagger.OrganizeAction) error {
	if b.st == nil || !b.st.HasDB() {
		return nil
	}
	var dbErrs []error
	updated := 0
	for _, act := range actions {
		if _, statErr := os.Stat(act.Dst); statErr != nil {
			continue
		}
		if uErr := b.st.Tracks().UpdateTrackPathByOldPath(ctx, act.Src, act.Dst); uErr != nil {
			dbErrs = append(dbErrs, fmt.Errorf("update track path %s -> %s: %w", act.Src, act.Dst, uErr))
		} else {
			updated++
		}
		if mErr := b.st.Tracks().UpdateTrackMetaPath(ctx, act.Src, act.Dst); mErr != nil {
			dbErrs = append(dbErrs, fmt.Errorf("update track meta path %s -> %s: %w", act.Src, act.Dst, mErr))
		}
		if b.audit != nil {
			hash, _ := worker.FileSHA256(act.Dst)
			if _, aErr := b.audit.Record(ctx, "organize_move", act.Dst, "moved from "+act.Src, worker.UndoKindMoveBack, worker.MoveBackPayload{
				CurrentPath:    act.Dst,
				OriginalPath:   act.Src,
				ExpectedSHA256: hash,
			}); aErr != nil {
				log.Printf("WARN audit record failed action=organize_move target=%s: %v", act.Dst, aErr)
			}
		}
	}
	if updated > 0 {
		if rErr := b.st.Tracks().RefreshLibrarySummaries(ctx); rErr != nil {
			dbErrs = append(dbErrs, rErr)
		}
	}
	return errors.Join(dbErrs...)
}

// GrabMissingReleaseTracks implements GrabMissingReleaseTracks.
func (b *StoreBackend) GrabMissingReleaseTracks(ctx context.Context, releaseMBID string) (int, error) {
	mbid := domain.NormalizeMBID(releaseMBID)
	if !domain.IsValidMBID(mbid) {
		return 0, fmt.Errorf("invalid release mbid")
	}
	detail, err := b.GetReleaseDetail(ctx, mbid)
	if err != nil {
		return 0, err
	}
	queued := 0
	for _, tr := range detail.Tracks {
		if tr.Owned || !domain.IsValidMBID(tr.RecordingMBID) {
			continue
		}
		artist := domain.FirstNonEmpty(tr.ArtistCredit, detail.Release.ArtistCredit, "Unknown Artist")
		if _, err := b.AddWanted(ctx, domain.WantedKindRecording, tr.RecordingMBID, artist, tr.Title); err == nil {
			queued++
		}
	}
	if queued == 0 {
		hasMissing := false
		for _, tr := range detail.Tracks {
			if !tr.Owned {
				hasMissing = true
				break
			}
		}
		if hasMissing || len(detail.Tracks) == 0 {
			if _, err := b.AddWanted(ctx, domain.WantedKindRelease, mbid, domain.FirstNonEmpty(detail.Release.ArtistCredit, "Unknown Artist"), domain.FirstNonEmpty(detail.Release.Title, mbid)); err == nil {
				queued = 1
			}
		}
	}
	return queued, nil
}

// ReassignReleaseTracks implements ReassignReleaseTracks.
func (b *StoreBackend) ReassignReleaseTracks(ctx context.Context, releaseMBID string, assignments []TrackAssignment) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	relMBID := domain.NormalizeMBID(releaseMBID)
	updated := 0
	for _, a := range assignments {
		didUpdate, err := b.reassignSingleTrack(ctx, relMBID, a)
		if err != nil {
			return updated, err
		}
		if didUpdate {
			updated++
		}
	}
	if updated > 0 {
		b.triggerSubsonicScan(ctx)
	}
	return updated, nil
}

func (b *StoreBackend) reassignSingleTrack(ctx context.Context, relMBID string, a TrackAssignment) (bool, error) {
	var p string
	switch {
	case a.TrackID > 0:
		var err error
		p, err = b.trackPathByID(ctx, a.TrackID)
		if err != nil {
			return false, err
		}
	case strings.TrimSpace(a.Path) != "":
		p = filepath.Clean(strings.TrimSpace(a.Path))
	default:
		return false, nil
	}
	if b.guard != nil {
		if _, gErr := b.guard.AssertWritablePath(p); gErr != nil {
			return false, gErr
		}
	}
	disc := max(1, a.DiscNumber)
	if err := b.applyReassignTags(ctx, p, relMBID, disc, a); err != nil {
		return false, err
	}
	var dbErr error
	if a.TrackID > 0 {
		dbErr = b.st.Tracks().ReassignTrackByID(ctx, a.TrackID, disc, a.TrackNumber, strings.TrimSpace(a.Title), a.RecordingMBID)
	} else {
		b.ensureReleaseRow(ctx, relMBID, "", "", "")
		dbErr = b.st.Tracks().UpsertReassignedTrack(ctx, p, relMBID, a.RecordingMBID, strings.TrimSpace(a.Title), disc, a.TrackNumber)
	}
	if dbErr != nil {
		return false, dbErr
	}
	if domain.IsValidMBID(a.ReleaseTrackMBID) {
		_ = b.st.Tracks().UpsertTrackReleaseTrackMBID(ctx, p, a.ReleaseTrackMBID)
	}
	return true, nil
}

func (b *StoreBackend) applyReassignTags(ctx context.Context, path, relMBID string, disc int, a TrackAssignment) error {
	if b.tagBackend == nil {
		return nil
	}
	patch := tagger.TagPatch{
		DiscNumber:  &disc,
		TrackNumber: &a.TrackNumber,
	}
	if t := strings.TrimSpace(a.Title); t != "" {
		patch.Title = &t
	}
	if domain.IsValidMBID(a.RecordingMBID) {
		rec := domain.NormalizeMBID(a.RecordingMBID)
		patch.RecordingMBID = &rec
	}
	if domain.IsValidMBID(a.ReleaseTrackMBID) {
		rt := domain.NormalizeMBID(a.ReleaseTrackMBID)
		patch.ReleaseTrackMBID = &rt
	}
	if domain.IsValidMBID(relMBID) {
		patch.ReleaseMBID = &relMBID
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	_, err := tgr.ApplyTags(ctx, path, patch, tagger.ApplyOptions{})
	return err
}
