package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
	"golang.org/x/time/rate"
)

func TestFFmpegTagBackendRoundTripAndVariousArtists(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	vgOstDir := filepath.Join(root, "vg-ost")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vgOstDir, 0o755); err != nil {
		t.Fatal(err)
	}

	audioPath := filepath.Join(musicDir, "track.flac")
	genCmd := exec.CommandContext(context.Background(), "ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440", "-t", "1", audioPath)
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("generate test flac: %v (%s)", err, string(out))
	}

	guard := tagger.NewPathGuard([]string{musicDir}, []string{vgOstDir})
	backend := NewFFmpegTagBackend()
	tgr := tagger.New(guard, backend)

	rel := domain.Release{
		MBID:             "11111111-1111-4111-8111-111111111111",
		ReleaseGroupMBID: "22222222-2222-4222-8222-222222222222",
		Title:            "Compilation Vol. 1",
		ArtistCredit:     "Various Artists",
		ArtistMBIDs:      []string{domain.VariousArtistsMBID},
		Country:          "JP",
		Format:           "CD",
		ReleaseDate:      "2020-05-01",
		CatalogNumber:    "CAT-001",
		Label:            "Test Label",
		Tracks: []domain.TrackManifest{
			{
				DiscNumber:    1,
				Position:      3,
				RecordingMBID: "33333333-3333-4333-8333-333333333333",
				Title:         "Guest Song",
				ArtistCredit:  "Guest Artist",
				ArtistMBIDs:   []string{"44444444-4444-4444-8444-444444444444"},
			},
		},
	}

	patch := tagger.PlanReleaseTags(rel, rel.Tracks[0], nil)
	diff, err := tgr.ApplyTags(context.Background(), audioPath, patch, tagger.ApplyOptions{})
	if err != nil {
		t.Fatalf("ApplyTags failed: %v", err)
	}
	if !diff.Applied {
		t.Fatalf("expected diff.Applied=true")
	}

	got, err := tgr.ReadTags(context.Background(), audioPath)
	if err != nil {
		t.Fatalf("ReadTags failed: %v", err)
	}
	if got.Title != "Guest Song" {
		t.Fatalf("Title = %q, want Guest Song", got.Title)
	}
	if got.Artist != "Guest Artist" {
		t.Fatalf("Artist = %q, want Guest Artist (must preserve per-track credit)", got.Artist)
	}
	if got.AlbumArtist != "Various Artists" {
		t.Fatalf("AlbumArtist = %q, want Various Artists", got.AlbumArtist)
	}
	if got.ReleaseMBID != rel.MBID || got.RecordingMBID != rel.Tracks[0].RecordingMBID || got.ReleaseGroupMBID != rel.ReleaseGroupMBID {
		t.Fatalf("MBIDs mismatch: %+v", got)
	}
	if got.DurationMS <= 0 {
		t.Fatalf("expected positive DurationMS, got %d", got.DurationMS)
	}
}

func TestComputeBackoffAndPostgresQueueSQL(t *testing.T) {
	if got := ComputeBackoff(1, 30*time.Second, time.Hour); got < 30*time.Second || got > 36*time.Second {
		t.Fatalf("attempt 1 backoff = %v, want [30s, 36s]", got)
	}
	if got := ComputeBackoff(2, 30*time.Second, time.Hour); got < 60*time.Second || got > 72*time.Second {
		t.Fatalf("attempt 2 backoff = %v, want [60s, 72s]", got)
	}
	if got := ComputeBackoff(20, 30*time.Second, time.Hour); got != time.Hour {
		t.Fatalf("attempt 20 backoff = %v, want 1h cap", got)
	}

	state := &queueStubState{
		job: &Job{
			ID:          42,
			Kind:        JobKindLibraryScan,
			Payload:     json.RawMessage(`{"reason":"test"}`),
			Status:      domain.JobStatusPending,
			Attempts:    0,
			MaxAttempts: 3,
			RunAt:       time.Now().UTC(),
		},
	}
	db := openQueueStubDB(t, state)
	q := NewPostgresQueue(store.New(db))

	claimed, err := q.ClaimNext(context.Background(), 2*time.Minute)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if claimed == nil || claimed.ID != 42 || claimed.Attempts != 1 {
		t.Fatalf("unexpected claimed job: %+v", claimed)
	}
	foundSkip := false
	for _, q := range state.queries {
		if strings.Contains(q, "FOR UPDATE SKIP LOCKED") {
			foundSkip = true
			break
		}
	}
	if !foundSkip {
		t.Fatalf("expected FOR UPDATE SKIP LOCKED in claim queries, got %v", state.queries)
	}
	if err := q.Fail(context.Background(), 42, errors.New("boom")); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	if state.job.Status != domain.JobStatusPending {
		t.Fatalf("expected job to be requeued as pending, got %s", state.job.Status)
	}
	if _, err := q.SweepExpiredLeases(context.Background()); err != nil {
		t.Fatalf("SweepExpiredLeases: %v", err)
	}
}

