package worker

import (
	"compress/gzip"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestDailyBackupRunsWithoutMusicRootOrMediaFiles(t *testing.T) {
	st := &workerStubState{
		onQuery: func(q string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(q, "FROM daemon_state") && len(args) > 0 {
				key, _ := args[0].Value.(string)
				switch key {
				case "daily_backup_config":
					return []string{"value_json", "updated_at"}, [][]driver.Value{
						{`{"enabled":true,"retain_count":7}`, time.Now().UTC()},
					}, nil
				case "default_monitoring_rule":
					return []string{"value_json", "updated_at"}, [][]driver.Value{
						{`{"scope":"all","primary_types":["Album"]}`, time.Now().UTC()},
					}, nil
				case "artist_rule:11111111-1111-4111-8111-111111111111":
					return []string{"value_json", "updated_at"}, [][]driver.Value{
						{`{"scope":"all","primary_types":["Album","EP"]}`, time.Now().UTC()},
					}, nil
				}
			}
			if strings.Contains(q, "FROM artists") {
				return []string{"mbid", "name", "monitored", "last_checked_at"}, [][]driver.Value{
					{"11111111-1111-4111-8111-111111111111", "Monitored Artist", true, nil},
				}, nil
			}
			return nil, nil, nil
		},
	}
	drvName := "worker-daily-backup-" + t.Name()
	sql.Register(drvName, &workerStubDriver{state: st})
	db, err := sql.Open(drvName, "")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	stagingDir := t.TempDir()
	missingMusicRoot := filepath.Join(t.TempDir(), "unmounted-music")
	w := NewWorker(Config{MusicRoot: missingMusicRoot, StagingRoot: stagingDir}, store.New(db), nil, nil, nil, nil, nil, nil, nil, nil, nil)
	if err := w.RunDailyMaintenanceAndBackup(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("RunDailyMaintenanceAndBackup: %v", err)
	}

	matches, err := filepath.Glob(filepath.Join(stagingDir, ".backups", "music-daemon-*.json.gz"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected 1 daily backup archive even with missing music root, got %v (err=%v)", matches, err)
	}
	f, err := os.Open(matches[0])
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer func() { _ = gz.Close() }()
	raw, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	var snap struct {
		Artists     []json.RawMessage `json:"artists"`
		WantedItems []json.RawMessage `json:"wanted_items"`
		DefaultRule json.RawMessage   `json:"default_monitoring_rule"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal backup: %v", err)
	}
	if len(snap.Artists) != 1 || !strings.Contains(string(snap.Artists[0]), `"EP"`) {
		t.Fatalf("expected artist + artist_rule in backup, got %s", string(raw))
	}
	if len(snap.DefaultRule) == 0 {
		t.Fatalf("expected default_monitoring_rule in backup, got %s", string(raw))
	}

	// Second backup within the same second must not collide.
	t1 := time.Date(2026, 12, 26, 3, 0, 0, 1000, time.UTC)
	t2 := time.Date(2026, 12, 26, 3, 0, 0, 2000, time.UTC)
	if err := w.RunDailyMaintenanceAndBackup(context.Background(), t1); err != nil {
		t.Fatalf("backup t1: %v", err)
	}
	if err := w.RunDailyMaintenanceAndBackup(context.Background(), t2); err != nil {
		t.Fatalf("backup t2: %v", err)
	}
	matches2, err := filepath.Glob(filepath.Join(stagingDir, ".backups", "music-daemon-*.json.gz"))
	if err != nil || len(matches2) != 3 {
		t.Fatalf("expected 3 distinct backup files, got %v (err=%v)", matches2, err)
	}
}
