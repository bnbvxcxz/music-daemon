package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

type roundTripConnector struct {
	onQuery func(string, []driver.NamedValue) ([]string, [][]driver.Value)
	onExec  func(string, []driver.NamedValue) (int64, error)
}

func (c *roundTripConnector) Connect(context.Context) (driver.Conn, error) {
	return &roundTripConn{c: c}, nil
}
func (c *roundTripConnector) Driver() driver.Driver { return nil }

type roundTripConn struct{ c *roundTripConnector }

func (c *roundTripConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *roundTripConn) Close() error                        { return nil }
func (c *roundTripConn) Begin() (driver.Tx, error)           { return &appStubTx{}, nil }
func (c *roundTripConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if c.c.onExec != nil {
		n, err := c.c.onExec(q, args)
		return driver.RowsAffected(n), err
	}
	return driver.RowsAffected(1), nil
}

func (c *roundTripConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.c.onQuery != nil {
		cols, rows := c.c.onQuery(q, args)
		return &appStubRows{cols: cols, rows: rows}, nil
	}
	return &appStubRows{}, nil
}

func newStubDB(
	onQuery func(string, []any) ([]string, [][]any),
	onExec func(string, []any) (int64, error),
) *sql.DB {
	return sql.OpenDB(&roundTripConnector{
		onQuery: func(q string, args []driver.NamedValue) ([]string, [][]driver.Value) {
			if onQuery == nil {
				return nil, nil
			}
			plainArgs := make([]any, len(args))
			for i, a := range args {
				plainArgs[i] = a.Value
			}
			cols, rows := onQuery(q, plainArgs)
			dRows := make([][]driver.Value, len(rows))
			for i, r := range rows {
				dr := make([]driver.Value, len(r))
				for j, v := range r {
					dr[j] = v
				}
				dRows[i] = dr
			}
			return cols, dRows
		},
		onExec: func(q string, args []driver.NamedValue) (int64, error) {
			if onExec == nil {
				return 1, nil
			}
			plainArgs := make([]any, len(args))
			for i, a := range args {
				plainArgs[i] = a.Value
			}
			return onExec(q, plainArgs)
		},
	})
}

func TestBackupExportImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	stateMap := make(map[string]string)
	artistsMap := make(map[string]ArtistRow)
	type stubWanted struct {
		id     int64
		kind   string
		relID  string
		recID  string
		artist string
		title  string
		status string
	}
	var wantedList []stubWanted
	nextWantedID := int64(1)

	tmpRoot := t.TempDir()
	musicDir := filepath.Join(tmpRoot, "music")
	stagingDir := filepath.Join(tmpRoot, "staging")
	roDir := filepath.Join(tmpRoot, "ro")
	for _, d := range []string{musicDir, stagingDir, roDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	makeStubBackend := func() *StoreBackend {
		db := sql.OpenDB(&roundTripConnector{
			onQuery: func(q string, args []driver.NamedValue) ([]string, [][]driver.Value) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.Contains(q, "FROM daemon_state") && strings.Contains(q, "WHERE key = $1") && len(args) > 0:
					k, _ := args[0].Value.(string)
					if v, ok := stateMap[k]; ok {
						return []string{"value", "updated_at"}, [][]driver.Value{{v, time.Now().UTC()}}
					}
					return []string{"value", "updated_at"}, nil
				case strings.Contains(q, "FROM daemon_state"):
					var rows [][]driver.Value
					for k, v := range stateMap {
						rows = append(rows, []driver.Value{k, v})
					}
					return []string{"key", "value_json"}, rows
				case strings.Contains(q, "FROM artists"):
					var rows [][]driver.Value
					for _, a := range artistsMap {
						rows = append(rows, []driver.Value{a.MBID, a.Name, a.Monitored, nil})
					}
					return []string{"mbid", "name", "monitored", "last_checked_at"}, rows
				case strings.Contains(q, "INSERT INTO jobs"):
					return []string{"id"}, [][]driver.Value{{int64(1)}}
				case strings.Contains(q, "INSERT INTO wanted_items"):
					id := nextWantedID
					nextWantedID++
					wantedList = append(wantedList, stubWanted{
						id: id, kind: "release", artist: "RoundTrip Artist", title: "RoundTrip Album", status: string(domain.WantedStatusPending),
					})
					return []string{"id"}, [][]driver.Value{{id}}
				case strings.Contains(q, "FROM wanted_items"):
					now := time.Now().UTC()
					var rows [][]driver.Value
					for _, w := range wantedList {
						rows = append(rows, []driver.Value{
							w.id, w.kind, w.relID, "", w.recID, w.artist, w.title, w.status,
							"", "", "", "{}", "", "", now, now,
						})
					}
					return []string{"id", "kind", "release_mbid", "release_group_mbid", "recording_mbid", "artist_name", "title", "status", "slskd_search_id", "slskd_username", "staged_path", "failed_peers", "last_error", "requested_by", "created_at", "updated_at"}, rows
				default:
					return nil, nil
				}
			},
			onExec: func(q string, args []driver.NamedValue) (int64, error) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.Contains(q, "INSERT INTO daemon_state") && len(args) >= 2:
					k, _ := args[0].Value.(string)
					v, _ := args[1].Value.(string)
					stateMap[k] = v
				case strings.Contains(q, "INSERT INTO artists") && len(args) >= 2:
					mbid, _ := args[0].Value.(string)
					name, _ := args[1].Value.(string)
					artistsMap[mbid] = ArtistRow{MBID: mbid, Name: name, Monitored: true}
				case strings.Contains(q, "UPDATE artists SET monitored") && len(args) >= 2:
					mon, _ := args[0].Value.(bool)
					mbid, _ := args[1].Value.(string)
					if a, ok := artistsMap[mbid]; ok {
						a.Monitored = mon
						artistsMap[mbid] = a
					}
				case strings.Contains(q, "INSERT INTO wanted_items") && len(args) >= 5:
					kind, _ := args[0].Value.(string)
					relID, _ := args[1].Value.(string)
					recID, _ := args[2].Value.(string)
					artist, _ := args[3].Value.(string)
					title, _ := args[4].Value.(string)
					wantedList = append(wantedList, stubWanted{
						id: nextWantedID, kind: kind, relID: relID, recID: recID,
						artist: artist, title: title, status: string(domain.WantedStatusPending),
					})
					nextWantedID++
				}
				return 1, nil
			},
		})
		t.Cleanup(func() { _ = db.Close() })
		st := store.New(db)
		return NewStoreBackend(ctx, st, worker.NewPostgresQueue(st), nil, tagger.NewPathGuard([]string{musicDir, stagingDir}, []string{roDir}))
	}

	b1 := makeStubBackend()
	artistMBID := "11111111-1111-4111-8111-111111111111"
	artistRule := domain.MonitoringRule{Scope: "selected", PrimaryTypes: []string{"Album"}, QualityProfile: "flac_only"}
	defRule := domain.MonitoringRule{Scope: "albums", PrimaryTypes: []string{"Album"}, QualityProfile: "lossless_preferred"}
	pathRules := tagger.DefaultPathRulesConfig()
	pathRules.StandardTemplate = "{{Album Artist}}/{{Album}} ({{Year}})/{{TrackNum}} - {{Title}}"

	if err := b1.SavePathRules(ctx, pathRules, defRule); err != nil {
		t.Fatalf("SavePathRules: %v", err)
	}
	if err := b1.SaveDirectoryConfig(ctx, DirectoryConfig{
		MusicRoot:     musicDir,
		StagingRoot:   stagingDir,
		ReadOnlyRoots: []string{}, // explicitly cleared!
	}); err != nil {
		t.Fatalf("SaveDirectoryConfig: %v", err)
	}
	if err := b1.SaveUpgradePolicy(ctx, UpgradePolicy{Enabled: true, MinAgeDays: 14, CooldownHours: 48, MaxPerRun: 3}); err != nil {
		t.Fatalf("SaveUpgradePolicy: %v", err)
	}
	if err := b1.SaveLyricsConfig(ctx, lyrics.Config{
		Priority:         []string{lyrics.ProviderLRCLIB},
		EnabledProviders: map[string]bool{lyrics.ProviderLRCLIB: false},
	}); err != nil {
		t.Fatalf("SaveLyricsConfig: %v", err)
	}
	if err := b1.SaveExtendedSettings(ctx, worker.DefaultSleepConfig(), worker.HygieneConfig{}, worker.ReleasePreferences{}); err != nil {
		t.Fatalf("SaveExtendedSettings: %v", err)
	}
	if err := b1.AddArtistWithAssignment(ctx, artistMBID, "RoundTrip Artist", domain.ArtistRuleAssignment{Mode: domain.RuleModeCustom, Rule: artistRule}); err != nil {
		t.Fatalf("AddArtistWithAssignment: %v", err)
	}
	if err := b1.SetQueuePaused(ctx, true); err != nil {
		t.Fatalf("SetQueuePaused: %v", err)
	}
	wantedList = append(wantedList, stubWanted{
		id: 1, kind: "release", relID: "22222222-2222-4222-8222-222222222222",
		artist: "RoundTrip Artist", title: "RoundTrip Album", status: "pending",
	})

	snap, err := b1.ExportBackup(ctx)
	if err != nil {
		t.Fatalf("ExportBackup: %v", err)
	}
	rawJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}

	// Reset DB state and import into a fresh backend that starts with non-empty ReadOnlyRoots fallback.
	mu.Lock()
	stateMap = make(map[string]string)
	artistsMap = make(map[string]ArtistRow)
	wantedList = nil
	mu.Unlock()

	var decoded BackupSnapshot
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal backup: %v", err)
	}

	b2 := makeStubBackend()
	if err := b2.ImportBackup(ctx, decoded); err != nil {
		t.Fatalf("ImportBackup: %v", err)
	}

	sv2, err := b2.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings after import: %v", err)
	}
	if sv2.DefaultRule.Scope != "albums" {
		t.Fatalf("expected restored DefaultRule.Scope=albums, got %+v", sv2.DefaultRule)
	}
	if sv2.PathRules.StandardTemplate != pathRules.StandardTemplate {
		t.Fatalf("expected restored PathRules.StandardTemplate=%q, got %q", pathRules.StandardTemplate, sv2.PathRules.StandardTemplate)
	}
	if len(sv2.Directories.ReadOnlyRoots) != 0 {
		t.Fatalf("expected cleared ReadOnlyRoots [] to survive round-trip, got %v", sv2.Directories.ReadOnlyRoots)
	}
	if !sv2.UpgradePolicy.Enabled || sv2.UpgradePolicy.MinAgeDays != 14 {
		t.Fatalf("expected restored UpgradePolicy, got %+v", sv2.UpgradePolicy)
	}
	if sv2.LyricsConfig.EnabledProviders[lyrics.ProviderLRCLIB] {
		t.Fatalf("expected restored LyricsConfig LRCLIB=false")
	}
	if paused, _ := b2.IsQueuePaused(ctx); !paused {
		t.Fatalf("expected QueuePaused=true after restore")
	}
	artists2, err := b2.ListArtists(ctx)
	if err != nil || len(artists2) != 1 || artists2[0].Rule.QualityProfile != "flac_only" {
		t.Fatalf("expected restored artist with flac_only rule, got %+v (err=%v)", artists2, err)
	}
}
