package app

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

type uploadTestQueue struct {
	enqueued []string
}

func (q *uploadTestQueue) Enqueue(_ context.Context, kind string, _ any, _ time.Time) (int64, error) {
	q.enqueued = append(q.enqueued, kind)
	return int64(len(q.enqueued)), nil
}

func (q *uploadTestQueue) EnqueueIdempotent(_ context.Context, kind string, _ any, _, _ string, _ time.Time) (int64, error) {
	q.enqueued = append(q.enqueued, kind)
	return int64(len(q.enqueued)), nil
}

func (q *uploadTestQueue) ClaimNext(context.Context, time.Duration) (*worker.Job, error) {
	return nil, nil
}
func (q *uploadTestQueue) Complete(context.Context, int64) error             { return nil }
func (q *uploadTestQueue) Fail(context.Context, int64, error) error          { return nil }
func (q *uploadTestQueue) SweepExpiredLeases(context.Context) (int64, error) { return 0, nil }
func (q *uploadTestQueue) IsQueuePaused(context.Context) (bool, error)       { return false, nil }
func (q *uploadTestQueue) SetQueuePaused(context.Context, bool) error        { return nil }

func TestStartUploadExtractEnqueuesDurableJob(t *testing.T) {
	q := &uploadTestQueue{}
	b := NewStoreBackend(context.Background(), nil, q, nil, nil)
	b.StartUploadExtract("sess-extract-1")
	if len(q.enqueued) != 1 || q.enqueued[0] != worker.JobKindUploadExtract {
		t.Fatalf("enqueued = %v, want [%s]", q.enqueued, worker.JobKindUploadExtract)
	}
}

func TestGroupUploadTracksStripsDiscFolders(t *testing.T) {
	tracks := []UploadTrackPreview{
		{RelPath: "OST/Disc 1/01.flac", Title: "Opening", Artist: "Composer", Album: "Uploaded Album", AlbumArtist: "Composer", Disc: 1, Track: 1},
		{RelPath: "OST/CD02/01.flac", Title: "Ending", Artist: "Composer", Album: "Uploaded Album", AlbumArtist: "Composer", Disc: 2, Track: 1},
	}
	groups := GroupUploadTracksByAlbum(tracks)
	if len(groups) != 1 {
		t.Fatalf("got %d groups, want 1: %+v", len(groups), groups)
	}
	if !groups[0].MultiDisc {
		t.Fatalf("expected MultiDisc=true on grouped OST: %+v", groups[0])
	}
	if len(groups[0].Tracks) != 2 {
		t.Fatalf("got %d tracks in group, want 2", len(groups[0].Tracks))
	}
}

func TestArchiveBudgetLimitsAreConfigurable(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "tiny.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte("hello world"))
	}
	_ = zw.Close()
	_ = f.Close()

	// Exceeds entry limit of 2.
	err = extractZipSafeWithBudget(zipPath, filepath.Join(dir, "out1"), &archiveBudget{
		remainingBytes:   1 << 20,
		remainingEntries: 2,
	})
	if err == nil {
		t.Fatal("expected error when archive exceeds max entry count")
	}

	// Exceeds byte limit of 10 bytes.
	err = extractZipSafeWithBudget(zipPath, filepath.Join(dir, "out2"), &archiveBudget{
		remainingBytes:   10,
		remainingEntries: 100,
	})
	if err == nil {
		t.Fatal("expected error when archive exceeds max extracted size")
	}

	// Succeeds when budget is sufficient.
	err = extractZipSafeWithBudget(zipPath, filepath.Join(dir, "out3"), &archiveBudget{
		remainingBytes:   1 << 20,
		remainingEntries: 10,
	})
	if err != nil {
		t.Fatalf("expected extract success within budget, got: %v", err)
	}
}

func TestRunUploadExtractZeroMBCallsAndReadyForReview(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	sessID := "deadbeef12340001"
	rawDir := filepath.Join(root, ".uploads", sessID, "raw")
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		t.Fatalf("mkdir raw: %v", err)
	}
	// Minimal FLAC-named placeholder file (tags fallback to filename).
	if err := os.WriteFile(filepath.Join(rawDir, "01 - Track One.flac"), []byte("fLaC"), 0o644); err != nil {
		t.Fatalf("write flac: %v", err)
	}

	b := NewStoreBackend(ctx, nil, nil, nil, nil)
	b.directoryCfg.StagingRoot = root
	failCat := &failIfCalledCatalog{}
	b.SetCatalogFetcher(failCat)
	b.SetUploadPipelineConfig(UploadPipelineConfig{
		MaxExtractBytes:    16 << 20,
		MaxExtractEntries:  100,
		MinFreeMiB:         1,
		ProbeWorkers:       2,
		ExtractIdleTimeout: 30 * time.Second,
	})
	_ = b.SaveUploadSession(ctx, &UploadSession{
		ID:     sessID,
		Status: "extracting",
	})

	if err := b.RunUploadExtractJob(ctx, sessID); err != nil {
		t.Fatalf("RunUploadExtractJob: %v", err)
	}
	if failCat.called != 0 {
		t.Fatalf("expected 0 MusicBrainz calls during extraction, got %d", failCat.called)
	}
	sess, err := b.LoadUploadSession(ctx, sessID)
	if err != nil {
		t.Fatalf("LoadUploadSession: %v", err)
	}
	if sess.Status != "ready" || sess.Phase != "ready_for_review" {
		t.Fatalf("session status/phase = %q/%q, want ready/ready_for_review", sess.Status, sess.Phase)
	}
	if len(sess.Tracks) != 1 || sess.Tracks[0].SizeBytes != 4 {
		t.Fatalf("expected 1 probed track with SizeBytes=4, got %+v", sess.Tracks)
	}
}

func TestStartUploadImportEnqueuesDurableJobAndCleansPartFiles(t *testing.T) {
	q := &uploadTestQueue{}
	b := NewStoreBackend(context.Background(), nil, q, nil, nil)
	b.StartUploadImport("deadbeef12340002", UploadImportRequest{Mode: "library"})
	if len(q.enqueued) != 1 || q.enqueued[0] != worker.JobKindUploadImport {
		t.Fatalf("enqueued = %v, want [%s]", q.enqueued, worker.JobKindUploadImport)
	}

	dir := t.TempDir()
	part := filepath.Join(dir, "01 - Track.flac.part")
	keep := filepath.Join(dir, "01 - Track.flac")
	_ = os.WriteFile(part, []byte("partial"), 0o644)
	_ = os.WriteFile(keep, []byte("real"), 0o644)
	removed := CleanupOrphanPartFiles(dir)
	if removed != 1 {
		t.Fatalf("CleanupOrphanPartFiles = %d, want 1", removed)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatalf("expected orphan .part file removed")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("expected real audio file preserved: %v", err)
	}
}
