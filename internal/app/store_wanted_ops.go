package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

// ListWanted implements ListWanted.
func (b *StoreBackend) ListWanted(ctx context.Context, statusFilter string) ([]WantedRow, error) {
	if !b.st.HasDB() {
		return nil, nil
	}
	rows, err := b.st.Wanted().ListWanted(ctx, statusFilter)
	if err != nil {
		return nil, err
	}
	out := wantedRowsFromStore(rows)
	b.AttachSlskdProgress(ctx, out)
	return out, nil
}

// LookupQueuedRelease checks wanted_items in Postgres (no external HTTP calls)
// to report whether a release, release group, or any of its recordings is queued.
func (b *StoreBackend) LookupQueuedRelease(ctx context.Context, releaseMBID, rgMBID string, recMBIDs []string) (bool, string, map[string]bool) {
	if b.st == nil || !b.st.HasDB() {
		return false, "", nil
	}
	rows, err := b.st.Wanted().ListWanted(ctx, "")
	if err != nil || len(rows) == 0 {
		return false, "", nil
	}
	rel := domain.NormalizeMBID(releaseMBID)
	rg := domain.NormalizeMBID(rgMBID)
	recSet := make(map[string]bool, len(recMBIDs))
	for _, id := range recMBIDs {
		if norm := domain.NormalizeMBID(id); norm != "" {
			recSet[norm] = true
		}
	}
	queuedTracks := make(map[string]bool)
	releaseQueued := false
	releaseStatus := ""
	for _, w := range rows {
		st := strings.ToLower(strings.TrimSpace(w.Status))
		switch st {
		case "wanted", "pending", "queued", "searching", "downloading":
		default:
			continue
		}
		wRel := domain.NormalizeMBID(w.ReleaseMBID)
		wRG := domain.NormalizeMBID(w.ReleaseGroupMBID)
		wRec := domain.NormalizeMBID(w.RecordingMBID)
		if (rel != "" && wRel == rel) || (rg != "" && wRG == rg) {
			releaseQueued = true
			if releaseStatus == "" || st == "downloading" || st == "searching" {
				releaseStatus = st
			}
		}
		if wRec != "" && recSet[wRec] {
			queuedTracks[wRec] = true
		}
	}
	if !releaseQueued && len(queuedTracks) > 0 {
		releaseStatus = "queued"
	}
	if len(queuedTracks) == 0 {
		queuedTracks = nil
	}
	return releaseQueued, releaseStatus, queuedTracks
}

// AttachSlskdProgress enriches wanted rows with live slskd transfer progress.
func (b *StoreBackend) AttachSlskdProgress(ctx context.Context, items []WantedRow) {
	hasActive := false
	for _, it := range items {
		if it.SlskdUsername != "" && (it.Status == domain.WantedStatusDownloading || it.Status == domain.WantedStatusSearching) {
			hasActive = true
			break
		}
	}
	if !hasActive {
		return
	}
	b.mu.RLock()
	slskdURL := strings.TrimSpace(b.downloaderCfg.SlskdURL)
	slskdKey := strings.TrimSpace(b.downloaderCfg.SlskdAPIKey)
	b.mu.RUnlock()
	if slskdURL == "" {
		return
	}
	pCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	transfers, err := slskd.NewClient(slskdURL, slskd.WithAPIKey(slskdKey)).ListDownloads(pCtx)
	if err != nil || len(transfers) == 0 {
		return
	}
	type peerAgg struct {
		bytes int64
		size  int64
		files int
	}
	byPeer := make(map[string]peerAgg)
	for _, tr := range transfers {
		peer := strings.ToLower(strings.TrimSpace(tr.Username))
		if peer == "" {
			continue
		}
		a := byPeer[peer]
		a.bytes += tr.BytesTransferred
		a.size += tr.Size
		a.files++
		byPeer[peer] = a
	}
	for i := range items {
		peer := strings.ToLower(strings.TrimSpace(items[i].SlskdUsername))
		if peer == "" {
			continue
		}
		if a, ok := byPeer[peer]; ok && a.size > 0 {
			pct := int((a.bytes * 100) / a.size)
			if pct > 100 {
				pct = 100
			}
			items[i].ProgressPct = pct
			items[i].ProgressLabel = fmt.Sprintf("%d%% (%.1f / %.1f MB · %d file(s))", pct, float64(a.bytes)/(1024*1024), float64(a.size)/(1024*1024), a.files)
		}
	}
}

