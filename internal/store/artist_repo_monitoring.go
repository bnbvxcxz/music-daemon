package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/lib/pq"
)

func (r *pgArtistRepo) GetArtistRule(ctx context.Context, mbid string) (domain.MonitoringRule, bool, error) {
	if r.db == nil {
		return domain.MonitoringRule{}, false, nil
	}
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return domain.MonitoringRule{}, false, nil
	}
	var out domain.MonitoringRule
	var prim, sec pq.StringArray
	err := r.db.QueryRowContext(ctx, `
		SELECT scope, primary_types, secondary_types, quality_profile, cutoff_tier, max_tier, tier_order
		FROM artist_monitoring_rules
		WHERE artist_mbid = $1::uuid`, norm).Scan(
		&out.Scope, &prim, &sec, &out.QualityProfile, &out.CutoffTier, &out.MaxTier, &out.TierOrder,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MonitoringRule{}, false, nil
	}
	if err != nil {
		return domain.MonitoringRule{}, false, fmt.Errorf("get artist monitoring rule %s: %w", norm, err)
	}
	out.PrimaryTypes = []string(prim)
	out.SecondaryTypes = []string(sec)
	return out, true, nil
}

func (r *pgArtistRepo) ListArtistRules(ctx context.Context) (map[string]domain.MonitoringRule, error) {
	out := make(map[string]domain.MonitoringRule)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT artist_mbid::text, scope, primary_types, secondary_types, quality_profile, cutoff_tier, max_tier, tier_order
		FROM artist_monitoring_rules`)
	if err != nil {
		return out, fmt.Errorf("list artist monitoring rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mbid string
		var rule domain.MonitoringRule
		var prim, sec pq.StringArray
		if err := rows.Scan(&mbid, &rule.Scope, &prim, &sec, &rule.QualityProfile, &rule.CutoffTier, &rule.MaxTier, &rule.TierOrder); err != nil {
			return out, fmt.Errorf("scan artist monitoring rule: %w", err)
		}
		rule.PrimaryTypes = []string(prim)
		rule.SecondaryTypes = []string(sec)
		out[domain.NormalizeMBID(mbid)] = rule
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("iterate artist monitoring rules: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) UpsertArtistRule(ctx context.Context, mbid string, rule domain.MonitoringRule) error {
	if r.db == nil {
		return nil
	}
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return fmt.Errorf("invalid artist MBID %q", mbid)
	}
	if strings.TrimSpace(string(rule.Scope)) == "" {
		rule.Scope = domain.DefaultMonitoringRule().Scope
	}
	prim := rule.PrimaryTypes
	if prim == nil {
		prim = []string{}
	}
	sec := rule.SecondaryTypes
	if sec == nil {
		sec = []string{}
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO artist_monitoring_rules (
			artist_mbid, scope, primary_types, secondary_types,
			quality_profile, cutoff_tier, max_tier, tier_order, updated_at
		) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, NOW())
		ON CONFLICT (artist_mbid) DO UPDATE SET
			scope = EXCLUDED.scope,
			primary_types = EXCLUDED.primary_types,
			secondary_types = EXCLUDED.secondary_types,
			quality_profile = EXCLUDED.quality_profile,
			cutoff_tier = EXCLUDED.cutoff_tier,
			max_tier = EXCLUDED.max_tier,
			tier_order = EXCLUDED.tier_order,
			updated_at = NOW()`,
		norm, rule.Scope, pq.Array(prim), pq.Array(sec),
		rule.QualityProfile, rule.CutoffTier, rule.MaxTier, rule.TierOrder,
	)
	if err != nil {
		return fmt.Errorf("upsert artist monitoring rule %s: %w", norm, err)
	}
	return nil
}

func normalizeRuleArrays(rule domain.MonitoringRule) ([]string, []string) {
	prim := rule.PrimaryTypes
	if prim == nil {
		prim = []string{}
	}
	sec := rule.SecondaryTypes
	if sec == nil {
		sec = []string{}
	}
	return prim, sec
}

func (r *pgArtistRepo) GetArtistRuleAssignment(ctx context.Context, mbid string) (domain.ArtistRuleAssignment, bool, error) {
	if r.db == nil {
		return domain.ArtistRuleAssignment{}, false, nil
	}
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return domain.ArtistRuleAssignment{}, false, nil
	}
	var out domain.ArtistRuleAssignment
	var prim, sec pq.StringArray
	err := r.db.QueryRowContext(ctx, `
		SELECT
			amr.mode,
			COALESCE(amr.preset_id, 0),
			COALESCE(mp.name, ''),
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.scope ELSE amr.scope END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.primary_types ELSE amr.primary_types END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.secondary_types ELSE amr.secondary_types END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.quality_profile ELSE amr.quality_profile END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.cutoff_tier ELSE amr.cutoff_tier END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.max_tier ELSE amr.max_tier END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.tier_order ELSE amr.tier_order END
		FROM artist_monitoring_rules amr
		LEFT JOIN monitoring_presets mp ON mp.id = amr.preset_id
		WHERE amr.artist_mbid = $1::uuid`, norm).Scan(
		&out.Mode, &out.PresetID, &out.PresetName,
		&out.Rule.Scope, &prim, &sec,
		&out.Rule.QualityProfile, &out.Rule.CutoffTier, &out.Rule.MaxTier, &out.Rule.TierOrder,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ArtistRuleAssignment{}, false, nil
	}
	if err != nil {
		return domain.ArtistRuleAssignment{}, false, fmt.Errorf("get artist rule assignment %s: %w", norm, err)
	}
	out.Rule.PrimaryTypes = []string(prim)
	out.Rule.SecondaryTypes = []string(sec)
	return out, true, nil
}