func TestWorkerReleaseAndRecordingPipelines(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	vgOstRoot := filepath.Join(root, "vg-ost")
	for _, d := range []string{musicRoot, stagingRoot, vgOstRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	stagedRelDir := filepath.Join(stagingRoot, "peerA", "Album")
	if err := os.MkdirAll(stagedRelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stagedTrack := filepath.Join(stagedRelDir, "01 - Opening.flac")
	if err := os.WriteFile(stagedTrack, []byte("flac-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	ytStaged := filepath.Join(stagingRoot, "yt-track.m4a")
	if err := os.WriteFile(ytStaged, []byte("m4a-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, []string{vgOstRoot})
	memBackend := &memTagBackend{tags: map[string]tagger.AudioTags{}}
	tgr := tagger.New(guard, memBackend)

	memQ := &memJobQueue{}
	sub := &fakeSubsonic{}

	rel := domain.Release{
		MBID:             "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		ReleaseGroupMBID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		Title:            "Debut Album",
		ArtistCredit:     "Test Artist",
		ReleaseDate:      "2022-01-01",
		Tracks: []domain.TrackManifest{
			{
				DiscNumber:    1,
				Position:      1,
				RecordingMBID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
				Title:         "Opening",
				ArtistCredit:  "Test Artist",
				DurationMS:    180000,
			},
		},
	}

	fakeMB := &fakeMBClient{release: rel}
	fakeSlskd := &fakeSlskdClient{
		searchResp: slskd.Search{
			IsComplete: true,
			Responses: []slskd.SearchResponse{
				{
					Username: "peerA",
					Files: []slskd.SearchFile{
						{Filename: `@@peerA\Test Artist\Debut Album\01 - Opening.flac`, Size: 15000000, Length: 180},
					},
				},
			},
		},
		translateMap: map[string]string{
			`@@peerA\Test Artist\Debut Album\01 - Opening.flac`: stagedTrack,
		},
	}
	fakeYtdlp := &fakeYtdlpClient{path: ytStaged}
	scn := scanner.New(scanner.RootConfig{WritableRoots: []string{musicRoot}, ReadOnlyRoots: []string{vgOstRoot}}, memBackend)

	w := NewWorker(Config{
		MusicRoot:   musicRoot,
		StagingRoot: stagingRoot,
	}, nil, memQ, fakeMB, fakeSlskd, fakeYtdlp, tgr, guard, scn, lyrics.NewService(nil, guard), sub)

	// 1. Test release_acquire
	_, _ = memQ.Enqueue(context.Background(), JobKindReleaseAcquire, ReleaseAcquirePayload{
		ReleaseMBID: rel.MBID,
		ArtistName:  "Test Artist",
		Title:       "Debut Album",
	}, time.Now())

	worked, err := w.RunOnce(context.Background())
	if err != nil || !worked {
		t.Fatalf("RunOnce release_acquire failed: worked=%v err=%v", worked, err)
	}

	expectedDest := tagger.BuildTrackPath(musicRoot, "Test Artist", "Debut Album", 1, 1, "Opening", ".flac", false)
	if _, err := os.Stat(expectedDest); err != nil {
		t.Fatalf("expected imported file at %s: %v", expectedDest, err)
	}
	if sub.scans != 1 {
		t.Fatalf("expected 1 subsonic scan trigger, got %d", sub.scans)
	}
	if memBackend.tags[stagedTrack].ReleaseMBID != rel.MBID {
		t.Fatalf("expected ReleaseMBID tag on staged file before move, got %+v", memBackend.tags[stagedTrack])
	}

	// Drain lyrics_backfill enqueued by release_acquire (st is nil so it no-ops cleanly).
	_, _ = w.RunOnce(context.Background())

	// 2. Test recording_acquire with yt-dlp fallback
	_, _ = memQ.Enqueue(context.Background(), JobKindRecordingAcquire, RecordingAcquirePayload{
		RecordingMBID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd",
		ArtistName:    "Solo Artist",
		Title:         "Loosie Track",
		PreferYtdlp:   true,
	}, time.Now())
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce recording_acquire failed: %v", err)
	}
	expectedLoosie := tagger.BuildTrackPath(musicRoot, "Solo Artist", "Singles", 1, 1, "Loosie Track", ".m4a", false)
	if _, err := os.Stat(expectedLoosie); err != nil {
		t.Fatalf("expected loosie at %s: %v", expectedLoosie, err)
	}

	_, _ = w.RunOnce(context.Background()) // drain recording lyrics_backfill

	// 3. Test library_scan
	_, _ = memQ.Enqueue(context.Background(), JobKindLibraryScan, LibraryScanPayload{Reason: "test"}, time.Now())
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce library_scan failed: %v", err)
	}
}

func TestMBAdapterListArtistReleaseGroupsAndDefaultFilter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"release-groups": []map[string]any{
				{"id": "11111111-1111-4111-8111-111111111111", "title": "Studio LP", "primary-type": "Album", "secondary-types": []string{}},
				{"id": "22222222-2222-4222-8222-222222222222", "title": "Live LP", "primary-type": "Album", "secondary-types": []string{"Live"}},
				{"id": "33333333-3333-4333-8333-333333333333", "title": "Some EP", "primary-type": "EP", "secondary-types": []string{}},
			},
		})
	}))
	defer srv.Close()

	adapter := NewMBAdapter(mb.NewClient(mb.WithBaseURL(srv.URL), mb.WithUserAgent("test-ua"), mb.WithRateLimiter(rate.NewLimiter(rate.Inf, 1))), "", "")

	rgs, err := adapter.ListArtistReleaseGroups(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("ListArtistReleaseGroups: %v", err)
	}
	var monitored []domain.ReleaseGroup
	for _, rg := range rgs {
		if IsDefaultMonitoredReleaseGroup(rg) {
			monitored = append(monitored, rg)
		}
	}
	if len(monitored) != 2 || monitored[0].Title != "Studio LP" || monitored[1].Title != "Some EP" {
		t.Fatalf("expected Studio LP and Some EP monitored, got %+v", monitored)
	}
}

