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
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type ruleGateStub struct {
	mu           sync.Mutex
	primaryType  string
	secondary    []string
	wantedStatus map[int64]string
	wantedErr    map[int64]string
}

func (s *ruleGateStub) exec(query string, args []driver.NamedValue) (driver.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.Contains(query, "UPDATE wanted_items") && strings.Contains(query, "SET status = $2") && len(args) >= 3 {
		id, _ := args[0].Value.(int64)
		status, _ := args[1].Value.(string)
		lastErr, _ := args[2].Value.(string)
		s.wantedStatus[id] = status
		s.wantedErr[id] = lastErr
	}
	return driver.RowsAffected(1), nil
}

func (s *ruleGateStub) query(query string, _ []driver.NamedValue) (driver.Rows, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(query, "FROM release_groups") && strings.Contains(query, "WHERE mbid = $1::uuid"):
		return &sliceRows{
			cols: []string{"mbid", "artist_mbid", "title", "primary_type", "secondary_types", "first_release_date", "monitored"},
			data: [][]driver.Value{{
				"22222222-2222-4222-8222-222222222222",
				"11111111-1111-4111-8111-111111111111",
				"Disallowed Item",
				s.primaryType,
				"{" + strings.Join(s.secondary, ",") + "}",
				"2024-01-01",
				true,
			}},
		}, nil
	case strings.Contains(query, "FROM artist_monitoring_rules amr"):
		return &sliceRows{
			cols: []string{"mode", "preset_id", "preset_name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order", "p_scope", "p_prim", "p_sec", "p_qp", "p_cutoff", "p_max", "p_order"},
			data: [][]driver.Value{{
				"custom", int64(0), "", "selected", "{Album,EP}", "{}", "lossless_preferred", "flac-standard", "", "",
				nil, nil, nil, nil, nil, nil, nil,
			}},
		}, nil
	case strings.Contains(query, "FROM wanted_items") && strings.Contains(query, "WHERE id = $1"):
		return &sliceRows{
			cols: []string{"id", "kind", "release_mbid", "release_group_mbid", "recording_mbid", "artist_name", "title", "status", "slskd_search_id", "slskd_username", "staged_path", "failed_peers", "last_error", "requested_by", "created_at", "updated_at"},
			data: [][]driver.Value{{
				int64(42), "release", "", "", "", "Artist", "Single", "pending", "", "", "", "{}", "", "artist_monitor", "", "",
			}},
		}, nil
	default:
		return &sliceRows{cols: []string{"v"}}, nil
	}
}

type ruleGateDriver struct{ st *ruleGateStub }

func (d *ruleGateDriver) Open(string) (driver.Conn, error) { return &ruleGateConn{st: d.st}, nil }

type ruleGateConn struct{ st *ruleGateStub }

func (c *ruleGateConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}

func (c *ruleGateConn) Close() error              { return nil }
func (c *ruleGateConn) Begin() (driver.Tx, error) { return &ruleGateTx{}, nil }

func (c *ruleGateConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	return c.st.exec(q, args)
}

func (c *ruleGateConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	return c.st.query(q, nil)
}

type ruleGateTx struct{}

func (t *ruleGateTx) Commit() error   { return nil }
func (t *ruleGateTx) Rollback() error { return nil }

type sliceRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *sliceRows) Columns() []string { return r.cols }
func (r *sliceRows) Close() error      { return nil }
func (r *sliceRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func openRuleGateDB(t *testing.T, st *ruleGateStub) *store.Store {
	t.Helper()
	name := "rulegate_" + strings.ReplaceAll(t.Name(), "/", "_")
	sql.Register(name, &ruleGateDriver{st: st})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("open stub db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return store.New(db)
}

func TestHandleReleaseAcquireSkipsDisallowedAutoQueuedAndPreservesManual(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	stageDir := filepath.Join(root, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicDir}, nil)

	// Fake slskd server returning healthy status so slskdUnavailableForAcquire passes.
	slskdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"server":{"state":"Connected"}}`))
	}))
	defer slskdSrv.Close()
	slCli := slskd.NewClient(slskdSrv.URL, slskd.WithAPIKey("key"))
	tgr := tagger.New(guard, NewFFmpegTagBackend())

	for _, tc := range []struct {
		name      string
		primary   string
		secondary []string
	}{
		{name: "single", primary: "Single"},
		{name: "broadcast", primary: "Broadcast"},
		{name: "remix", primary: "Album", secondary: []string{"Remix"}},
	} {
		t.Run("auto_"+tc.name, func(t *testing.T) {
			stub := &ruleGateStub{
				primaryType:  tc.primary,
				secondary:    tc.secondary,
				wantedStatus: map[int64]string{},
				wantedErr:    map[int64]string{},
			}
			st := openRuleGateDB(t, stub)
			w := NewWorker(Config{MusicRoot: musicDir, StagingRoot: stageDir, MinFreeDiskBytes: -1}, st, &deferSpyQueue{}, errMBClient{err: errors.New("mb should not be called")}, slCli, nil, tgr, guard, nil, nil, nil)
			err := w.handleReleaseAcquire(context.Background(), ReleaseAcquirePayload{
				WantedID:         42,
				ReleaseGroupMBID: "22222222-2222-4222-8222-222222222222",
				ArtistName:       "Artist",
				Title:            "Disallowed",
				Origin:           "artist_monitor",
				AutoQueued:       true,
			})
			if err != nil {
				t.Fatalf("expected nil error when skipping disallowed auto-queued %s, got: %v", tc.name, err)
			}
			if stub.wantedStatus[42] != "canceled" {
				t.Fatalf("expected wanted #42 marked canceled, got %q", stub.wantedStatus[42])
			}
			if !strings.Contains(stub.wantedErr[42], "skipped by monitoring rule") {
				t.Fatalf("expected clear skip reason, got %q", stub.wantedErr[42])
			}
		})
	}

	// Manual grab is NOT canceled even if it's a Single.
	t.Run("manual_single_preserved", func(t *testing.T) {
		stub := &ruleGateStub{
			primaryType:  "Single",
			wantedStatus: map[int64]string{},
			wantedErr:    map[int64]string{},
		}
		st := openRuleGateDB(t, stub)
		w := NewWorker(Config{MusicRoot: musicDir, StagingRoot: stageDir, MinFreeDiskBytes: -1}, st, &deferSpyQueue{}, errMBClient{err: mb.ErrUpstreamPaused}, slCli, nil, tgr, guard, nil, nil, nil)
		err := w.handleReleaseAcquire(context.Background(), ReleaseAcquirePayload{
			WantedID:         43,
			ReleaseGroupMBID: "22222222-2222-4222-8222-222222222222",
			ArtistName:       "Artist",
			Title:            "Manual Single",
			Origin:           "manual",
			Manual:           true,
		})
		if !errors.Is(err, mb.ErrUpstreamPaused) {
			t.Fatalf("expected ErrUpstreamPaused (not skipped), got: %v", err)
		}
		if stub.wantedStatus[43] == "canceled" || stub.wantedStatus[43] == "failed" {
			t.Fatalf("expected manual grab NOT marked canceled or failed on MB pause, got %q", stub.wantedStatus[43])
		}
	})
}

func TestHandleReleaseAcquireDefersWhenNoDownloaderConfigured(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	stageDir := filepath.Join(root, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guard := tagger.NewPathGuard([]string{musicDir}, nil)
	stub := &ruleGateStub{
		primaryType:  "Album",
		wantedStatus: map[int64]string{42: "pending"},
		wantedErr:    map[int64]string{},
	}
	st := openRuleGateDB(t, stub)
	q := &deferSpyQueue{}
	tgr := tagger.New(guard, NewFFmpegTagBackend())

	w := NewWorker(Config{MusicRoot: musicDir, StagingRoot: stageDir, MinFreeDiskBytes: -1}, st, q, errMBClient{err: errors.New("mb should not be called")}, nil, nil, tgr, guard, nil, nil, nil)
	payloadBytes, _ := json.Marshal(ReleaseAcquirePayload{
		WantedID:         42,
		ReleaseGroupMBID: "22222222-2222-4222-8222-222222222222",
		ArtistName:       "Artist",
		Title:            "Album",
		Manual:           true,
	})
	job := &Job{ID: 9, Kind: JobKindReleaseAcquire, Payload: payloadBytes, Attempts: 3, MaxAttempts: 3}
	err := w.Dispatch(context.Background(), job)
	if !errors.Is(err, ErrNoDownloaderConfigured) {
		t.Fatalf("expected ErrNoDownloaderConfigured, got: %v", err)
	}
	w.handleDispatchError(context.Background(), job, time.Millisecond, err)
	if q.deferCalls != 1 || q.failCalls != 0 {
		t.Fatalf("expected job deferred (deferCalls=%d, failCalls=%d)", q.deferCalls, q.failCalls)
	}
	if stub.wantedStatus[42] != "pending" {
		t.Fatalf("expected wanted #42 kept pending, got %q", stub.wantedStatus[42])
	}
}

func TestUsageSchedulerNormalizeSleepConfig(t *testing.T) {
	s := NewUsageScheduler(SleepConfig{}, time.Now())
	c1 := s.Config()
	s.UpdateConfig(SleepConfig{})
	c2 := s.Config()
	if c1.WindowStart != c2.WindowStart || c1.WindowEnd != c2.WindowEnd || c1.IdleGraceMinutes != c2.IdleGraceMinutes {
		t.Fatalf("NewUsageScheduler (%+v) and UpdateConfig (%+v) diverged on empty defaults", c1, c2)
	}
	if c1.WindowStart != "22:00" || c1.WindowEnd != "06:00" || c1.IdleGraceMinutes != 15 {
		t.Fatalf("unexpected normalized defaults: %+v", c1)
	}
}

func TestUsageSchedulerFireWebhookRejectsSSRF(t *testing.T) {
	for _, badURL := range []string{
		"http://127.0.0.1:8080/hook",
		"http://10.0.0.1/hook",
		"http://169.254.169.254/latest/meta-data",
		"file:///etc/passwd",
	} {
		s := NewUsageScheduler(SleepConfig{WebhookURL: badURL}, time.Now())
		if err := s.FireWebhook(context.Background(), "test", nil); err == nil {
			t.Fatalf("expected FireWebhook(%q) to fail SSRF validation", badURL)
		}
	}
}