func (b *StoreBackend) cancelSlskdTransfersForPeers(ctx context.Context, peers []string) {
	if len(peers) == 0 {
		return
	}
	peerSet := make(map[string]bool, len(peers))
	for _, p := range peers {
		if t := strings.ToLower(strings.TrimSpace(p)); t != "" {
			peerSet[t] = true
		}
	}
	if len(peerSet) == 0 {
		return
	}
	b.mu.RLock()
	slskdURL := strings.TrimSpace(b.downloaderCfg.SlskdURL)
	slskdKey := strings.TrimSpace(b.downloaderCfg.SlskdAPIKey)
	b.mu.RUnlock()
	if slskdURL == "" {
		return
	}
	cCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	cli := slskd.NewClient(slskdURL, slskd.WithAPIKey(slskdKey))
	transfers, err := cli.ListDownloads(cCtx)
	if err != nil {
		return
	}
	for _, tr := range transfers {
		if peerSet[strings.ToLower(strings.TrimSpace(tr.Username))] {
			_ = cli.DeleteTransfer(cCtx, tr.Username, tr.ID, true)
		}
	}
}

// DeleteWanted implements DeleteWanted.
func (b *StoreBackend) DeleteWanted(ctx context.Context, id int64) error {
	if !b.st.HasDB() {
		return fmt.Errorf("database unavailable")
	}
	b.mu.RLock()
	onCancel := b.onCancelWanted
	b.mu.RUnlock()
	if onCancel != nil {
		onCancel(id)
	}
	if wr, ok, _ := b.st.Wanted().GetWanted(ctx, id); ok && wr.SlskdUsername != "" {
		if wr.Status == string(domain.WantedStatusDownloading) || wr.Status == string(domain.WantedStatusSearching) || wr.Status == string(domain.WantedStatusPending) || wr.Status == string(domain.WantedStatusStaged) {
			b.cancelSlskdTransfersForPeers(ctx, []string{wr.SlskdUsername})
		}
	}
	if err := b.st.Wanted().DeleteWanted(ctx, id); err != nil {
		return err
	}
	b.invalidateFooterCache()
	b.recordAudit(ctx, "wanted_delete", fmt.Sprintf("%d", id), "deleted wanted item")
	log.Printf("wanted deleted id=%d (actor=%s)", id, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

// ClearWanted implements ClearWanted.
func (b *StoreBackend) ClearWanted(ctx context.Context, scope string) (int, error) {
	if !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	var statuses []string
	var cancelActive bool
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "imported", "history", "queue":
		statuses = domain.WantedStatusStrings(domain.WantedPrunableStatuses)
	case "failed":
		statuses = []string{string(domain.WantedStatusFailed)}
	case "active":
		statuses = domain.WantedStatusStrings(domain.WantedActiveStatuses)
		cancelActive = true
	case "all":
		statuses = nil
		cancelActive = true
	default:
		statuses = []string{
			string(domain.WantedStatusImported),
			string(domain.WantedStatusFailed),
			string(domain.WantedStatusCanceled),
			string(domain.WantedStatusSkipped),
		}
	}
	if cancelActive {
		b.mu.RLock()
		onCancel := b.onCancelWanted
		b.mu.RUnlock()
		if onCancel != nil {
			for _, st := range domain.WantedStatusStrings(domain.WantedActiveStatuses) {
				if rows, lErr := b.st.Wanted().ListWanted(ctx, st); lErr == nil {
					for _, r := range rows {
						onCancel(r.ID)
					}
				}
			}
		}
		if peers, qErr := b.st.Wanted().ListActivePeersByStatuses(ctx, statuses); qErr == nil {
			b.cancelSlskdTransfersForPeers(ctx, peers)
		}
	}
	n, err := b.st.Wanted().ClearWantedByStatuses(ctx, statuses)
	if err == nil {
		b.invalidateFooterCache()
		b.recordAudit(ctx, "wanted_clear", scope, fmt.Sprintf("deleted=%d", n))
		log.Printf("wanted cleared scope=%q deleted=%d (actor=%s)", scope, n, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	}
	return int(n), err
}

// ClearInvalidFailedWanted deletes permanently invalid failed wanted rows
// matching the missing-MBID error ("release_mbid or release_group_mbid required").
func (b *StoreBackend) ClearInvalidFailedWanted(ctx context.Context) (int, error) {
	if !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	n, err := b.st.Wanted().DeleteInvalidFailedWanted(ctx)
	if err != nil {
		return 0, err
	}
	b.invalidateFooterCache()
	b.recordAudit(ctx, "wanted_clear_invalid", "failed", fmt.Sprintf("deleted=%d", n))
	log.Printf("wanted cleared invalid failed deleted=%d (actor=%s)", n, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return int(n), nil
}

// RetryFailedSummary reports the outcome of retrying failed wanted items.
type RetryFailedSummary struct {
	Retried        int `json:"retried"`
	SkippedInvalid int `json:"skipped_invalid"`
	Failed         int `json:"failed"`
}

func hasRetryableMBID(r store.WantedRow) bool {
	switch r.Kind {
	case string(domain.WantedKindRecording):
		return domain.IsValidMBID(r.RecordingMBID)
	case string(domain.WantedKindReleaseGroup):
		return domain.IsValidMBID(r.ReleaseGroupMBID) || domain.IsValidMBID(r.ReleaseMBID)
	default:
		return domain.IsValidMBID(r.ReleaseMBID)
	}
}

// RetryFailedWanted implements RetryFailedWanted.
func (b *StoreBackend) RetryFailedWanted(ctx context.Context) (RetryFailedSummary, error) {
	if !b.st.HasDB() {
		return RetryFailedSummary{}, fmt.Errorf("database unavailable")
	}
	rows, err := b.st.Wanted().ListWanted(ctx, string(domain.WantedStatusFailed))
	if err != nil {
		return RetryFailedSummary{}, err
	}
	_ = b.st.Wanted().ClearAutoRejectedSources(ctx)
	var sum RetryFailedSummary
	var firstErr error
	for _, r := range rows {
		if !hasRetryableMBID(r) {
			sum.SkippedInvalid++
			log.Printf("WARN retry_failed_wanted skipping wanted_id=%d kind=%q: invalid or empty MBID", r.ID, r.Kind)
			continue
		}
		if rErr := b.st.Wanted().ResetWantedFailedToPending(ctx, r.ID); rErr != nil {
			sum.Failed++
			if firstErr == nil {
				firstErr = rErr
			}
			continue
		}
		var enqErr error
		switch r.Kind {
		case string(domain.WantedKindRecording):
			enqErr = b.enqueueWantedJob(ctx, worker.JobKindRecordingAcquire, r.ID, r.RecordingMBID, r.ArtistName, r.Title, false)
		case string(domain.WantedKindReleaseGroup):
			if domain.IsValidMBID(r.ReleaseGroupMBID) {
				enqErr = b.enqueueReleaseJob(ctx, r.ID, r.ReleaseGroupMBID, false, r.ArtistName, r.Title)
			} else {
				enqErr = b.enqueueReleaseJob(ctx, r.ID, r.ReleaseMBID, true, r.ArtistName, r.Title)
			}
		default:
			enqErr = b.enqueueWantedJob(ctx, worker.JobKindReleaseAcquire, r.ID, r.ReleaseMBID, r.ArtistName, r.Title, false)
		}
		if enqErr == nil {
			sum.Retried++
		} else {
			sum.Failed++
			if firstErr == nil {
				firstErr = enqErr
			}
		}
	}
	if sum.Retried > 0 {
		b.invalidateFooterCache()
	}
	if sum.Failed > 0 || sum.SkippedInvalid > 0 {
		log.Printf("WARN retry_failed_wanted partial: retried=%d skipped_invalid=%d failed=%d err=%v", sum.Retried, sum.SkippedInvalid, sum.Failed, firstErr)
	} else if sum.Retried > 0 {
		log.Printf("retry_failed_wanted retried=%d (actor=%s)", sum.Retried, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	}
	return sum, nil
}

// ErrAlreadyInLibrary is returned when attempting to queue a MusicBrainz entity
// that is already imported or owned in the local library.
var ErrAlreadyInLibrary = errors.New("item is already imported or in library")

func (b *StoreBackend) isAlreadyOwnedOrImported(ctx context.Context, kind domain.WantedKind, mbid string) bool {
	if !b.st.HasDB() || !domain.IsValidMBID(mbid) {
		return false
	}
	if imported, err := b.st.Wanted().HasImportedWanted(ctx, mbid); err == nil && imported {
		return true
	}
	if owned, err := b.st.Tracks().HasTrackByMBID(ctx, string(kind), mbid); err == nil && owned {
		return true
	}
	return false
}

func (b *StoreBackend) resolveWantedMetadata(ctx context.Context, kind domain.WantedKind, mbid, artistName, title string) (string, string) {
	artistName = strings.TrimSpace(artistName)
	title = strings.TrimSpace(title)
	if (artistName == "" || title == "") && b.st != nil && b.st.HasDB() && domain.IsValidMBID(mbid) {
		norm := domain.NormalizeMBID(mbid)
		switch kind {
		case domain.WantedKindRelease:
			var cached cachedReleaseMeta
			if found, _ := store.GetEntityCacheJSON(ctx, b.st, store.EntityCacheKindRelease, norm, 0, &cached); found {
				artistName = domain.FirstNonEmpty(artistName, cached.Release.ArtistCredit)
				title = domain.FirstNonEmpty(title, cached.Release.Title)
			}
		case domain.WantedKindReleaseGroup:
			var editions []domain.Release
			if found, _ := store.GetEntityCacheJSON(ctx, b.st, store.EntityCacheKindReleaseGroup, norm, 0, &editions); found && len(editions) > 0 {
				artistName = domain.FirstNonEmpty(artistName, editions[0].ArtistCredit)
				title = domain.FirstNonEmpty(title, editions[0].Title)
			}
		}
	}
	if artistName == "" {
		artistName = "Unknown Artist"
	}
	if title == "" {
		short := mbid
		if len(short) > 8 {
			short = short[:8]
		}
		title = "MBID " + short
	}
	return artistName, title
}

// AddWanted implements AddWanted.
func (b *StoreBackend) AddWanted(ctx context.Context, kind domain.WantedKind, mbid, artistName, title string) (int64, error) {
	if !b.st.HasDB() {
		return 0, fmt.Errorf("store is nil")
	}
	mbid = domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(mbid) {
		return 0, fmt.Errorf("invalid or empty %s MBID", kind)
	}
	if b.isAlreadyOwnedOrImported(ctx, kind, mbid) {
		return 0, ErrAlreadyInLibrary
	}
	artistName, title = b.resolveWantedMetadata(ctx, kind, mbid, artistName, title)
	actor := domain.ActorFromContext(ctx)
	if kind == domain.WantedKindRelease || kind == domain.WantedKindReleaseGroup {
		return b.addWantedRelease(ctx, kind, mbid, artistName, title, actor)
	}

	if existingID, ok, err := b.st.Wanted().FindActiveWantedForRecording(ctx, mbid); err != nil {
		return 0, err
	} else if ok && existingID > 0 {
		return existingID, b.enqueueWantedJob(ctx, worker.JobKindRecordingAcquire, existingID, mbid, artistName, title, false)
	}
	id, err := b.st.Wanted().InsertWanted(ctx, store.WantedInsert{
		Kind:          "recording",
		RecordingMBID: mbid,
		ArtistName:    artistName,
		Title:         title,
		Status:        string(domain.WantedStatusPending),
		RequestedBy:   actor,
	})
	if err != nil {
		return 0, err
	}
	return id, b.enqueueWantedJob(ctx, worker.JobKindRecordingAcquire, id, mbid, artistName, title, false)
}

func (b *StoreBackend) addWantedRelease(ctx context.Context, kind domain.WantedKind, mbid, artistName, title, actor string) (int64, error) {
	mbid = domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(mbid) {
		return 0, fmt.Errorf("invalid or empty release MBID")
	}
	isRelease := false
	if kind == domain.WantedKindRelease {
		isRelease, _ = b.st.Artists().ReleaseExists(ctx, mbid)
	}
	if existingID, ok, err := b.st.Wanted().FindActiveWantedForRelease(ctx, mbid, artistName, title); err != nil {
		return 0, err
	} else if ok && existingID > 0 {
		return existingID, b.enqueueReleaseJob(ctx, existingID, mbid, isRelease, artistName, title)
	}
	ins := store.WantedInsert{
		Kind:        string(kind),
		ArtistName:  artistName,
		Title:       title,
		Status:      string(domain.WantedStatusPending),
		RequestedBy: actor,
	}
	if isRelease {
		ins.ReleaseMBID = mbid
	} else {
		// Mirror enqueueReleaseJob, which passes mbid as ReleaseGroupMBID when
		// no local release row exists yet, preventing orphaned NULL/NULL wanted rows.
		ins.ReleaseGroupMBID = mbid
	}
	id, err := b.st.Wanted().InsertWanted(ctx, ins)
	if err != nil {
		return 0, err
	}
	return id, b.enqueueReleaseJob(ctx, id, mbid, isRelease, artistName, title)
}

// AddReleaseWanted implements AddReleaseWanted.
func (b *StoreBackend) AddReleaseWanted(ctx context.Context, mbid, artistName, title, mode string) (int64, error) {
	trimmedMode := strings.TrimSpace(mode)
	if strings.EqualFold(trimmedMode, "monitor_missing") && b.st.HasDB() {
		_ = b.st.Artists().MonitorReleaseGroupByMBIDOrRelease(ctx, mbid)
	}
	if strings.EqualFold(trimmedMode, "upgrade") {
		if !b.st.HasDB() {
			return 0, fmt.Errorf("store is nil")
		}
		artistName, title = b.resolveWantedMetadata(ctx, domain.WantedKindRelease, mbid, artistName, title)
		return b.addWantedRelease(ctx, domain.WantedKindRelease, mbid, artistName, title, domain.ActorFromContext(ctx))
	}
	return b.AddWanted(ctx, domain.WantedKindRelease, mbid, artistName, title)
}

func (b *StoreBackend) preloadWantedRGSets(ctx context.Context) (activeRGs, importedRGs map[string]bool) {
	activeRGs = make(map[string]bool)
	importedRGs = make(map[string]bool)
	existing, err := b.st.Wanted().ListWanted(ctx, "")
	if err != nil {
		return activeRGs, importedRGs
	}
	for _, w := range existing {
		rg := domain.NormalizeMBID(w.ReleaseGroupMBID)
		if rg == "" {
			continue
		}
		st := domain.WantedStatus(w.Status)
		if st == domain.WantedStatusImported {
			importedRGs[rg] = true
		} else if !st.IsTerminal() {
			activeRGs[rg] = true
		}
	}
	return activeRGs, importedRGs
}

func (b *StoreBackend) enqueueMissingPartialsAsync(bulkCtx context.Context, partials []MissingItemRow) {
	if len(partials) == 0 {
		return
	}
	b.goTracked(context.WithoutCancel(bulkCtx), func(bgCtx context.Context) {
		bgQueued, bgFailed := 0, 0
		for _, item := range partials {
			n, err := b.GrabMissingReleaseTracks(bgCtx, item.ReleaseMBID)
			if err != nil {
				bgFailed++
				continue
			}
			if n > 0 {
				bgQueued++
			}
		}
		log.Printf("grab_all_missing background partials done: queued=%d failed=%d total=%d", bgQueued, bgFailed, len(partials))
	})
}

func (b *StoreBackend) enqueueSingleMissingRG(bulkCtx context.Context, item MissingItemRow, activeRGs, importedRGs map[string]bool) (queued, skipped bool, err error) {
	rgMBID := domain.NormalizeMBID(item.ReleaseGroupMBID)
	if !domain.IsValidMBID(rgMBID) {
		return false, false, nil
	}
	if activeRGs[rgMBID] || importedRGs[rgMBID] {
		return false, true, nil
	}
	artistName := domain.FirstNonEmpty(strings.TrimSpace(item.ArtistName), "Unknown Artist")
	title := domain.FirstNonEmpty(strings.TrimSpace(item.Title), "MBID "+rgMBID[:8])
	id, err := b.st.Wanted().InsertWanted(bulkCtx, store.WantedInsert{
		Kind:             string(domain.WantedKindReleaseGroup),
		ReleaseGroupMBID: rgMBID,
		ArtistName:       artistName,
		Title:            title,
		Status:           string(domain.WantedStatusPending),
		RequestedBy:      "bulk_missing",
	})
	if err != nil {
		return false, false, err
	}
	if err := b.enqueueReleaseJob(bulkCtx, id, rgMBID, false, artistName, title); err != nil {
		return false, false, err
	}
	activeRGs[rgMBID] = true
	return true, false, nil
}

// GrabAllMissing queues all missing monitored release groups and starts background queuing for partial releases.
func (b *StoreBackend) GrabAllMissing(ctx context.Context) (int, error) {
	if !b.st.HasDB() {
		return 0, nil
	}
	items := b.loadActivityMissingItems(ctx, "")
	if len(items) == 0 {
		return 0, nil
	}

	activeRGs, importedRGs := b.preloadWantedRGSets(ctx)
	queued, skipped, failed := 0, 0, 0
	var firstErr error
	var partials []MissingItemRow
	bulkCtx := domain.WithActor(ctx, "bulk_missing")

	for _, item := range items {
		if item.Partial && item.ReleaseMBID != "" {
			partials = append(partials, item)
			continue
		}
		q, sk, err := b.enqueueSingleMissingRG(bulkCtx, item, activeRGs, importedRGs)
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if sk {
			skipped++
		} else if q {
			queued++
		}
	}

	if len(partials) > 0 {
		b.enqueueMissingPartialsAsync(bulkCtx, partials)
		queued += len(partials)
	}
	if failed > 0 {
		log.Printf("WARN grab_all_missing partial: queued=%d skipped=%d failed=%d bg_partials=%d err=%v", queued, skipped, failed, len(partials), firstErr)
	} else {
		log.Printf("grab_all_missing queued=%d skipped=%d bg_partials=%d (actor=%s)", queued, skipped, len(partials), domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	}
	return queued, firstErr
}

// OverrideReleaseMBID implements OverrideReleaseMBID.
func (b *StoreBackend) OverrideReleaseMBID(ctx context.Context, wantedID int64, releaseMBID string) error {
	if !b.st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	artist, title, err := b.st.Wanted().OverrideReleaseMBID(ctx, wantedID, releaseMBID)
	if err != nil {
		return err
	}
	if err := b.enqueueWantedJob(ctx, worker.JobKindReleaseAcquire, wantedID, releaseMBID, artist, title, false); err != nil {
		return err
	}
	b.recordAudit(ctx, "wanted_override_release", fmt.Sprintf("%d", wantedID), releaseMBID)
	log.Printf("wanted override release id=%d release=%s (actor=%s)", wantedID, releaseMBID, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	return nil
}

// BlacklistPeerAndRetry implements BlacklistPeerAndRetry.
func (b *StoreBackend) BlacklistPeerAndRetry(ctx context.Context, wantedID int64) error {
	if !b.st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	res, err := b.st.Wanted().BlacklistPeerAndRetry(ctx, wantedID)
	if err != nil {
		return err
	}
	b.recordAudit(ctx, "wanted_blacklist_peer", fmt.Sprintf("%d", wantedID), res.Artist+" - "+res.Title)
	log.Printf("wanted blacklist peer & retry id=%d (actor=%s)", wantedID, domain.FirstNonEmpty(domain.ActorFromContext(ctx), "system"))
	if res.Kind == string(domain.WantedKindRelease) {
		return b.enqueueWantedJob(ctx, worker.JobKindReleaseAcquire, wantedID, res.ReleaseMBID, res.Artist, res.Title, false)
	}
	if res.Kind == string(domain.WantedKindReleaseGroup) {
		if domain.IsValidMBID(res.ReleaseGroupMBID) {
			return b.enqueueReleaseJob(ctx, wantedID, res.ReleaseGroupMBID, false, res.Artist, res.Title)
		}
		return b.enqueueReleaseJob(ctx, wantedID, res.ReleaseMBID, true, res.Artist, res.Title)
	}
	return b.enqueueWantedJob(ctx, worker.JobKindRecordingAcquire, wantedID, res.RecordingMBID, res.Artist, res.Title, false)
}

// RetryWanted resets a wanted item to pending and re-enqueues it without blacklisting its peer.
func (b *StoreBackend) RetryWanted(ctx context.Context, wantedID int64) error {
	if !b.st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	w, ok, err := b.st.Wanted().GetWanted(ctx, wantedID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("wanted item %d not found", wantedID)
	}
	if err := b.st.Wanted().UpdateWantedStatus(ctx, wantedID, domain.WantedStatusPending, ""); err != nil {
		return err
	}
	_ = b.st.Wanted().ClearAutoRejectedSources(ctx)
	switch w.Kind {
	case string(domain.WantedKindRelease):
		return b.enqueueWantedJob(ctx, worker.JobKindReleaseAcquire, wantedID, w.ReleaseMBID, w.ArtistName, w.Title, false)
	case string(domain.WantedKindReleaseGroup):
		if domain.IsValidMBID(w.ReleaseGroupMBID) {
			return b.enqueueReleaseJob(ctx, wantedID, w.ReleaseGroupMBID, false, w.ArtistName, w.Title)
		}
		return b.enqueueReleaseJob(ctx, wantedID, w.ReleaseMBID, true, w.ArtistName, w.Title)
	default:
		return b.enqueueWantedJob(ctx, worker.JobKindRecordingAcquire, wantedID, w.RecordingMBID, w.ArtistName, w.Title, false)
	}
}

// GrabViaYtdlp implements GrabViaYtdlp.
func (b *StoreBackend) GrabViaYtdlp(ctx context.Context, wantedID int64) error {
	if !b.st.HasDB() {
		return fmt.Errorf("store is nil")
	}
	res, err := b.st.Wanted().ResetRecordingForYtdlp(ctx, wantedID)
	if err != nil {
		return err
	}
	return b.enqueueWantedJob(ctx, worker.JobKindRecordingAcquire, wantedID, res.RecordingMBID, res.Artist, res.Title, true)
}

// ListQuarantine implements ListQuarantine.
func (b *StoreBackend) ListQuarantine(_ context.Context) ([]QuarantineItem, error) {
	b.mu.RLock()
	qdir := b.quarantineDir
	b.mu.RUnlock()
	if qdir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(qdir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read quarantine dir %s: %w", qdir, err)
	}
	var out []QuarantineItem
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, QuarantineItem{
			Name:       e.Name(),
			Path:       filepath.Join(qdir, e.Name()),
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

// AssertInQuarantineDir validates that path resides inside the configured quarantine directory.
func (b *StoreBackend) AssertInQuarantineDir(ctx context.Context, path string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" {
		return "", fmt.Errorf("quarantine path is required")
	}
	if b.guard != nil {
		r, err := b.guard.AssertWritablePath(clean)
		if err != nil {
			return "", err
		}
		clean = r
	}
	b.mu.RLock()
	qDir := b.quarantineDir
	b.mu.RUnlock()
	if strings.TrimSpace(qDir) == "" {
		qDir = b.loadDirectoryConfig(ctx).StagingRoot
		if qDir != "" {
			qDir = filepath.Join(qDir, "quarantine")
		}
	}
	if strings.TrimSpace(qDir) == "" {
		return "", fmt.Errorf("%w: quarantine directory not configured", tagger.ErrOutsideWritableRoot)
	}
	absQ, err := filepath.Abs(qDir)
	if err != nil {
		return "", fmt.Errorf("resolve quarantine directory: %w", err)
	}
	if evalQ, eErr := filepath.EvalSymlinks(absQ); eErr == nil {
		absQ = evalQ
	}
	absP, _ := filepath.Abs(clean)
	if absP == absQ || !strings.HasPrefix(absP, absQ+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %s is outside quarantine directory", tagger.ErrOutsideWritableRoot, path)
	}
	return clean, nil
}

// PurgeQuarantine implements PurgeQuarantine.
func (b *StoreBackend) PurgeQuarantine(ctx context.Context, path string) error {
	resolved, err := b.AssertInQuarantineDir(ctx, path)
	if err != nil {
		return err
	}
	payload, deleted, sErr := worker.StageDelete(ctx, resolved, b.stagingRootForAudit(ctx), b.guard)
	if sErr != nil {
		return sErr
	}
	if deleted && b.audit != nil {
		if _, err := b.audit.Record(ctx, "quarantine_purge", resolved, "purged quarantined artifact", worker.UndoKindFileRestore, payload); err != nil {
			log.Printf("WARN audit record failed action=quarantine_purge target=%s: %v", resolved, err)
		}
	}
	return nil
}

// RetryQuarantine implements RetryQuarantine.
func (b *StoreBackend) RetryQuarantine(ctx context.Context, path string) error {
	resolved, err := b.AssertInQuarantineDir(ctx, path)
	if err != nil {
		return err
	}
	v := worker.NewQuarantineValidator()
	if _, vErr := v.Validate(ctx, resolved, 0); vErr != nil {
		return fmt.Errorf("quarantine validation failed: %w", vErr)
	}
	return b.recoverQuarantineFile(ctx, resolved, "", "quarantine_retry", "recovered quarantined artifact to library", false)
}

// ForceImportQuarantine implements ForceImportQuarantine.
func (b *StoreBackend) ForceImportQuarantine(ctx context.Context, path, releaseMBID string) error {
	rawMBID := strings.TrimSpace(releaseMBID)
	if rawMBID != "" && !domain.IsValidMBID(domain.NormalizeMBID(rawMBID)) {
		return fmt.Errorf("invalid release MBID %q", rawMBID)
	}
	resolved, err := b.AssertInQuarantineDir(ctx, path)
	if err != nil {
		return err
	}
	if !matcher.IsAudioFile(resolved) {
		return fmt.Errorf("cannot force-import non-audio file %s", filepath.Base(resolved))
	}
	return b.recoverQuarantineFile(ctx, resolved, rawMBID, "quarantine_force_import", "force-imported quarantined artifact", true)
}

func (b *StoreBackend) recoverQuarantineFile(ctx context.Context, resolved, releaseMBID, action, detail string, scanDirectFallback bool) error {
	dirs := b.loadDirectoryConfig(ctx)
	musicRoot := strings.TrimSpace(dirs.MusicRoot)
	if musicRoot == "" && b.guard != nil {
		if wRoots, _ := b.guard.Roots(); len(wRoots) > 0 {
			musicRoot = wRoots[0]
		}
	}
	if musicRoot == "" {
		return fmt.Errorf("music root is not configured")
	}
	dst := filepath.Join(musicRoot, "_recovered", filepath.Base(resolved))
	if err := tagger.MoveFile(ctx, resolved, dst, b.guard); err != nil {
		return err
	}
	mbid := domain.NormalizeMBID(releaseMBID)
	if domain.IsValidMBID(mbid) && b.tagBackend != nil {
		tgr := tagger.New(b.guard, b.tagBackend)
		if _, tagErr := tgr.ApplyTags(ctx, dst, tagger.TagPatch{ReleaseMBID: &mbid}, tagger.ApplyOptions{}); tagErr != nil {
			return fmt.Errorf("moved to %s but failed to tag release_mbid: %w", dst, tagErr)
		}
	}
	if b.audit != nil {
		hash, _ := worker.FileSHA256(dst)
		if _, err := b.audit.Record(ctx, action, dst, detail, worker.UndoKindMoveBack, worker.MoveBackPayload{
			CurrentPath:    dst,
			OriginalPath:   resolved,
			ExpectedSHA256: hash,
		}); err != nil {
			log.Printf("WARN audit record failed action=%s target=%s: %v", action, dst, err)
		}
	}
	if b.queue != nil {
		_, _ = b.queue.Enqueue(ctx, worker.JobKindLibraryScan, worker.LibraryScanPayload{Reason: action + ":" + filepath.Base(dst)}, time.Now().UTC())
	} else if scanDirectFallback {
		_ = b.TriggerLibraryScan(ctx)
	}
	return nil
}

// PruneDisallowedWanted deletes pending/queued auto-added wanted items whose release groups
// no longer match their artist's current effective monitoring rule, and drops any legacy
// pruned rows from wanted history.
func (b *StoreBackend) PruneDisallowedWanted(ctx context.Context) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, nil
	}
	droppedLegacy, _ := b.st.Wanted().DeletePrunedHistory(ctx)
	rows, err := b.st.Wanted().ListPrunableAutoWanted(ctx)
	if err != nil {
		return int(droppedLegacy), err
	}
	now := time.Now().UTC()
	var rgIDs []string
	seenRG := make(map[string]bool)
	for _, row := range rows {
		rgMBID := domain.NormalizeMBID(row.ReleaseGroupMBID)
		if domain.IsValidMBID(rgMBID) && !seenRG[rgMBID] {
			seenRG[rgMBID] = true
			rgIDs = append(rgIDs, rgMBID)
		}
	}
	rgMap := make(map[string]store.ReleaseGroupRow, len(rgIDs))
	if len(rgIDs) > 0 {
		rgRows, err := b.st.Artists().ListReleaseGroupsByMBIDs(ctx, rgIDs)
		if err != nil {
			return int(droppedLegacy), err
		}
		for _, r := range rgRows {
			rgMap[domain.NormalizeMBID(r.MBID)] = r
		}
	}
	ruleCache := make(map[string]domain.MonitoringRule)
	var dropIDs []int64
	for _, row := range rows {
		rgMBID := domain.NormalizeMBID(row.ReleaseGroupMBID)
		rgRow, ok := rgMap[rgMBID]
		if !ok {
			continue
		}
		artistMBID := domain.NormalizeMBID(rgRow.ArtistMBID)
		rule, cached := ruleCache[artistMBID]
		if !cached {
			rule = b.getArtistRule(ctx, artistMBID)
			ruleCache[artistMBID] = rule
		}
		rg := domain.ReleaseGroup{
			MBID:             rgRow.MBID,
			ArtistMBID:       artistMBID,
			Title:            rgRow.Title,
			PrimaryType:      rgRow.PrimaryType,
			SecondaryTypes:   rgRow.SecondaryTypes,
			FirstReleaseDate: rgRow.FirstReleaseDate,
		}
		if ShouldMonitorReleaseGroup(rule, rg, now) {
			continue
		}
		dropIDs = append(dropIDs, row.ID)
	}
	if len(dropIDs) > 0 {
		if err := b.st.Wanted().DeleteWantedBatch(ctx, dropIDs); err != nil {
			return int(droppedLegacy), err
		}
	}
	return len(dropIDs) + int(droppedLegacy), nil
}

func wantedRowsFromStore(rows []store.WantedRow) []WantedRow {
	out := make([]WantedRow, 0, len(rows))
	for _, wr := range rows {
		out = append(out, WantedRow{
			ID:               wr.ID,
			Kind:             domain.WantedKind(wr.Kind),
			ReleaseMBID:      wr.ReleaseMBID,
			ReleaseGroupMBID: wr.ReleaseGroupMBID,
			RecordingMBID:    wr.RecordingMBID,
			ArtistName:       wr.ArtistName,
			Title:            wr.Title,
			Status:           domain.WantedStatus(wr.Status),
			SlskdUsername:    wr.SlskdUsername,
			StagedPath:       wr.StagedPath,
			FailedPeers:      wr.FailedPeers,
			LastError:        wr.LastError,
			UpdatedAt:        wr.UpdatedAt.UTC().Format("2006-01-02 15:04"),
		})
	}
	return out
}