// --- Test Fakes ---

type memTagBackend struct {
	mu   sync.Mutex
	tags map[string]tagger.AudioTags
}

func (m *memTagBackend) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tags[path], nil
}

func (m *memTagBackend) WriteTags(_ context.Context, path string, patch tagger.TagPatch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := m.tags[path]
	if patch.Title != nil {
		cur.Title = *patch.Title
	}
	if patch.Artist != nil {
		cur.Artist = *patch.Artist
	}
	if patch.AlbumArtist != nil {
		cur.AlbumArtist = *patch.AlbumArtist
	}
	if patch.Album != nil {
		cur.Album = *patch.Album
	}
	if patch.ReleaseMBID != nil {
		cur.ReleaseMBID = *patch.ReleaseMBID
	}
	if patch.RecordingMBID != nil {
		cur.RecordingMBID = *patch.RecordingMBID
	}
	if patch.Genres != nil {
		cur.Genres = append([]string(nil), (*patch.Genres)...)
	}
	m.tags[path] = cur
	return nil
}

type memJobQueue struct {
	mu     sync.Mutex
	jobs   []*Job
	seq    int64
	paused bool
}

func (q *memJobQueue) Enqueue(_ context.Context, kind string, payload any, runAt time.Time) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.seq++
	raw, _ := json.Marshal(payload)
	q.jobs = append(q.jobs, &Job{
		ID:          q.seq,
		Kind:        kind,
		Payload:     raw,
		Status:      domain.JobStatusPending,
		MaxAttempts: 3,
		RunAt:       runAt,
	})
	return q.seq, nil
}

func (q *memJobQueue) ClaimNext(_ context.Context, _ time.Duration) (*Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.Status == domain.JobStatusPending {
			j.Status = domain.JobStatusRunning
			j.Attempts++
			return j, nil
		}
	}
	return nil, nil
}

func (q *memJobQueue) Complete(_ context.Context, jobID int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.ID == jobID {
			j.Status = domain.JobStatusCompleted
		}
	}
	return nil
}