func (r *pgArtistRepo) ListArtistRuleAssignments(ctx context.Context) (map[string]domain.ArtistRuleAssignment, error) {
	out := make(map[string]domain.ArtistRuleAssignment)
	if r.db == nil {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			amr.artist_mbid::text,
			amr.mode,
			COALESCE(amr.preset_id, 0),
			COALESCE(mp.name, ''),
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.scope ELSE amr.scope END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.primary_types ELSE amr.primary_types END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.secondary_types ELSE amr.secondary_types END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.quality_profile ELSE amr.quality_profile END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.cutoff_tier ELSE amr.cutoff_tier END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.max_tier ELSE amr.max_tier END,
			CASE WHEN amr.mode = 'preset' AND mp.id IS NOT NULL THEN mp.tier_order ELSE amr.tier_order END
		FROM artist_monitoring_rules amr
		LEFT JOIN monitoring_presets mp ON mp.id = amr.preset_id`)
	if err != nil {
		return out, fmt.Errorf("list artist rule assignments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mbid string
		var a domain.ArtistRuleAssignment
		var prim, sec pq.StringArray
		if err := rows.Scan(
			&mbid, &a.Mode, &a.PresetID, &a.PresetName,
			&a.Rule.Scope, &prim, &sec,
			&a.Rule.QualityProfile, &a.Rule.CutoffTier, &a.Rule.MaxTier, &a.Rule.TierOrder,
		); err != nil {
			return out, fmt.Errorf("scan artist rule assignment: %w", err)
		}
		a.Rule.PrimaryTypes = []string(prim)
		a.Rule.SecondaryTypes = []string(sec)
		out[domain.NormalizeMBID(mbid)] = a
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("iterate artist rule assignments: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) UpsertArtistRuleAssignment(ctx context.Context, mbid string, assignment domain.ArtistRuleAssignment) error {
	if r.db == nil {
		return nil
	}
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return fmt.Errorf("invalid artist MBID %q", mbid)
	}
	mode := domain.RuleMode(strings.ToLower(strings.TrimSpace(string(assignment.Mode))))
	if mode == "" {
		mode = domain.RuleModeCustom
	}
	assignment.Mode = mode
	if err := assignment.Validate(); err != nil {
		return err
	}
	var presetID any
	if mode == domain.RuleModePreset && assignment.PresetID > 0 {
		presetID = assignment.PresetID
	}
	rule := assignment.Rule
	if strings.TrimSpace(string(rule.Scope)) == "" {
		rule = domain.DefaultMonitoringRule()
	}
	prim, sec := normalizeRuleArrays(rule)
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO artist_monitoring_rules (
			artist_mbid, mode, preset_id, scope, primary_types, secondary_types,
			quality_profile, cutoff_tier, max_tier, tier_order, updated_at
		) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, NOW())
		ON CONFLICT (artist_mbid) DO UPDATE SET
			mode = EXCLUDED.mode,
			preset_id = EXCLUDED.preset_id,
			scope = EXCLUDED.scope,
			primary_types = EXCLUDED.primary_types,
			secondary_types = EXCLUDED.secondary_types,
			quality_profile = EXCLUDED.quality_profile,
			cutoff_tier = EXCLUDED.cutoff_tier,
			max_tier = EXCLUDED.max_tier,
			tier_order = EXCLUDED.tier_order,
			updated_at = NOW()`,
		norm, string(mode), presetID, string(rule.Scope), pq.Array(prim), pq.Array(sec),
		string(rule.QualityProfile), rule.CutoffTier, rule.MaxTier, rule.TierOrder,
	)
	if err != nil {
		return fmt.Errorf("upsert artist rule assignment %s: %w", norm, err)
	}
	return nil
}

