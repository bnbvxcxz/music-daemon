package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
	"github.com/lib/pq"
)

func TestMonitoringModesDynamicResolutionAndBackupRoundTrip(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}

	type presetRec struct {
		id   int64
		name string
		rule domain.MonitoringRule
	}
	type asgnRec struct {
		mode     string
		presetID int64
		rule     domain.MonitoringRule
	}

	var mu sync.Mutex
	stateMap := make(map[string]string)
	artistsMap := make(map[string]ArtistRow)
	presetsMap := map[int64]presetRec{
		1: {id: 1, name: "Album Only", rule: domain.MonitoringRule{Scope: "selected", PrimaryTypes: []string{"Album"}, QualityProfile: "lossless_preferred"}},
	}
	nextPresetID := int64(2)
	assignmentsMap := make(map[string]asgnRec)

	makeStubBackend := func() *StoreBackend {
		db := sql.OpenDB(&roundTripConnector{
			onQuery: func(q string, args []driver.NamedValue) ([]string, [][]driver.Value) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.Contains(q, "FROM daemon_state"):
					if len(args) == 1 {
						k, _ := args[0].Value.(string)
						if v, ok := stateMap[k]; ok {
							return []string{"value", "updated_at"}, [][]driver.Value{{v, time.Now().UTC()}}
						}
						return []string{"value", "updated_at"}, nil
					}
					var rows [][]driver.Value
					for k, v := range stateMap {
						rows = append(rows, []driver.Value{k, v, time.Now().UTC()})
					}
					return []string{"key", "value", "updated_at"}, rows
				case strings.Contains(q, "FROM monitoring_presets"):
					var rows [][]driver.Value
					if strings.Contains(q, "WHERE id =") && len(args) == 1 {
						id, _ := args[0].Value.(int64)
						if p, ok := presetsMap[id]; ok {
							prim, _ := pq.Array(p.rule.PrimaryTypes).Value()
							sec, _ := pq.Array(p.rule.SecondaryTypes).Value()
							rows = append(rows, []driver.Value{p.id, p.name, p.rule.Scope, prim, sec, p.rule.QualityProfile, p.rule.CutoffTier, p.rule.MaxTier, p.rule.TierOrder, time.Now().UTC()})
						}
					} else {
						for _, p := range presetsMap {
							prim, _ := pq.Array(p.rule.PrimaryTypes).Value()
							sec, _ := pq.Array(p.rule.SecondaryTypes).Value()
							rows = append(rows, []driver.Value{p.id, p.name, p.rule.Scope, prim, sec, p.rule.QualityProfile, p.rule.CutoffTier, p.rule.MaxTier, p.rule.TierOrder, time.Now().UTC()})
						}
					}
					return []string{"id", "name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order", "updated_at"}, rows
				case strings.Contains(q, "INSERT INTO monitoring_presets") || strings.Contains(q, "UPDATE monitoring_presets"):
					var p presetRec
					if strings.Contains(q, "UPDATE monitoring_presets") {
						p.id, _ = args[0].Value.(int64)
						p.name, _ = args[1].Value.(string)
						sc, _ := args[2].Value.(string)
						qp, _ := args[5].Value.(string)
						p.rule.Scope = domain.MonitoringScope(sc)
						p.rule.QualityProfile = domain.QualityProfile(qp)
						cutoff, _ := args[6].Value.(string)
						maxTier, _ := args[7].Value.(string)
						tierOrder, _ := args[8].Value.(string)
						presetsMap[p.id] = presetRec{id: p.id, name: p.name, rule: domain.MonitoringRule{Scope: p.rule.Scope, PrimaryTypes: parsePGArrayArg(args[3].Value), SecondaryTypes: parsePGArrayArg(args[4].Value), QualityProfile: p.rule.QualityProfile, CutoffTier: cutoff, MaxTier: maxTier, TierOrder: tierOrder}}
						return []string{"id", "updated_at"}, [][]driver.Value{{p.id, time.Now().UTC()}}
					}
					name, _ := args[0].Value.(string)
					var foundID int64
					for id, existing := range presetsMap {
						if existing.name == name {
							foundID = id
							break
						}
					}
					if foundID == 0 {
						foundID = nextPresetID
						nextPresetID++
					}
					cutoff, _ := args[5].Value.(string)
					maxTier, _ := args[6].Value.(string)
					tierOrder, _ := args[7].Value.(string)
					presetsMap[foundID] = presetRec{
						id:   foundID,
						name: name,
						rule: domain.MonitoringRule{
							Scope:          domain.MonitoringScope(args[1].Value.(string)),
							PrimaryTypes:   parsePGArrayArg(args[2].Value),
							SecondaryTypes: parsePGArrayArg(args[3].Value),
							QualityProfile: domain.QualityProfile(args[4].Value.(string)),
							CutoffTier:     cutoff,
							MaxTier:        maxTier,
							TierOrder:      tierOrder,
						},
					}
					return []string{"id", "updated_at"}, [][]driver.Value{{foundID, time.Now().UTC()}}
				case strings.Contains(q, "FROM artist_monitoring_rules amr"):
					buildRow := func(mbid string, a asgnRec) []driver.Value {
						var pname string
						eff := a.rule
						if a.mode == string(domain.RuleModePreset) && a.presetID > 0 {
							if p, ok := presetsMap[a.presetID]; ok {
								pname = p.name
								eff = p.rule
							}
						}
						prim, _ := pq.Array(eff.PrimaryTypes).Value()
						sec, _ := pq.Array(eff.SecondaryTypes).Value()
						return []driver.Value{mbid, a.mode, a.presetID, pname, string(eff.Scope), prim, sec, string(eff.QualityProfile), eff.CutoffTier, eff.MaxTier, eff.TierOrder}
					}
					if strings.Contains(q, "WHERE amr.artist_mbid") && len(args) == 1 {
						mbid, _ := args[0].Value.(string)
						if a, ok := assignmentsMap[mbid]; ok {
							row := buildRow(mbid, a)
							return []string{"mode", "preset_id", "preset_name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"}, [][]driver.Value{row[1:]}
						}
						return []string{"mode", "preset_id", "preset_name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"}, nil
					}
					var rows [][]driver.Value
					for mbid, a := range assignmentsMap {
						rows = append(rows, buildRow(mbid, a))
					}
					return []string{"artist_mbid", "mode", "preset_id", "preset_name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"}, rows
				case strings.Contains(q, "FROM artists"):
					var rows [][]driver.Value
					for _, a := range artistsMap {
						rows = append(rows, []driver.Value{a.MBID, a.Name, a.Monitored, nil})
					}
					return []string{"mbid", "name", "monitored", "last_checked_at"}, rows
				default:
					return nil, nil
				}
			},
			onExec: func(q string, args []driver.NamedValue) (int64, error) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.Contains(q, "INSERT INTO daemon_state"):
					k, _ := args[0].Value.(string)
					v, _ := args[1].Value.(string)
					stateMap[k] = v
				case strings.Contains(q, "INSERT INTO artists"):
					mbid, _ := args[0].Value.(string)
					name, _ := args[1].Value.(string)
					mon, _ := args[2].Value.(bool)
					artistsMap[mbid] = ArtistRow{MBID: mbid, Name: name, Monitored: mon}
				case strings.Contains(q, "INSERT INTO artist_monitoring_rules"):
					mbid, _ := args[0].Value.(string)
					mode, _ := args[1].Value.(string)
					var pid int64
					if args[2].Value != nil {
						pid, _ = args[2].Value.(int64)
					}
					assignmentsMap[mbid] = asgnRec{
						mode:     mode,
						presetID: pid,
						rule: domain.MonitoringRule{
							Scope:          domain.MonitoringScope(args[3].Value.(string)),
							PrimaryTypes:   parsePGArrayArg(args[4].Value),
							SecondaryTypes: parsePGArrayArg(args[5].Value),
							QualityProfile: domain.QualityProfile(args[6].Value.(string)),
						},
					}
				}
				return 1, nil
			},
		})
		t.Cleanup(func() { _ = db.Close() })
		st := store.New(db)
		return NewStoreBackend(ctx, st, worker.NewPostgresQueue(st), nil, tagger.NewPathGuard([]string{musicDir, stagingDir}, nil))
	}

	b := makeStubBackend()
	defMBID := "11111111-1111-4111-8111-111111111111"
	presetMBID := "22222222-2222-4222-8222-222222222222"
	customMBID := "33333333-3333-4333-8333-333333333333"

	if err := b.AddArtist(ctx, defMBID, "Default Artist", domain.ArtistRuleAssignment{Mode: domain.RuleModeDefault}); err != nil {
		t.Fatalf("AddArtist: %v", err)
	}
	if err := b.AddArtist(ctx, presetMBID, "Preset Artist", domain.ArtistRuleAssignment{Mode: domain.RuleModePreset, PresetID: 1}); err != nil {
		t.Fatalf("AddArtist preset: %v", err)
	}
	if err := b.AddArtist(ctx, customMBID, "Custom Artist", domain.ArtistRuleAssignment{
		Mode: domain.RuleModeCustom,
		Rule: domain.MonitoringRule{Scope: "albums", QualityProfile: "flac_only"},
	}); err != nil {
		t.Fatalf("AddArtist custom: %v", err)
	}

	// Updating global default_monitoring_rule dynamically updates Default Artist, not Preset or Custom.
	newDef := domain.MonitoringRule{Scope: "future", PrimaryTypes: []string{"Album"}, QualityProfile: "320_or_better"}
	if err := b.SavePathRules(ctx, tagger.DefaultPathRulesConfig(), newDef); err != nil {
		t.Fatalf("SavePathRules: %v", err)
	}
	// Updating Preset #1 dynamically updates Preset Artist and round-trips all primary/secondary types and quality fields.
	fullPresetRule := domain.MonitoringRule{
		Scope:          "selected",
		PrimaryTypes:   append([]string(nil), domain.PrimaryReleaseTypes...),
		SecondaryTypes: append([]string(nil), domain.SecondaryReleaseTypes...),
		QualityProfile: "flac_only",
		CutoffTier:     "flac-hires",
		MaxTier:        "flac-standard",
		TierOrder:      "flac-standard,opus,mp3-320",
	}
	if _, err := b.SaveMonitoringPreset(ctx, domain.MonitoringPreset{
		ID:   1,
		Name: "Album Only",
		Rule: fullPresetRule,
	}); err != nil {
		t.Fatalf("SaveMonitoringPreset: %v", err)
	}

	rows, err := b.ListArtists(ctx)
	if err != nil {
		t.Fatalf("ListArtists: %v", err)
	}
	byMBID := make(map[string]ArtistRow, len(rows))
	for _, r := range rows {
		byMBID[r.MBID] = r
	}
	if byMBID[defMBID].RuleMode != string(domain.RuleModeDefault) || byMBID[defMBID].Rule.Scope != "future" {
		t.Fatalf("expected Default Artist to follow updated default rule, got %+v", byMBID[defMBID])
	}
	if byMBID[presetMBID].RuleMode != string(domain.RuleModePreset) || byMBID[presetMBID].Rule.QualityProfile != "flac_only" || len(byMBID[presetMBID].Rule.PrimaryTypes) != len(domain.PrimaryReleaseTypes) || len(byMBID[presetMBID].Rule.SecondaryTypes) != len(domain.SecondaryReleaseTypes) || byMBID[presetMBID].Rule.CutoffTier != "flac-hires" || byMBID[presetMBID].Rule.MaxTier != "flac-standard" || byMBID[presetMBID].Rule.TierOrder != "flac-standard,opus,mp3-320" {
		t.Fatalf("expected Preset Artist to follow updated preset with all fields, got %+v", byMBID[presetMBID])
	}
	if byMBID[customMBID].RuleMode != string(domain.RuleModeCustom) || byMBID[customMBID].Rule.Scope != "albums" {
		t.Fatalf("expected Custom Artist to keep custom rule, got %+v", byMBID[customMBID])
	}

	// Backup round-trip preserves modes, presets, and does not widen to scope="all".
	snap, err := b.ExportBackup(ctx)
	if err != nil {
		t.Fatalf("ExportBackup: %v", err)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	mu.Lock()
	stateMap = make(map[string]string)
	artistsMap = make(map[string]ArtistRow)
	presetsMap = make(map[int64]presetRec)
	assignmentsMap = make(map[string]asgnRec)
	nextPresetID = 10
	mu.Unlock()

	var decoded BackupSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	b2 := makeStubBackend()
	if err := b2.ImportBackup(ctx, decoded); err != nil {
		t.Fatalf("ImportBackup: %v", err)
	}
	rows2, err := b2.ListArtists(ctx)
	if err != nil {
		t.Fatalf("ListArtists after import: %v", err)
	}
	byMBID2 := make(map[string]ArtistRow, len(rows2))
	for _, r := range rows2 {
		byMBID2[r.MBID] = r
		if r.Rule.Scope == "all" {
			t.Fatalf("artist %s unexpectedly widened to scope=all: %+v", r.MBID, r)
		}
	}
	if byMBID2[defMBID].RuleMode != string(domain.RuleModeDefault) {
		t.Fatalf("expected Default Artist mode preserved, got %+v", byMBID2[defMBID])
	}
	if byMBID2[presetMBID].RuleMode != string(domain.RuleModePreset) || byMBID2[presetMBID].RulePresetName != "Album Only" || len(byMBID2[presetMBID].Rule.PrimaryTypes) != len(domain.PrimaryReleaseTypes) || len(byMBID2[presetMBID].Rule.SecondaryTypes) != len(domain.SecondaryReleaseTypes) || byMBID2[presetMBID].Rule.MaxTier != "flac-standard" || byMBID2[presetMBID].Rule.TierOrder != "flac-standard,opus,mp3-320" {
		t.Fatalf("expected Preset Artist mode, name & all rule fields preserved after backup/restore, got %+v", byMBID2[presetMBID])
	}
	if byMBID2[customMBID].RuleMode != string(domain.RuleModeCustom) || byMBID2[customMBID].Rule.Scope != "albums" {
		t.Fatalf("expected Custom Artist mode & rule preserved, got %+v", byMBID2[customMBID])
	}
	_ = sql.ErrNoRows
}

func parsePGArrayArg(v any) []string {
	s := fmt.Sprint(v)
	s = strings.TrimPrefix(s, "{")
	s = strings.TrimSuffix(s, "}")
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.Trim(strings.TrimSpace(p), `"`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
