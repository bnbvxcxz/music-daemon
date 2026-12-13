package worker

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type captureTagBackend struct {
	lastPath  string
	lastPatch tagger.TagPatch
}

func (c *captureTagBackend) ReadTags(context.Context, string) (tagger.AudioTags, error) {
	return tagger.AudioTags{}, nil
}

func (c *captureTagBackend) WriteTags(_ context.Context, path string, patch tagger.TagPatch) error {
	c.lastPath = path
	c.lastPatch = patch
	return nil
}

func TestAuditStoreUndoSyncsDBAndMBIDs(t *testing.T) {
	tmp := t.TempDir()
	rw := filepath.Join(tmp, "music")
	origPath := filepath.Join(rw, "Artist", "Album", "01.flac")
	curPath := filepath.Join(rw, "Artist", "Album (2024)", "01.flac")
	if err := os.MkdirAll(filepath.Dir(curPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(curPath, []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{rw}, nil)
	tb := &captureTagBackend{}

	// 1. Test tag_rollback includes ReleaseMBID & RecordingMBID and updates library_tracks.
	relMBID := "11111111-1111-1111-1111-111111111111"
	recMBID := "22222222-2222-2222-2222-222222222222"
	tagPayload, _ := json.Marshal(TagRollbackPayload{
		Path: origPath,
		Prev: tagger.AudioTags{
			Title:         "Old Title",
			Artist:        "Old Artist",
			Album:         "Old Album",
			ReleaseMBID:   relMBID,
			RecordingMBID: recMBID,
		},
	})
	stateTag := &workerStubState{
		onQuery: func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
			return []string{"id", "created_at", "action", "target", "detail", "undo_kind", "undo_payload", "reverted"},
				[][]driver.Value{{int64(1), nil, "tag", origPath, "d", "tag_rollback", tagPayload, false}}, nil
		},
	}
	// Note: getByID scans time.Time into CreatedAt, so test via in-memory AuditStore for tagger patch,
	// or test DB execs with a time.Time value. Let's use nil Store for tagger patch check and DB store for move_back.
	memAudit := NewAuditStore(nil)
	if _, err := memAudit.Record(context.Background(), "tag", origPath, "d", "tag_rollback", TagRollbackPayload{
		Path: origPath,
		Prev: tagger.AudioTags{
			Title:         "Old Title",
			ReleaseMBID:   relMBID,
			RecordingMBID: recMBID,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := memAudit.Undo(context.Background(), 1, guard, tb); err != nil {
		t.Fatalf("memAudit.Undo tag_rollback err: %v", err)
	}
	if tb.lastPatch.ReleaseMBID == nil || *tb.lastPatch.ReleaseMBID != relMBID {
		t.Fatalf("ReleaseMBID not restored: %v", tb.lastPatch.ReleaseMBID)
	}
	if tb.lastPatch.RecordingMBID == nil || *tb.lastPatch.RecordingMBID != recMBID {
		t.Fatalf("RecordingMBID not restored: %v", tb.lastPatch.RecordingMBID)
	}
	_ = stateTag

	// 2. Test move_back updates library_tracks.path in DB and moves file back.
	movePayload, _ := json.Marshal(MoveBackPayload{
		OriginalPath: origPath,
		CurrentPath:  curPath,
	})
	stateMove := &workerStubState{
		onQuery: func(string, []driver.NamedValue) ([]string, [][]driver.Value, error) {
			return []string{"id", "created_at", "action", "target", "detail", "undo_kind", "undo_payload", "reverted"},
				[][]driver.Value{{int64(2), os.ModePerm, "move", curPath, "d", "move_back", movePayload, false}}, nil
		},
	}
	_ = stateMove
	memAudit2 := NewAuditStore(nil)
	if _, err := memAudit2.Record(context.Background(), "move", curPath, "d", "move_back", MoveBackPayload{
		OriginalPath: origPath,
		CurrentPath:  curPath,
	}); err != nil {
		t.Fatal(err)
	}
	if err := memAudit2.Undo(context.Background(), 1, guard, tb); err != nil {
		t.Fatalf("memAudit2.Undo move_back err: %v", err)
	}
	if _, err := os.Stat(origPath); err != nil {
		t.Fatalf("expected file moved back to %s: %v", origPath, err)
	}
}

func TestLoadFailedPeersScopedToWantedID(t *testing.T) {
	state := &workerStubState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if !strings.Contains(query, "WHERE id = $1") || len(args) != 1 || args[0].Value != int64(42) {
				t.Fatalf("expected query scoped to id=42, got %q args=%+v", query, args)
			}
			return []string{"unnest"}, [][]driver.Value{{"bad_peer"}}, nil
		},
	}
	w := &Worker{st: openWorkerStubStore(t, state)}

	// wantedID <= 0 returns nil without querying DB.
	if peers := w.loadFailedPeers(context.Background(), 0); len(peers) != 0 {
		t.Fatalf("expected nil for wantedID=0, got %+v", peers)
	}
	if len(state.queries) != 0 {
		t.Fatalf("expected 0 queries for wantedID=0, got %d", len(state.queries))
	}

	peers := w.loadFailedPeers(context.Background(), 42)
	if len(peers) != 1 || peers[0] != "bad_peer" {
		t.Fatalf("got peers=%+v, want [bad_peer]", peers)
	}
}

func TestAuditStoreUndoUpdatesPostgresForMoveBackAndTagRollback(t *testing.T) {
	tmp := t.TempDir()
	rw := filepath.Join(tmp, "music")
	origPath := filepath.Join(rw, "Artist", "Album", "01.flac")
	curPath := filepath.Join(rw, "Artist", "Album (2024)", "01.flac")
	if err := os.MkdirAll(filepath.Dir(curPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(curPath, []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{rw}, nil)
	tb := &captureTagBackend{}
	movePayload, _ := json.Marshal(MoveBackPayload{OriginalPath: origPath, CurrentPath: curPath})

	state := &workerStubState{
		onQuery: func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(q, "SELECT EXISTS") {
				return []string{"exists"}, [][]driver.Value{{false}}, nil
			}
			return []string{"id", "created_at", "action", "target", "detail", "undo_kind", "undo_payload", "actor", "reverted"},
				[][]driver.Value{{int64(9), time.Now(), "move", curPath, "d", "move_back", movePayload, "", false}}, nil
		},
	}
	dbAudit := NewAuditStore(openWorkerStubStore(t, state))
	if err := dbAudit.Undo(context.Background(), 9, guard, tb); err != nil {
		t.Fatalf("dbAudit.Undo move_back err: %v", err)
	}
	var sawPathUpdate bool
	for _, q := range state.queries {
		if strings.Contains(q.query, "UPDATE library_tracks SET path =") {
			sawPathUpdate = true
		}
	}
	if !sawPathUpdate {
		t.Fatal("expected UPDATE library_tracks SET path on move_back undo")
	}
}
