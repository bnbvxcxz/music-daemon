package worker

import (
	"context"
	"strings"
	"sync"
	"time"
)

type activeTransferRef struct {
	Username   string
	TransferID string
	Slskd      SlskdClient
}

type activeJobEntry struct {
	wantedID  int64
	jobID     int64
	cancel    context.CancelFunc
	canceled  bool
	transfers []activeTransferRef
}

// ActiveDownloadRegistry tracks in-flight acquisition jobs and their remote slskd transfers
// so cancelling or deleting a wanted item immediately cancels its context, deletes remote
// transfers, and blocks late-finishing promotions to MUSIC_ROOT.
type ActiveDownloadRegistry struct {
	mu             sync.Mutex
	byWanted       map[int64]*activeJobEntry
	byJob          map[int64]*activeJobEntry
	canceledWanted map[int64]time.Time
}

// NewActiveDownloadRegistry initializes a registry for tracking active acquisition jobs.
func NewActiveDownloadRegistry() *ActiveDownloadRegistry {
	return &ActiveDownloadRegistry{
		byWanted:       make(map[int64]*activeJobEntry),
		byJob:          make(map[int64]*activeJobEntry),
		canceledWanted: make(map[int64]time.Time),
	}
}

// Register registers an in-flight acquisition job and returns an unregister cleanup func.
func (r *ActiveDownloadRegistry) Register(wantedID, jobID int64, cancel context.CancelFunc) func() {
	if r == nil {
		return func() {}
	}
	r.mu.Lock()
	r.applyTombstoneOnRegisterLocked(wantedID, cancel)
	entry := &activeJobEntry{
		wantedID: wantedID,
		jobID:    jobID,
		cancel:   cancel,
	}
	if wantedID > 0 {
		r.byWanted[wantedID] = entry
	}
	if jobID > 0 {
		r.byJob[jobID] = entry
	}
	r.mu.Unlock()

	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if wantedID > 0 && r.byWanted[wantedID] == entry {
			delete(r.byWanted, wantedID)
		}
		if jobID > 0 && r.byJob[jobID] == entry {
			delete(r.byJob, jobID)
		}
	}
}

func (r *ActiveDownloadRegistry) applyTombstoneOnRegisterLocked(wantedID int64, cancel context.CancelFunc) {
	if wantedID <= 0 {
		return
	}
	exp, wasCanceled := r.canceledWanted[wantedID]
	if !wasCanceled {
		return
	}
	if !time.Now().Before(exp) {
		delete(r.canceledWanted, wantedID)
		return
	}
	if cancel != nil {
		cancel()
	}
}

// TrackTransfers associates active slskd transfer IDs with a wanted item.
// If the wanted item was already canceled, the transfers are deleted immediately.
func (r *ActiveDownloadRegistry) TrackTransfers(ctx context.Context, wantedID int64, slskdCli SlskdClient, username string, transferIDs []string) {
	if r == nil || wantedID <= 0 || slskdCli == nil || strings.TrimSpace(username) == "" || len(transferIDs) == 0 {
		return
	}
	var toDelete []activeTransferRef
	r.mu.Lock()
	entry, ok := r.byWanted[wantedID]
	var tombstoned bool
	if exp, hasTomb := r.canceledWanted[wantedID]; hasTomb {
		if time.Now().Before(exp) {
			tombstoned = true
		} else {
			delete(r.canceledWanted, wantedID)
		}
	}
	alreadyCanceled := tombstoned || (ok && entry.canceled)
	for _, id := range transferIDs {
		cleanID := strings.TrimSpace(id)
		if cleanID == "" {
			continue
		}
		ref := activeTransferRef{
			Username:   strings.TrimSpace(username),
			TransferID: cleanID,
			Slskd:      slskdCli,
		}
		if alreadyCanceled {
			toDelete = append(toDelete, ref)
		} else if ok {
			entry.transfers = append(entry.transfers, ref)
		}
	}
	r.mu.Unlock()

	if len(toDelete) > 0 {
		deleteTrackedTransfers(ctx, toDelete)
	}
}

// IsCanceled reports whether wantedID or jobID has been canceled.
func (r *ActiveDownloadRegistry) IsCanceled(wantedID, jobID int64) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if wantedID > 0 {
		if exp, ok := r.canceledWanted[wantedID]; ok {
			if time.Now().Before(exp) {
				return true
			}
			delete(r.canceledWanted, wantedID)
		}
		if ent, ok := r.byWanted[wantedID]; ok && ent.canceled {
			return true
		}
	}
	if jobID > 0 {
		if ent, ok := r.byJob[jobID]; ok && ent.canceled {
			return true
		}
	}
	return false
}

// ClearCanceled removes any cancellation tombstone for wantedID (e.g. on manual retry).
func (r *ActiveDownloadRegistry) ClearCanceled(wantedID int64) {
	if r == nil || wantedID <= 0 {
		return
	}
	r.mu.Lock()
	delete(r.canceledWanted, wantedID)
	r.mu.Unlock()
}

// CancelWanted cancels an active wanted item's context and cleans up any tracked slskd transfers.
func (r *ActiveDownloadRegistry) CancelWanted(ctx context.Context, wantedID int64) bool {
	if r == nil || wantedID <= 0 {
		return false
	}
	r.mu.Lock()
	r.pruneTombstonesLocked(time.Now())
	r.canceledWanted[wantedID] = time.Now().Add(10 * time.Minute)
	entry := r.byWanted[wantedID]
	if entry == nil {
		r.mu.Unlock()
		return false
	}
	cancelFn, transfers := r.markCanceledLocked(entry)
	r.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	deleteTrackedTransfers(ctx, transfers)
	return true
}

// CancelJob cancels an active job by jobID and cleans up any tracked slskd transfers.
func (r *ActiveDownloadRegistry) CancelJob(ctx context.Context, jobID int64) bool {
	if r == nil || jobID <= 0 {
		return false
	}
	r.mu.Lock()
	entry := r.byJob[jobID]
	if entry == nil {
		r.mu.Unlock()
		return false
	}
	if entry.wantedID > 0 {
		r.pruneTombstonesLocked(time.Now())
		r.canceledWanted[entry.wantedID] = time.Now().Add(10 * time.Minute)
	}
	cancelFn, transfers := r.markCanceledLocked(entry)
	r.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	deleteTrackedTransfers(ctx, transfers)
	return true
}

func (r *ActiveDownloadRegistry) markCanceledLocked(entry *activeJobEntry) (context.CancelFunc, []activeTransferRef) {
	entry.canceled = true
	cancelFn := entry.cancel
	transfers := append([]activeTransferRef(nil), entry.transfers...)
	entry.transfers = nil
	return cancelFn, transfers
}

func (r *ActiveDownloadRegistry) pruneTombstonesLocked(now time.Time) {
	for id, exp := range r.canceledWanted {
		if !now.Before(exp) {
			delete(r.canceledWanted, id)
		}
	}
}

func deleteTrackedTransfers(ctx context.Context, transfers []activeTransferRef) {
	if len(transfers) == 0 {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	for _, tr := range transfers {
		if tr.Slskd == nil || tr.Username == "" || tr.TransferID == "" {
			continue
		}
		_ = tr.Slskd.DeleteTransfer(cleanCtx, tr.Username, tr.TransferID, true)
	}
}
