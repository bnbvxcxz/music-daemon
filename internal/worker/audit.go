package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// AuditEntry represents AuditEntry data.
type AuditEntry struct {
	ID          int64           `json:"id"`
	CreatedAt   time.Time       `json:"created_at"`
	Action      string          `json:"action"`
	Target      string          `json:"target"`
	Detail      string          `json:"detail"`
	UndoKind    string          `json:"undo_kind,omitempty"` // tag_rollback | move_back | file_restore | ""
	UndoPayload json.RawMessage `json:"undo_payload,omitempty"`
	Actor       string          `json:"actor,omitempty"`
	Reverted    bool            `json:"reverted"`
}

// TagRollbackPayload represents TagRollbackPayload data.
type TagRollbackPayload struct {
	Path           string           `json:"path"`
	Prev           tagger.AudioTags `json:"prev"`
	ExpectedSHA256 string           `json:"expected_sha256,omitempty"`
}

// MoveBackPayload represents MoveBackPayload data.
type MoveBackPayload struct {
	CurrentPath    string `json:"current_path"`
	OriginalPath   string `json:"original_path"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

// FileRestorePayload captures staged backup/trash state for reversible deletes, overwrites, and creates.
type FileRestorePayload struct {
	TargetPath     string `json:"target_path"`
	BackupPath     string `json:"backup_path,omitempty"`
	ExistedBefore  bool   `json:"existed_before"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

// ActorRevertSummary summarizes a per-actor rollback run.
type ActorRevertSummary struct {
	Actor    string   `json:"actor"`
	Reverted int      `json:"reverted"`
	Skipped  int      `json:"skipped"`
	Errors   []string `json:"errors,omitempty"`
}

// AuditStore records structured mutation logs and executes safe reversible undo actions.
type AuditStore struct {
	st     *store.Store
	mu     sync.Mutex
	mem    []AuditEntry
	nextID int64
}

// NewAuditStore performs NewAuditStore.
func NewAuditStore(st *store.Store) *AuditStore {
	return &AuditStore{st: st, nextID: 1}
}

// Record records a mutation audit entry using the provided context's store handle (or default Store).
func (a *AuditStore) Record(ctx context.Context, action, target, detail, undoKind string, undoData any) (int64, error) {
	return a.RecordWithStore(ctx, a.st, action, target, detail, undoKind, undoData)
}

// RecordWithStore records an audit entry on st (which may be a transactional *store.Store from Store.InTx).
func (a *AuditStore) RecordWithStore(ctx context.Context, st *store.Store, action, target, detail, undoKind string, undoData any) (int64, error) {
	actor := strings.TrimSpace(domain.ActorFromContext(ctx))
	if actor == "" {
		actor = "system"
	}
	var raw []byte
	if undoData != nil {
		var err error
		raw, err = json.Marshal(undoData)
		if err != nil {
			return 0, fmt.Errorf("marshal audit payload: %w", err)
		}
	} else {
		raw = []byte("{}")
	}

	if !st.HasDB() {
		a.mu.Lock()
		defer a.mu.Unlock()
		id := a.nextID
		a.nextID++
		a.mem = append([]AuditEntry{{
			ID: id, CreatedAt: time.Now().UTC(), Action: action, Target: target,
			Detail: detail, UndoKind: undoKind, UndoPayload: raw, Actor: actor,
		}}, a.mem...)
		if len(a.mem) > 500 {
			a.mem = a.mem[:500]
		}
		return id, nil
	}

	return st.Audit().Record(ctx, action, target, detail, undoKind, raw, actor)
}

// List implements List.
func (a *AuditStore) List(ctx context.Context, actionFilter string, limit int) ([]AuditEntry, error) {
	return a.ListFiltered(ctx, actionFilter, "", limit)
}

// ListFiltered lists audit entries filtered by optional action and actor.
func (a *AuditStore) ListFiltered(ctx context.Context, actionFilter, actorFilter string, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	act := strings.TrimSpace(actionFilter)
	actor := strings.TrimSpace(actorFilter)
	if !a.st.HasDB() {
		a.mu.Lock()
		defer a.mu.Unlock()
		var out []AuditEntry
		for _, e := range a.mem {
			if act != "" && e.Action != act {
				continue
			}
			if actor != "" && e.Actor != actor {
				continue
			}
			out = append(out, e)
			if len(out) >= limit {
				break
			}
		}
		return out, nil
	}
	recs, err := a.st.Audit().ListFiltered(ctx, act, actor, limit)
	if err != nil {
		return nil, err
	}
	return auditEntriesFromRecords(recs), nil
}

// ListPageWithCursor returns a keyset-paginated slice of audit entries and total count.
func (a *AuditStore) ListPageWithCursor(ctx context.Context, actionFilter, actorFilter string, limit int, cursorID int64) ([]AuditEntry, int, int64, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	act := strings.TrimSpace(actionFilter)
	actor := strings.TrimSpace(actorFilter)
	if !a.st.HasDB() {
		a.mu.Lock()
		defer a.mu.Unlock()
		var filtered []AuditEntry
		for _, e := range a.mem {
			if act != "" && e.Action != act {
				continue
			}
			if actor != "" && e.Actor != actor {
				continue
			}
			filtered = append(filtered, e)
		}
		total := len(filtered)
		var out []AuditEntry
		for _, e := range filtered {
			if cursorID > 0 && e.ID >= cursorID {
				continue
			}
			out = append(out, e)
			if len(out) > limit {
				break
			}
		}
		var nextCursor int64
		if len(out) > limit {
			out = out[:limit]
			nextCursor = out[len(out)-1].ID
		}
		return out, total, nextCursor, nil
	}
	recs, total, nextCursor, err := a.st.Audit().ListPageWithCursor(ctx, act, actor, limit, cursorID)
	if err != nil {
		return nil, 0, 0, err
	}
	return auditEntriesFromRecords(recs), total, nextCursor, nil
}

// ListActors returns distinct non-empty actor names recorded in audit history.
func (a *AuditStore) ListActors(ctx context.Context) ([]string, error) {
	if !a.st.HasDB() {
		a.mu.Lock()
		defer a.mu.Unlock()
		seen := make(map[string]bool)
		var out []string
		for _, e := range a.mem {
			if e.Actor != "" && !seen[e.Actor] {
				seen[e.Actor] = true
				out = append(out, e.Actor)
			}
		}
		return out, nil
	}
	return a.st.Audit().ListActors(ctx)
}

// Undo validates conflicts/hashes and executes the reversible rollback for audit entry id.
func (a *AuditStore) Undo(ctx context.Context, id int64, guard *tagger.PathGuard, tb tagger.TagBackend) error {
	entry, err := a.getByID(ctx, id)
	if err != nil {
		return err
	}
	if entry.Reverted {
		return fmt.Errorf("audit entry %d already reverted", id)
	}
	if newer, nErr := a.hasNewerUnrevertedTarget(ctx, entry.ID, entry.Target); nErr != nil {
		return nErr
	} else if newer {
		return fmt.Errorf("conflict: newer unreverted audit entry exists for %s; revert newer edits first", entry.Target)
	}

	switch entry.UndoKind {
	case UndoKindTagRollback:
		if err := a.undoTagRollback(ctx, entry, guard, tb); err != nil {
			return err
		}
	case UndoKindMoveBack:
		if err := a.undoMoveBack(ctx, entry, guard); err != nil {
			return err
		}
	case UndoKindFileRestore:
		var p FileRestorePayload
		if err := json.Unmarshal(entry.UndoPayload, &p); err != nil {
			return fmt.Errorf("decode file_restore payload: %w", err)
		}
		if err := executeFileRestore(ctx, p, guard); err != nil {
			return err
		}
	default:
		return fmt.Errorf("audit entry %d is not reversible", id)
	}
	return a.markReverted(ctx, id)
}

// RevertByActor safely reverts all unreverted reversible audit entries created by actor in
// reverse chronological order, skipping entries blocked by newer edits or external modifications.
func (a *AuditStore) RevertByActor(ctx context.Context, actor string, guard *tagger.PathGuard, tb tagger.TagBackend) (ActorRevertSummary, error) {
	trimmed := strings.TrimSpace(actor)
	if trimmed == "" {
		return ActorRevertSummary{}, fmt.Errorf("actor is required")
	}
	summary := ActorRevertSummary{Actor: trimmed}
	entries, err := a.listUnrevertedByActor(ctx, trimmed)
	if err != nil {
		return summary, err
	}
	for _, entry := range entries {
		if uErr := a.Undo(ctx, entry.ID, guard, tb); uErr != nil {
			summary.Skipped++
			summary.Errors = append(summary.Errors, fmt.Sprintf("#%d (%s): %v", entry.ID, entry.Action, uErr))
			continue
		}
		summary.Reverted++
	}
	return summary, nil
}

func (a *AuditStore) undoTagRollback(ctx context.Context, entry AuditEntry, guard *tagger.PathGuard, tb tagger.TagBackend) error {
	if tb == nil {
		return fmt.Errorf("tag backend unavailable")
	}
	var p TagRollbackPayload
	if err := json.Unmarshal(entry.UndoPayload, &p); err != nil {
		return fmt.Errorf("decode tag rollback payload: %w", err)
	}
	if err := verifyExpectedHash(p.Path, p.ExpectedSHA256); err != nil {
		return err
	}
	tgr := tagger.New(guard, tb)
	patch := tagger.TagPatch{
		Title:         &p.Prev.Title,
		Artist:        &p.Prev.Artist,
		AlbumArtist:   &p.Prev.AlbumArtist,
		Album:         &p.Prev.Album,
		Date:          &p.Prev.Date,
		TrackNumber:   &p.Prev.TrackNumber,
		DiscNumber:    &p.Prev.DiscNumber,
		Genres:        &p.Prev.Genres,
		ReleaseMBID:   &p.Prev.ReleaseMBID,
		RecordingMBID: &p.Prev.RecordingMBID,
	}
	if entry.Action == "lyrics_update" || p.Prev.Lyrics != "" {
		patch.Lyrics = &p.Prev.Lyrics
	}
	if _, err := tgr.ApplyTags(ctx, p.Path, patch, tagger.ApplyOptions{}); err != nil {
		return err
	}
	if a.st.HasDB() {
		if dbErr := a.st.Tracks().UpdateTrackTagsByPath(ctx, p.Path, p.Prev.Title, p.Prev.Artist, p.Prev.Album, p.Prev.DiscNumber, p.Prev.TrackNumber, p.Prev.ReleaseMBID, p.Prev.RecordingMBID); dbErr != nil {
			return fmt.Errorf("sync library_tracks on tag_rollback: %w", dbErr)
		}
	}
	return nil
}

func (a *AuditStore) undoMoveBack(ctx context.Context, entry AuditEntry, guard *tagger.PathGuard) error {
	var p MoveBackPayload
	if err := json.Unmarshal(entry.UndoPayload, &p); err != nil {
		return fmt.Errorf("decode organize rollback payload: %w", err)
	}
	if err := verifyExpectedHash(p.CurrentPath, p.ExpectedSHA256); err != nil {
		return err
	}
	if _, err := os.Stat(p.OriginalPath); err == nil {
		return fmt.Errorf("cannot undo move: destination %s already exists", p.OriginalPath)
	}
	if err := tagger.MoveFile(ctx, p.CurrentPath, p.OriginalPath, guard); err != nil {
		return err
	}
	if a.st.HasDB() {
		if dbErr := a.st.Tracks().UpdateTrackPathByOldPath(ctx, p.CurrentPath, p.OriginalPath); dbErr != nil {
			return fmt.Errorf("sync library_tracks path on move_back: %w", dbErr)
		}
		if mErr := a.st.Tracks().UpdateTrackMetaPath(ctx, p.CurrentPath, p.OriginalPath); mErr != nil {
			return fmt.Errorf("sync library_track_meta path on move_back: %w", mErr)
		}
		if refErr := a.st.Tracks().RefreshLibrarySummaries(ctx); refErr != nil {
			log.Printf("WARN audit move_back refresh summaries: %v", refErr)
		}
	}
	stopAt := cleanupStopRoot(p.CurrentPath, guard)
	_ = tagger.CleanupEmptyDirs(filepath.Dir(p.CurrentPath), stopAt, guard)
	return nil
}

func (a *AuditStore) listUnrevertedByActor(ctx context.Context, actor string) ([]AuditEntry, error) {
	if !a.st.HasDB() {
		a.mu.Lock()
		defer a.mu.Unlock()
		var out []AuditEntry
		for _, e := range a.mem {
			if e.Actor == actor && !e.Reverted && e.UndoKind != "" {
				out = append(out, e)
			}
		}
		return out, nil
	}
	recs, err := a.st.Audit().ListUnrevertedByActor(ctx, actor, 500)
	if err != nil {
		return nil, err
	}
	return auditEntriesFromRecords(recs), nil
}

func (a *AuditStore) hasNewerUnrevertedTarget(ctx context.Context, afterID int64, target string) (bool, error) {
	if strings.TrimSpace(target) == "" {
		return false, nil
	}
	if !a.st.HasDB() {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, e := range a.mem {
			if e.ID > afterID && e.Target == target && !e.Reverted {
				return true, nil
			}
		}
		return false, nil
	}
	return a.st.Audit().HasNewerUnrevertedTarget(ctx, afterID, target)
}

func (a *AuditStore) getByID(ctx context.Context, id int64) (AuditEntry, error) {
	if !a.st.HasDB() {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, e := range a.mem {
			if e.ID == id {
				return e, nil
			}
		}
		return AuditEntry{}, errors.New("audit entry not found")
	}
	r, err := a.st.Audit().Get(ctx, id)
	if err != nil {
		return AuditEntry{}, err
	}
	return auditEntryFromRecord(r), nil
}

func (a *AuditStore) markReverted(ctx context.Context, id int64) error {
	if !a.st.HasDB() {
		a.mu.Lock()
		defer a.mu.Unlock()
		for i := range a.mem {
			if a.mem[i].ID == id {
				a.mem[i].Reverted = true
				return nil
			}
		}
		return nil
	}
	return a.st.Audit().MarkReverted(ctx, id)
}

func auditEntryFromRecord(r store.AuditRecord) AuditEntry {
	return AuditEntry{
		ID:          r.ID,
		CreatedAt:   r.CreatedAt,
		Action:      r.Action,
		Target:      r.Target,
		Detail:      r.Detail,
		UndoKind:    r.UndoKind,
		UndoPayload: r.UndoPayload,
		Actor:       r.Actor,
		Reverted:    r.Reverted,
	}
}

func auditEntriesFromRecords(recs []store.AuditRecord) []AuditEntry {
	out := make([]AuditEntry, 0, len(recs))
	for _, r := range recs {
		out = append(out, auditEntryFromRecord(r))
	}
	return out
}

func cleanupStopRoot(target string, guard *tagger.PathGuard) string {
	if guard != nil {
		cleanTarget := filepath.Clean(target)
		for _, r := range guard.WritableRoots {
			cr := filepath.Clean(r)
			if cr == "" || cr == "." {
				continue
			}
			rel, err := filepath.Rel(cr, cleanTarget)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return cr
			}
		}
	}
	return filepath.Dir(filepath.Dir(target))
}
