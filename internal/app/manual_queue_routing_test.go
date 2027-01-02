package app

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

type recordedQueueCall struct {
	kind        string
	payload     []byte
	entityField string
	entityValue string
}

type dedupRecordingQueue struct {
	mu       sync.Mutex
	calls    []recordedQueueCall
	seenKeys map[string]int64
	nextID   int64
}

func newDedupRecordingQueue() *dedupRecordingQueue {
	return &dedupRecordingQueue{
		seenKeys: make(map[string]int64),
		nextID:   1,
	}
}

func (q *dedupRecordingQueue) Enqueue(_ context.Context, kind string, payload any, _ time.Time) (int64, error) {
	raw, _ := json.Marshal(payload)
	q.mu.Lock()
	defer q.mu.Unlock()
	id := q.nextID
	q.nextID++
	q.calls = append(q.calls, recordedQueueCall{kind: kind, payload: raw})
	return id, nil
}

func (q *dedupRecordingQueue) EnqueueIdempotent(_ context.Context, kind string, payload any, entityField, entityMBID string, _ time.Time) (int64, error) {
	raw, _ := json.Marshal(payload)
	q.mu.Lock()
	defer q.mu.Unlock()
	key := kind + "|" + entityField + "|" + entityMBID
	if id, ok := q.seenKeys[key]; ok {
		return id, nil
	}
	id := q.nextID
	q.nextID++
	q.seenKeys[key] = id
	q.calls = append(q.calls, recordedQueueCall{
		kind:        kind,
		payload:     raw,
		entityField: entityField,
		entityValue: entityMBID,
	})
	return id, nil
}

func (q *dedupRecordingQueue) ClaimNext(context.Context, time.Duration) (*worker.Job, error) {
	return nil, nil
}
func (q *dedupRecordingQueue) Complete(context.Context, int64) error             { return nil }
func (q *dedupRecordingQueue) Fail(context.Context, int64, error) error          { return nil }
func (q *dedupRecordingQueue) SweepExpiredLeases(context.Context) (int64, error) { return 0, nil }
func (q *dedupRecordingQueue) IsQueuePaused(context.Context) (bool, error)       { return false, nil }
func (q *dedupRecordingQueue) SetQueuePaused(context.Context, bool) error        { return nil }