func (q *memJobQueue) Fail(_ context.Context, jobID int64, err error) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range q.jobs {
		if j.ID == jobID {
			j.Status = domain.JobStatusFailed
			if err != nil {
				j.LastError = err.Error()
			}
		}
	}
	return nil
}

func (q *memJobQueue) EnqueueIdempotent(ctx context.Context, kind string, payload any, _, _ string, runAt time.Time) (int64, error) {
	return q.Enqueue(ctx, kind, payload, runAt)
}
func (q *memJobQueue) SweepExpiredLeases(_ context.Context) (int64, error) { return 0, nil }
func (q *memJobQueue) IsQueuePaused(_ context.Context) (bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.paused, nil
}

func (q *memJobQueue) SetQueuePaused(_ context.Context, paused bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.paused = paused
	return nil
}

type fakeMBClient struct{ release domain.Release }

func (f *fakeMBClient) GetRelease(context.Context, string) (domain.Release, error) {
	return f.release, nil
}

func (f *fakeMBClient) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return f.release, nil
}

func (f *fakeMBClient) ListArtistReleaseGroups(context.Context, string) ([]domain.ReleaseGroup, error) {
	return nil, nil
}

type fakeSlskdClient struct {
	searchResp   slskd.Search
	translateMap map[string]string
	failUsers    map[string]error
	deleted      []string
}

func (f *fakeSlskdClient) SearchAndPoll(context.Context, string, slskd.SearchOptions) (slskd.Search, error) {
	return f.searchResp, nil
}

func (f *fakeSlskdClient) EnqueueBatch(_ context.Context, username string, files []slskd.EnqueueFile) (slskd.EnqueueResult, error) {
	var trs []slskd.Transfer
	for i, fl := range files {
		trs = append(trs, slskd.Transfer{
			ID:       string(rune('a' + i)),
			Username: username,
			Filename: fl.Filename,
			State:    "Completed, Succeeded",
		})
	}
	return slskd.EnqueueResult{Username: username, Transfers: trs}, nil
}

func (f *fakeSlskdClient) WaitForTransfers(_ context.Context, user string, _ []string) ([]slskd.Transfer, error) {
	if err := f.failUsers[user]; err != nil {
		return nil, err
	}
	return nil, nil
}

func (f *fakeSlskdClient) DeleteTransfer(_ context.Context, user, id string, _ bool) error {
	f.deleted = append(f.deleted, user+":"+id)
	return nil
}

func (f *fakeSlskdClient) TranslatePath(remotePath string) (string, error) {
	if p, ok := f.translateMap[remotePath]; ok {
		return p, nil
	}
	return remotePath, nil
}

type fakeYtdlpClient struct{ path string }

func (f *fakeYtdlpClient) DownloadRecording(context.Context, matcher.TrackRequest, ytdlp.QueryContext, string) (ytdlp.DownloadOutcome, error) {
	return ytdlp.DownloadOutcome{FilePath: f.path}, nil
}

type fakeSubsonic struct{ scans int }

func (f *fakeSubsonic) TriggerScan() { f.scans++ }

// --- SQL Driver Stub for PostgresQueue ---

type queueStubState struct {
	mu      sync.Mutex
	job     *Job
	queries []string
}

var (
	qStubOnce   sync.Once
	qStubMu     sync.Mutex
	qStubStates = map[string]*queueStubState{}
)

func openQueueStubDB(t *testing.T, state *queueStubState) *sql.DB {
	t.Helper()
	qStubOnce.Do(func() { sql.Register("worker-queue-stub", &qStubDriver{}) })
	dsn := t.Name()
	qStubMu.Lock()
	qStubStates[dsn] = state
	qStubMu.Unlock()
	db, err := sql.Open("worker-queue-stub", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		qStubMu.Lock()
		delete(qStubStates, dsn)
		qStubMu.Unlock()
	})
	return db
}

type qStubDriver struct{}

func (d *qStubDriver) Open(name string) (driver.Conn, error) {
	qStubMu.Lock()
	st := qStubStates[name]
	qStubMu.Unlock()
	return &qStubConn{state: st}, nil
}

type qStubConn struct{ state *queueStubState }

