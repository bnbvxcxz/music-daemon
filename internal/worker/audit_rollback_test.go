package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestAuditFileRestoreBackupAndHashConflict(t *testing.T) {
	root := t.TempDir()
	music := filepath.Join(root, "music")
	staging := filepath.Join(root, "staging")
	if err := os.MkdirAll(filepath.Join(music, "Artist", "Album"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{music, staging}, nil)
	audit := NewAuditStore(nil)
	ctx := domain.WithActor(context.Background(), "alice")

	// 1. Overwrite existing cover with staged backup; external modification must refuse undo.
	cover := filepath.Join(music, "Artist", "Album", "cover.jpg")
	if err := os.WriteFile(cover, []byte("original-cover"), 0o644); err != nil {
		t.Fatal(err)
	}
	bak, existed, err := StageBackupBeforeOverwrite(ctx, cover, staging, guard)
	if err != nil || !existed || bak == "" {
		t.Fatalf("StageBackupBeforeOverwrite = (%q, %v, %v)", bak, existed, err)
	}
	if err := tagger.AtomicWriteFile(ctx, cover, []byte("alice-cover"), 0o644, guard); err != nil {
		t.Fatal(err)
	}
	hash, err := FileSHA256(cover)
	if err != nil {
		t.Fatal(err)
	}
	id1, err := audit.Record(ctx, "cover_write", cover, "updated cover", UndoKindFileRestore, FileRestorePayload{
		TargetPath:     cover,
		BackupPath:     bak,
		ExistedBefore:  true,
		ExpectedSHA256: hash,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate external edit after Alice's mutation -> Undo must reject!
	if err := os.WriteFile(cover, []byte("externally-edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := audit.Undo(ctx, id1, guard, nil); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("expected hash conflict refusal on external edit, got %v", err)
	}
	got, _ := os.ReadFile(cover)
	if string(got) != "externally-edited" {
		t.Fatalf("external edit was overwritten: %q", string(got))
	}

	// Restore matching hash -> Undo restores original-cover.
	if err := os.WriteFile(cover, []byte("alice-cover"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := audit.Undo(ctx, id1, guard, nil); err != nil {
		t.Fatalf("Undo after matching hash failed: %v", err)
	}
	restored, _ := os.ReadFile(cover)
	if string(restored) != "original-cover" {
		t.Fatalf("restored cover = %q, want original-cover", string(restored))
	}

	// 2. StageDelete + Undo restores deleted track cleanly.
	track := filepath.Join(music, "Artist", "Album", "01.flac")
	if err := os.WriteFile(track, []byte("audio-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	delPayload, deleted, err := StageDelete(ctx, track, staging, guard)
	if err != nil || !deleted {
		t.Fatalf("StageDelete = (%+v, %v, %v)", delPayload, deleted, err)
	}
	if _, statErr := os.Stat(track); !os.IsNotExist(statErr) {
		t.Fatalf("expected %s deleted on disk", track)
	}
	id2, err := audit.Record(ctx, "delete_track", track, "deleted track", UndoKindFileRestore, delPayload)
	if err != nil {
		t.Fatal(err)
	}
	if err := audit.Undo(ctx, id2, guard, nil); err != nil {
		t.Fatalf("Undo delete_track failed: %v", err)
	}
	trackData, err := os.ReadFile(track)
	if err != nil || string(trackData) != "audio-bytes" {
		t.Fatalf("restored track = (%q, %v)", string(trackData), err)
	}
}

func TestAuditRevertByActorAndNewerEntryProtection(t *testing.T) {
	root := t.TempDir()
	music := filepath.Join(root, "music")
	staging := filepath.Join(root, "staging")
	if err := os.MkdirAll(filepath.Join(music, "A"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{music, staging}, nil)
	audit := NewAuditStore(nil)

	ctxAlice := domain.WithActor(context.Background(), "alice")
	ctxBob := domain.WithActor(context.Background(), "bob")

	fileA := filepath.Join(music, "A", "01.lrc")
	fileB := filepath.Join(music, "A", "02.lrc")
	_ = os.WriteFile(fileA, []byte("orig-A"), 0o644)
	_ = os.WriteFile(fileB, []byte("orig-B"), 0o644)

	bakA, _, _ := StageBackupBeforeOverwrite(ctxAlice, fileA, staging, guard)
	_ = os.WriteFile(fileA, []byte("alice-A"), 0o644)
	hA, _ := FileSHA256(fileA)
	_, _ = audit.Record(ctxAlice, "lyrics_update", fileA, "alice edit A", UndoKindFileRestore, FileRestorePayload{
		TargetPath: fileA, BackupPath: bakA, ExistedBefore: true, ExpectedSHA256: hA,
	})

	bakB1, _, _ := StageBackupBeforeOverwrite(ctxAlice, fileB, staging, guard)
	_ = os.WriteFile(fileB, []byte("alice-B"), 0o644)
	hB1, _ := FileSHA256(fileB)
	_, _ = audit.Record(ctxAlice, "lyrics_update", fileB, "alice edit B", UndoKindFileRestore, FileRestorePayload{
		TargetPath: fileB, BackupPath: bakB1, ExistedBefore: true, ExpectedSHA256: hB1,
	})

	// Bob edits fileB afterwards.
	bakB2, _, _ := StageBackupBeforeOverwrite(ctxBob, fileB, staging, guard)
	_ = os.WriteFile(fileB, []byte("bob-B"), 0o644)
	hB2, _ := FileSHA256(fileB)
	_, _ = audit.Record(ctxBob, "lyrics_update", fileB, "bob edit B", UndoKindFileRestore, FileRestorePayload{
		TargetPath: fileB, BackupPath: bakB2, ExistedBefore: true, ExpectedSHA256: hB2,
	})

	// Reverting Alice must revert fileA cleanly and skip fileB (Bob's newer edit must not be clobbered).
	sumAlice, err := audit.RevertByActor(context.Background(), "alice", guard, nil)
	if err != nil {
		t.Fatalf("RevertByActor(alice) error: %v", err)
	}
	if sumAlice.Reverted != 1 || sumAlice.Skipped != 1 {
		t.Fatalf("alice revert summary = %+v, want Reverted=1 Skipped=1", sumAlice)
	}
	gotA, _ := os.ReadFile(fileA)
	gotB, _ := os.ReadFile(fileB)
	if string(gotA) != "orig-A" || string(gotB) != "bob-B" {
		t.Fatalf("unexpected files after alice revert: A=%q B=%q", string(gotA), string(gotB))
	}

	// Reverting Bob first, then Alice completes remaining revert cleanly.
	sumBob, err := audit.RevertByActor(context.Background(), "bob", guard, nil)
	if err != nil || sumBob.Reverted != 1 {
		t.Fatalf("bob revert = (%+v, %v)", sumBob, err)
	}
	sumAlice2, err := audit.RevertByActor(context.Background(), "alice", guard, nil)
	if err != nil || sumAlice2.Reverted != 1 || sumAlice2.Skipped != 0 {
		t.Fatalf("alice second revert = (%+v, %v)", sumAlice2, err)
	}
	gotB2, _ := os.ReadFile(fileB)
	if string(gotB2) != "orig-B" {
		t.Fatalf("fileB after reverting bob then alice = %q, want orig-B", string(gotB2))
	}
}

type failingWriteTagBackend struct {
	memTagBackend
}

func (*failingWriteTagBackend) WriteTags(context.Context, string, tagger.TagPatch) error {
	return errors.New("tag write failed")
}

func TestValidateAndTagStagedQuarantinesOnApplyTagsError(t *testing.T) {
	root := t.TempDir()
	staging := filepath.Join(root, "staging")
	quarantine := filepath.Join(staging, "quarantine")
	_ = os.MkdirAll(staging, 0o755)
	_ = os.MkdirAll(quarantine, 0o755)

	src := filepath.Join(staging, "01.flac")
	if err := os.WriteFile(src, []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{staging}, nil)
	tgr := tagger.New(guard, &failingWriteTagBackend{memTagBackend: memTagBackend{tags: map[string]tagger.AudioTags{
		src: {Title: "Song", Artist: "Artist", DurationMS: 180000, BitrateKbps: 900},
	}}})
	w := &Worker{tagger: tgr, guard: guard}
	err := w.validateAndTagStaged(
		context.Background(),
		src,
		domain.Release{ArtistCredit: "Artist", Title: "Album"},
		domain.TrackManifest{Title: "Song", ArtistCredit: "Artist", Position: 1, DurationMS: 180000},
		quarantine,
	)
	if err == nil {
		t.Fatal("expected ApplyTags error")
	}
	if _, statErr := os.Stat(src); !os.IsNotExist(statErr) {
		t.Fatalf("expected staged file %s to be quarantined on ApplyTags failure", src)
	}
}