func (r *pgArtistRepo) ListMonitoringPresets(ctx context.Context) ([]domain.MonitoringPreset, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, name, scope, primary_types, secondary_types, quality_profile, cutoff_tier, max_tier, tier_order, updated_at
		FROM monitoring_presets
		ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list monitoring presets: %w", err)
	}
	defer rows.Close()
	var out []domain.MonitoringPreset
	for rows.Next() {
		var p domain.MonitoringPreset
		var prim, sec pq.StringArray
		var updatedAt time.Time
		if err := rows.Scan(
			&p.ID, &p.Name, &p.Rule.Scope, &prim, &sec,
			&p.Rule.QualityProfile, &p.Rule.CutoffTier, &p.Rule.MaxTier, &p.Rule.TierOrder, &updatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan monitoring preset: %w", err)
		}
		p.Rule.PrimaryTypes = []string(prim)
		p.Rule.SecondaryTypes = []string(sec)
		p.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate monitoring presets: %w", err)
	}
	return out, nil
}

func (r *pgArtistRepo) GetMonitoringPreset(ctx context.Context, id int64) (domain.MonitoringPreset, bool, error) {
	if r.db == nil || id <= 0 {
		return domain.MonitoringPreset{}, false, nil
	}
	var p domain.MonitoringPreset
	var prim, sec pq.StringArray
	var updatedAt time.Time
	err := r.db.QueryRowContext(ctx, `
		SELECT id, name, scope, primary_types, secondary_types, quality_profile, cutoff_tier, max_tier, tier_order, updated_at
		FROM monitoring_presets
		WHERE id = $1`, id).Scan(
		&p.ID, &p.Name, &p.Rule.Scope, &prim, &sec,
		&p.Rule.QualityProfile, &p.Rule.CutoffTier, &p.Rule.MaxTier, &p.Rule.TierOrder, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.MonitoringPreset{}, false, nil
	}
	if err != nil {
		return domain.MonitoringPreset{}, false, fmt.Errorf("get monitoring preset %d: %w", id, err)
	}
	p.Rule.PrimaryTypes = []string(prim)
	p.Rule.SecondaryTypes = []string(sec)
	p.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	return p, true, nil
}

func (r *pgArtistRepo) UpsertMonitoringPreset(ctx context.Context, preset domain.MonitoringPreset) (domain.MonitoringPreset, error) {
	if r.db == nil {
		return preset, nil
	}
	name := strings.TrimSpace(preset.Name)
	if name == "" {
		return domain.MonitoringPreset{}, fmt.Errorf("preset name is required")
	}
	rule := preset.Rule
	if strings.TrimSpace(string(rule.Scope)) == "" {
		rule = domain.DefaultMonitoringRule()
	}
	prim, sec := normalizeRuleArrays(rule)
	var updatedAt time.Time
	if preset.ID > 0 {
		err := r.db.QueryRowContext(ctx, `
			UPDATE monitoring_presets
			SET name = $2, scope = $3, primary_types = $4, secondary_types = $5,
			    quality_profile = $6, cutoff_tier = $7, max_tier = $8, tier_order = $9, updated_at = NOW()
			WHERE id = $1
			RETURNING id, updated_at`,
			preset.ID, name, string(rule.Scope), pq.Array(prim), pq.Array(sec),
			string(rule.QualityProfile), rule.CutoffTier, rule.MaxTier, rule.TierOrder,
		).Scan(&preset.ID, &updatedAt)
		if err != nil {
			return domain.MonitoringPreset{}, fmt.Errorf("update monitoring preset %d: %w", preset.ID, err)
		}
	} else {
		err := r.db.QueryRowContext(ctx, `
			INSERT INTO monitoring_presets (
				name, scope, primary_types, secondary_types,
				quality_profile, cutoff_tier, max_tier, tier_order, updated_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
			ON CONFLICT (name) DO UPDATE SET
				scope = EXCLUDED.scope,
				primary_types = EXCLUDED.primary_types,
				secondary_types = EXCLUDED.secondary_types,
				quality_profile = EXCLUDED.quality_profile,
				cutoff_tier = EXCLUDED.cutoff_tier,
				max_tier = EXCLUDED.max_tier,
				tier_order = EXCLUDED.tier_order,
				updated_at = NOW()
			RETURNING id, updated_at`,
			name, rule.Scope, pq.Array(prim), pq.Array(sec),
			rule.QualityProfile, rule.CutoffTier, rule.MaxTier, rule.TierOrder,
		).Scan(&preset.ID, &updatedAt)
		if err != nil {
			return domain.MonitoringPreset{}, fmt.Errorf("upsert monitoring preset %q: %w", name, err)
		}
	}
	preset.Name = name
	preset.Rule = rule
	preset.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
	return preset, nil
}

func (r *pgArtistRepo) DeleteMonitoringPreset(ctx context.Context, id int64) error {
	if r.db == nil || id <= 0 {
		return nil
	}
	return runConnTx(ctx, r.db, "delete monitoring preset tx", func(tx dbConn) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE artist_monitoring_rules
			SET mode = 'default', preset_id = NULL, updated_at = NOW()
			WHERE preset_id = $1`, id); err != nil {
			return fmt.Errorf("reset artists for deleted preset %d: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM monitoring_presets WHERE id = $1`, id); err != nil {
			return fmt.Errorf("delete monitoring preset %d: %w", id, err)
		}
		return nil
	})
}
