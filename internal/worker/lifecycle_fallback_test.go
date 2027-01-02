package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

type recording404MBClient struct {
	fakeMBClient
}

func (f *recording404MBClient) GetRecording(context.Context, string) (domain.TrackManifest, error) {
	return domain.TrackManifest{}, &mb.APIError{StatusCode: http.StatusNotFound, Body: "recording not found"}
}

type fakeYtdlpCapture struct {
	gotQueries []ytdlp.QueryContext
}

func (f *fakeYtdlpCapture) DownloadRecording(_ context.Context, _ matcher.TrackRequest, qCtx ytdlp.QueryContext, outDir string) (ytdlp.DownloadOutcome, error) {
	f.gotQueries = append(f.gotQueries, qCtx)
	_ = os.MkdirAll(outDir, 0o755)
	p := filepath.Join(outDir, "fallback.flac")
	if err := os.WriteFile(p, []byte("fLaCstubdata"), 0o644); err != nil {
		return ytdlp.DownloadOutcome{}, err
	}
	return ytdlp.DownloadOutcome{FilePath: p}, nil
}

func TestHandleRecordingAcquireFallsBackWhenRecordingMBIDReturns404(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	_ = os.MkdirAll(musicRoot, 0o755)
	_ = os.MkdirAll(stagingRoot, 0o755)

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	yt := &fakeYtdlpCapture{}
	w := NewWorker(
		Config{},
		&store.Store{},
		nil,
		&recording404MBClient{},
		nil,
		yt,
		tagger.New(guard, &stubUpgradeTagBackend{}),
		guard,
		nil,
		nil,
		nil,
	)
	w.SetDirectoryConfig(musicRoot, stagingRoot, nil)

	recMBID := "55555555-5555-4555-8555-555555555555"
	err := w.handleRecordingAcquire(context.Background(), RecordingAcquirePayload{
		RecordingMBID: recMBID,
		ArtistName:    "Artist",
		Title:         "Song",
		PreferYtdlp:   true,
	})
	if err != nil {
		t.Fatalf("expected 404 recording lookup with known artist+title to fall back cleanly, got: %v", err)
	}
	if len(yt.gotQueries) != 1 || yt.gotQueries[0].ArtistName != "Artist" || yt.gotQueries[0].TrackName != "Song" {
		t.Fatalf("expected ytdlp fallback query with Artist / Song, got %+v", yt.gotQueries)
	}

	// Empty artist/title must still fail on 404 rather than downloading empty query.
	err = w.handleRecordingAcquire(context.Background(), RecordingAcquirePayload{
		RecordingMBID: recMBID,
		PreferYtdlp:   true,
	})
	if err == nil {
		t.Fatal("expected error when recording MBID 404s and ArtistName/Title are both empty")
	}
}

type auditRetentionConnector struct {
	revertedPath string
}

func (c auditRetentionConnector) Connect(context.Context) (driver.Conn, error) {
	return c, nil
}
func (c auditRetentionConnector) Driver() driver.Driver { return nil }
func (c auditRetentionConnector) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unused")
}
func (c auditRetentionConnector) Close() error              { return nil }
func (c auditRetentionConnector) Begin() (driver.Tx, error) { return nil, errors.New("unused") }
func (c auditRetentionConnector) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "FROM audit_log") {
		return &auditRetentionRows{cols: []string{"backup_path"}, rows: [][]driver.Value{{c.revertedPath}}}, nil
	}
	return &auditRetentionRows{}, nil
}

type auditRetentionRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *auditRetentionRows) Columns() []string { return r.cols }
func (r *auditRetentionRows) Close() error      { return nil }
func (r *auditRetentionRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestSweepAuditTrashAndUploadsRetention(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	trashDir := filepath.Join(stagingRoot, auditTrashDirName)
	uploadsDir := filepath.Join(stagingRoot, ".uploads")
	_ = os.MkdirAll(musicRoot, 0o755)
	_ = os.MkdirAll(trashDir, 0o755)
	_ = os.MkdirAll(uploadsDir, 0o755)

	revertedPath := filepath.Join(trashDir, "reverted.bak")
	oldTrashPath := filepath.Join(trashDir, "old.del")
	freshTrashPath := filepath.Join(trashDir, "fresh.bak")
	_ = os.WriteFile(revertedPath, []byte("rev"), 0o600)
	_ = os.WriteFile(oldTrashPath, []byte("old"), 0o600)
	_ = os.WriteFile(freshTrashPath, []byte("keep"), 0o600)

	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(oldTrashPath, now.Add(-31*24*time.Hour), now.Add(-31*24*time.Hour))
	_ = os.Chtimes(freshTrashPath, now.Add(-24*time.Hour), now.Add(-24*time.Hour))
	_ = os.Chtimes(revertedPath, now.Add(-1*time.Hour), now.Add(-1*time.Hour))

	doneOldDir := filepath.Join(uploadsDir, "done-old")
	doneFreshDir := filepath.Join(uploadsDir, "done-fresh")
	abandOldDir := filepath.Join(uploadsDir, "abandoned-old")
	for _, d := range []string{doneOldDir, doneFreshDir, abandOldDir} {
		_ = os.MkdirAll(d, 0o755)
	}
	writeSess := func(dir, status string, ts time.Time) {
		b, _ := json.Marshal(map[string]any{"status": status, "updated_at": ts})
		_ = os.WriteFile(filepath.Join(dir, "session.json"), b, 0o644)
	}
	writeSess(doneOldDir, "done", now.Add(-49*time.Hour))
	writeSess(doneFreshDir, "done", now.Add(-12*time.Hour))
	writeSess(abandOldDir, "uploading", now.Add(-50*time.Hour))

	db := sql.OpenDB(auditRetentionConnector{revertedPath: revertedPath})
	t.Cleanup(func() { _ = db.Close() })
	st := store.New(db)
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	w := NewWorker(Config{}, st, nil, nil, nil, nil, nil, guard, nil, nil, nil)
	w.SetDirectoryConfig(musicRoot, stagingRoot, nil)

	trashRemoved, uploadsRemoved := w.SweepAuditTrashAndUploads(context.Background(), now)
	if trashRemoved != 2 || uploadsRemoved != 2 {
		t.Fatalf("expected (trash=2, uploads=2) removed, got (%d, %d)", trashRemoved, uploadsRemoved)
	}
	if _, err := os.Stat(freshTrashPath); err != nil {
		t.Fatalf("expected fresh unreverted backup to remain: %v", err)
	}
	if _, err := os.Stat(doneFreshDir); err != nil {
		t.Fatalf("expected recent completed upload session to remain: %v", err)
	}

	// Verify QuarantineDir is swept by 30d age / 2 GiB cap.
	quarantineDir := filepath.Join(stagingRoot, "quarantine")
	_ = os.MkdirAll(quarantineDir, 0o755)
	oldQ := filepath.Join(quarantineDir, "old.flac")
	freshQ := filepath.Join(quarantineDir, "fresh.flac")
	_ = os.WriteFile(oldQ, []byte("old-q"), 0o600)
	_ = os.WriteFile(freshQ, []byte("fresh-q"), 0o600)
	_ = os.Chtimes(oldQ, now.Add(-31*24*time.Hour), now.Add(-31*24*time.Hour))
	_ = os.Chtimes(freshQ, now.Add(-24*time.Hour), now.Add(-24*time.Hour))

	_, _ = w.SweepAuditTrashAndUploads(context.Background(), now)
	if _, err := os.Stat(oldQ); !os.IsNotExist(err) {
		t.Fatalf("expected >30d quarantine file to be swept, stat err=%v", err)
	}
	if _, err := os.Stat(freshQ); err != nil {
		t.Fatalf("expected fresh quarantine file to remain: %v", err)
	}
}

type pruneCaptureConnector struct {
	execs []string
}

func (c *pruneCaptureConnector) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *pruneCaptureConnector) Driver() driver.Driver                        { return nil }
func (c *pruneCaptureConnector) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *pruneCaptureConnector) Close() error                                 { return nil }
func (c *pruneCaptureConnector) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *pruneCaptureConnector) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.execs = append(c.execs, q)
	return driver.RowsAffected(0), nil
}
func (c *pruneCaptureConnector) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	return &auditRetentionRows{}, nil
}

func TestSweepAuditTrashAndUploadsPrunesDBWhenRootsUnwritable(t *testing.T) {
	conn := &pruneCaptureConnector{}
	db := sql.OpenDB(conn)
	t.Cleanup(func() { _ = db.Close() })
	st := store.New(db)
	w := NewWorker(Config{}, st, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	// No directory config set => rootsWritable() is false (search-only mode).

	trashRemoved, uploadsRemoved := w.SweepAuditTrashAndUploads(context.Background(), time.Now().UTC())
	if trashRemoved != 0 || uploadsRemoved != 0 {
		t.Fatalf("expected 0 FS removals when roots unwritable, got (%d, %d)", trashRemoved, uploadsRemoved)
	}
	var sawJobsPrune, sawPeerPrune bool
	for _, q := range conn.execs {
		if strings.Contains(q, "DELETE FROM jobs") {
			sawJobsPrune = true
		}
		if strings.Contains(q, "DELETE FROM slskd_peer_reputation") {
			sawPeerPrune = true
		}
	}
	if !sawJobsPrune || !sawPeerPrune {
		t.Fatalf("expected pruneDBTables to run in search-only mode (jobs=%v peer=%v), execs=%v", sawJobsPrune, sawPeerPrune, conn.execs)
	}
}