func TestManualTriggersEnqueueIdempotentManualJobs(t *testing.T) {
	ctx := domain.WithActor(context.Background(), "admin")
	q := newDedupRecordingQueue()
	scn := scanner.New(scanner.RootConfig{}, nil)
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	b := NewStoreBackend(ctx, nil, q, scn, guard)

	// 1. TriggerLibraryScan / TriggerFullLibraryScan enqueue idempotent manual library_scan.
	// Even if diag.scanRunning is true, queue-based trigger must NOT skip enqueueing.
	b.diag.mu.Lock()
	b.diag.scanRunning = true
	b.diag.mu.Unlock()
	if err := b.TriggerLibraryScan(ctx); err != nil {
		t.Fatalf("TriggerLibraryScan: %v", err)
	}
	if err := b.TriggerFullLibraryScan(ctx); err != nil {
		t.Fatalf("TriggerFullLibraryScan: %v", err)
	}

	// 2. TriggerOrganizeAsync enqueues idempotent manual library_organize with actor.
	if err := b.TriggerOrganizeAsync(ctx); err != nil {
		t.Fatalf("TriggerOrganizeAsync: %v", err)
	}
	if err := b.TriggerOrganizeAsync(ctx); err != nil {
		t.Fatalf("TriggerOrganizeAsync duplicate: %v", err)
	}

	// 3. runMatchAlbumAsync enqueues idempotent manual_album_match.
	targetMBID := "11111111-1111-1111-1111-111111111111"
	if err := b.runMatchAlbumAsync(ctx, []string{"/music/a.flac"}, targetMBID, "test"); err != nil {
		t.Fatalf("runMatchAlbumAsync: %v", err)
	}
	if err := b.runMatchAlbumAsync(ctx, []string{"/music/a.flac"}, targetMBID, "test"); err != nil {
		t.Fatalf("runMatchAlbumAsync duplicate: %v", err)
	}

	if len(q.calls) != 3 {
		t.Fatalf("expected 3 deduped queued jobs, got %d: %+v", len(q.calls), q.calls)
	}

	if q.calls[0].kind != worker.JobKindLibraryScan || q.calls[0].entityField != "source" || q.calls[0].entityValue != "manual" {
		t.Fatalf("unexpected library scan call: %+v", q.calls[0])
	}
	if q.calls[1].kind != worker.JobKindLibraryOrganize || q.calls[1].entityField != "source" || q.calls[1].entityValue != "manual" {
		t.Fatalf("unexpected library organize call: %+v", q.calls[1])
	}
	var orgPayload worker.LibraryOrganizePayload
	if err := json.Unmarshal(q.calls[1].payload, &orgPayload); err != nil || orgPayload.Actor != "admin" || orgPayload.Source != "manual" {
		t.Fatalf("unexpected organize payload: %s (err=%v)", q.calls[1].payload, err)
	}
	if q.calls[2].kind != worker.JobKindManualAlbumMatch || q.calls[2].entityField != "target_release_mbid" || q.calls[2].entityValue != targetMBID {
		t.Fatalf("unexpected manual album match call: %+v", q.calls[2])
	}

	// Verify worker dispatches each new job kind cleanly to configured hooks.
	w := worker.NewWorker(worker.Config{}, nil, q, nil, nil, nil, nil, nil, nil, nil, nil)
	var matchedMBID, matchedPath, orgActor string
	var syncedListID int64
	var rgRan bool
	w.SetManualAlbumMatchFn(func(_ context.Context, paths []string, target string) error {
		matchedMBID = target
		if len(paths) > 0 {
			matchedPath = paths[0]
		}
		return nil
	})
	w.SetLibraryOrganizeFn(func(_ context.Context, actor string) (int, error) {
		orgActor = actor
		return 2, nil
	})
	w.SetReplayGainPassFn(func(context.Context) error {
		rgRan = true
		return nil
	})
	w.SetImportListSyncFn(func(_ context.Context, id int64) (int, error) {
		syncedListID = id
		return 3, nil
	})

	if err := w.Dispatch(ctx, &worker.Job{Kind: worker.JobKindManualAlbumMatch, Payload: q.calls[2].payload}); err != nil {
		t.Fatalf("dispatch manual_album_match: %v", err)
	}
	if matchedMBID != targetMBID || matchedPath != "/music/a.flac" {
		t.Fatalf("manual match hook got mbid=%q path=%q", matchedMBID, matchedPath)
	}
	if err := w.Dispatch(ctx, &worker.Job{Kind: worker.JobKindLibraryOrganize, Payload: q.calls[1].payload}); err != nil {
		t.Fatalf("dispatch library_organize: %v", err)
	}
	if orgActor != "admin" {
		t.Fatalf("organize hook got actor=%q, want admin", orgActor)
	}
	if err := w.Dispatch(ctx, &worker.Job{Kind: worker.JobKindReplayGainPass, Payload: []byte(`{"source":"manual"}`)}); err != nil {
		t.Fatalf("dispatch replaygain_pass: %v", err)
	}
	if !rgRan {
		t.Fatal("replaygain hook was not called")
	}
	syncRaw, _ := json.Marshal(worker.ImportListSyncPayload{ListID: 42, Source: "manual"})
	if err := w.Dispatch(ctx, &worker.Job{Kind: worker.JobKindImportListSync, Payload: syncRaw}); err != nil {
		t.Fatalf("dispatch import_list_sync: %v", err)
	}
	if syncedListID != 42 {
		t.Fatalf("import list sync hook got id=%d, want 42", syncedListID)
	}
}