func (c *qStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not implemented") }
func (c *qStubConn) Close() error                        { return nil }
func (c *qStubConn) Begin() (driver.Tx, error)           { return &qStubTx{}, nil }

func (c *qStubConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	c.state.queries = append(c.state.queries, query)
	if strings.Contains(query, "SET status = 'running'") && c.state.job != nil {
		c.state.job.Status = domain.JobStatusRunning
		c.state.job.Attempts++
	} else if strings.Contains(query, "SET status = 'pending'") && c.state.job != nil {
		c.state.job.Status = domain.JobStatusPending
	}
	return driver.RowsAffected(1), nil
}

func (c *qStubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	c.state.queries = append(c.state.queries, query)
	if strings.Contains(query, "FOR UPDATE SKIP LOCKED") {
		j := c.state.job
		if strings.Contains(query, "RETURNING") {
			j.Status = domain.JobStatusRunning
			j.Attempts++
		}
		return &qStubRows{
			cols: []string{"id", "kind", "payload", "status", "attempts", "max_attempts", "run_at", "lease_expires_at", "last_error"},
			rows: [][]driver.Value{{j.ID, j.Kind, []byte(j.Payload), string(j.Status), int64(j.Attempts), int64(j.MaxAttempts), j.RunAt, nil, ""}},
		}, nil
	}
	if strings.Contains(query, "SELECT attempts, max_attempts FROM jobs") {
		j := c.state.job
		return &qStubRows{
			cols: []string{"attempts", "max_attempts"},
			rows: [][]driver.Value{{int64(j.Attempts), int64(j.MaxAttempts)}},
		}, nil
	}
	return &qStubRows{}, nil
}

type qStubTx struct{}

func (t *qStubTx) Commit() error   { return nil }
func (t *qStubTx) Rollback() error { return nil }

type qStubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *qStubRows) Columns() []string { return r.cols }
func (r *qStubRows) Close() error      { return nil }
func (r *qStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestQueuePauseAndPeerRejectionFallback(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	_ = os.MkdirAll(musicRoot, 0o755)
	_ = os.MkdirAll(stagingRoot, 0o755)

	stagedB := filepath.Join(stagingRoot, "peerB", "01 - Opening.flac")
	_ = os.MkdirAll(filepath.Dir(stagedB), 0o755)
	_ = os.WriteFile(stagedB, []byte("flac"), 0o644)

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	memBackend := &memTagBackend{tags: map[string]tagger.AudioTags{}}
	tgr := tagger.New(guard, memBackend)
	memQ := &memJobQueue{}

	rel := domain.Release{
		MBID:         "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		Title:        "Debut Album",
		ArtistCredit: "Test Artist",
		Tracks:       []domain.TrackManifest{{DiscNumber: 1, Position: 1, Title: "Opening", ArtistCredit: "Test Artist", DurationMS: 180000}},
	}
	fakeSlskd := &fakeSlskdClient{
		searchResp: slskd.Search{
			IsComplete: true,
			Responses: []slskd.SearchResponse{
				{Username: "peerA", Files: []slskd.SearchFile{{Filename: `@@peerA\Test Artist\Debut Album\01 - Opening.flac`, Size: 15000000, Length: 180}}},
				{Username: "peerB", Files: []slskd.SearchFile{{Filename: `@@peerB\Test Artist\Debut Album\01 - Opening.flac`, Size: 15000000, Length: 180}}},
			},
		},
		failUsers:    map[string]error{"peerA": slskd.ErrPeerRejected},
		translateMap: map[string]string{`@@peerB\Test Artist\Debut Album\01 - Opening.flac`: stagedB},
	}

	w := NewWorker(Config{MusicRoot: musicRoot, StagingRoot: stagingRoot}, nil, memQ, &fakeMBClient{release: rel}, fakeSlskd, nil, tgr, guard, nil, nil, nil)

	_, _ = memQ.Enqueue(context.Background(), JobKindReleaseAcquire, ReleaseAcquirePayload{ReleaseMBID: rel.MBID}, time.Now())
	_ = memQ.SetQueuePaused(context.Background(), true)

	worked, err := w.RunOnce(context.Background())
	if err != nil || worked {
		t.Fatalf("expected paused worker to skip claiming, got worked=%v err=%v", worked, err)
	}

	_ = memQ.SetQueuePaused(context.Background(), false)
	worked, err = w.RunOnce(context.Background())
	if err != nil || !worked {
		t.Fatalf("expected peerB fallback to succeed after peerA rejection, got worked=%v err=%v", worked, err)
	}
	if len(fakeSlskd.deleted) == 0 {
		t.Fatal("expected failed transfer from peerA to be cleaned up")
	}
}
