package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

// Typed daemon_state keys shared across web and worker packages.
const (
	StateKeyQueuePaused      = "queue_paused"
	StateKeyDirectoryConfig  = "directory_config"
	StateKeyPathRules        = "path_rules"
	StateKeyDefaultRule      = "default_rule"
	StateKeyUpgradePolicy    = "upgrade_policy"
	StateKeyDownloaderConfig = "downloader_config"
	StateKeySleepConfig      = "sleep_config"
	StateKeyHygieneConfig    = "hygiene_config"
	StateKeyReleasePrefs     = "release_prefs"
	StateKeyCoverArtConfig   = "coverart_config"
	StateKeyLyricsConfig     = "lyrics_config"
	StateKeyAuthRecord       = "auth_record"
	StateKeyArtistRules      = "artist_rules"
	StateKeySlskdHealth      = "slskd_health"
	StateKeyCadenceState     = "cadence_state"
	StateKeyHealthCounts     = "health_counts_cache"
)

// StateRepo manages key-value JSON configuration and cache entries in daemon_state,
// as well as external_link_cache entries.
type StateRepo interface {
	Get(ctx context.Context, key string) (value string, updatedAt time.Time, found bool, err error)
	GetMany(ctx context.Context, keys []string) (map[string]string, error)
	GetJSON(ctx context.Context, key string, dst any) (bool, error)
	GetCachedJSON(ctx context.Context, key string, maxAge time.Duration, dst any) (bool, error)
	Set(ctx context.Context, key, value string) error
	SetJSON(ctx context.Context, key string, val any) error
	Delete(ctx context.Context, key string) error
	DeleteByPrefix(ctx context.Context, prefix string) error

	IsQueuePaused(ctx context.Context) (bool, error)
	SetQueuePaused(ctx context.Context, paused bool) error

	ListImportLists(ctx context.Context) ([]ImportListRecord, error)
	GetImportList(ctx context.Context, id int64) (ImportListRecord, bool, error)
	AddImportList(ctx context.Context, name, kind, source string) error
	DeleteImportList(ctx context.Context, id int64) error
}

// ImportListRecord represents a row in the import_lists table.
type ImportListRecord struct {
	ID           int64
	Name         string
	Kind         string
	Source       string
	Enabled      bool
	LastSyncedAt string
	LastError    string
}

// UserRecord represents an authenticated user account row.
type UserRecord struct {
	ID           int64
	Username     string
	PasswordHash string
	Role         string
	CreatedAt    string
}

// UserRepo manages user accounts in the users table.
type UserRepo interface {
	List(ctx context.Context) ([]UserRecord, error)
	Create(ctx context.Context, username, passwordHash, role string) error
	Delete(ctx context.Context, id int64) error
	GetByUsername(ctx context.Context, username string) (UserRecord, bool, error)
	UpdatePasswordHash(ctx context.Context, username, passwordHash string) error
	GetPreferences(ctx context.Context, username string) ([]byte, error)
	SavePreferences(ctx context.Context, username string, prefsJSON []byte) error
}

type pgStateRepo struct{ db *sql.DB }

func (r *pgStateRepo) Get(ctx context.Context, key string) (string, time.Time, bool, error) {
	if r.db == nil {
		return "", time.Time{}, false, nil
	}
	var raw string
	var updatedAt time.Time
	err := r.db.QueryRowContext(ctx, `SELECT value, updated_at FROM daemon_state WHERE key = $1`, key).Scan(&raw, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, fmt.Errorf("get state %s: %w", key, err)
	}
	return raw, updatedAt, true, nil
}

func (r *pgStateRepo) GetMany(ctx context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	if r.db == nil || len(keys) == 0 {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT key, value FROM daemon_state WHERE key = ANY($1)`, pq.Array(keys))
	if err != nil {
		return out, fmt.Errorf("get many states: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return out, fmt.Errorf("scan many states: %w", err)
		}
		out[k] = v
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("rows many states: %w", err)
	}
	return out, nil
}

func (r *pgStateRepo) GetJSON(ctx context.Context, key string, dst any) (bool, error) {
	raw, _, found, err := r.Get(ctx, key)
	if err != nil || !found {
		return false, err
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false, fmt.Errorf("unmarshal state %s: %w", key, err)
	}
	return true, nil
}

func (r *pgStateRepo) GetCachedJSON(ctx context.Context, key string, maxAge time.Duration, dst any) (bool, error) {
	raw, updatedAt, found, err := r.Get(ctx, key)
	if err != nil || !found {
		return false, err
	}
	if maxAge > 0 && time.Since(updatedAt) > maxAge {
		return false, nil
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false, fmt.Errorf("unmarshal state %s: %w", key, err)
	}
	return true, nil
}

func (r *pgStateRepo) Set(ctx context.Context, key, value string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO daemon_state (key, value, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`,
		key, value)
	if err != nil {
		return fmt.Errorf("set state %s: %w", key, err)
	}
	return nil
}

func (r *pgStateRepo) SetJSON(ctx context.Context, key string, val any) error {
	if r.db == nil {
		return nil
	}
	data, err := json.Marshal(val)
	if err != nil {
		return fmt.Errorf("marshal state %s: %w", key, err)
	}
	return r.Set(ctx, key, string(data))
}

func (r *pgStateRepo) Delete(ctx context.Context, key string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM daemon_state WHERE key = $1`, key)
	if err != nil {
		return fmt.Errorf("delete state %s: %w", key, err)
	}
	return nil
}

func (r *pgStateRepo) DeleteByPrefix(ctx context.Context, prefix string) error {
	if r.db == nil {
		return nil
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(prefix)
	_, err := r.db.ExecContext(ctx, `DELETE FROM daemon_state WHERE key LIKE $1 ESCAPE '\'`, escaped+"%")
	if err != nil {
		return fmt.Errorf("upsert external link: %w", err)
	}
	return nil
}

func (r *pgStateRepo) IsQueuePaused(ctx context.Context) (bool, error) {
	val, _, found, err := r.Get(ctx, StateKeyQueuePaused)
	if err != nil || !found {
		return false, err
	}
	return strings.TrimSpace(val) == "true", nil
}

func (r *pgStateRepo) SetQueuePaused(ctx context.Context, paused bool) error {
	val := "false"
	if paused {
		val = "true"
	}
	return r.Set(ctx, StateKeyQueuePaused, val)
}

type pgUserRepo struct{ db *sql.DB }

func (r *pgUserRepo) List(ctx context.Context) ([]UserRecord, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, username, role, COALESCE(to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI'), '')
		FROM users
		ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	var out []UserRecord
	for rows.Next() {
		var u UserRecord
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan user row: %w", err)
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate users: %w", err)
	}
	return out, nil
}

func (r *pgUserRepo) Create(ctx context.Context, username, passwordHash, role string) error {
	if r.db == nil {
		return sql.ErrConnDone
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO users (username, password_hash, role)
		VALUES ($1, $2, $3)`, username, passwordHash, role)
	if err != nil {
		return fmt.Errorf("Create: %w", err)
	}
	return nil
}

func (r *pgUserRepo) Delete(ctx context.Context, id int64) error {
	if r.db == nil {
		return sql.ErrConnDone
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM users WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("Delete: %w", err)
	}
	return nil
}

func (r *pgUserRepo) GetByUsername(ctx context.Context, username string) (UserRecord, bool, error) {
	if r.db == nil {
		return UserRecord{}, false, nil
	}
	var u UserRecord
	u.Username = strings.TrimSpace(username)
	err := r.db.QueryRowContext(ctx, `
		SELECT id, password_hash, role
		FROM users
		WHERE username = $1`, u.Username).Scan(&u.ID, &u.PasswordHash, &u.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return UserRecord{}, false, nil
	}
	if err != nil {
		return UserRecord{}, false, fmt.Errorf("get user by username: %w", err)
	}
	return u, true, nil
}

func (r *pgUserRepo) UpdatePasswordHash(ctx context.Context, username, passwordHash string) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE users SET password_hash = $2 WHERE username = $1`, strings.TrimSpace(username), passwordHash)
	if err != nil {
		return fmt.Errorf("UpdatePasswordHash: %w", err)
	}
	return nil
}

func (r *pgUserRepo) GetPreferences(ctx context.Context, username string) ([]byte, error) {
	if r.db == nil {
		return nil, nil
	}
	var raw string
	err := r.db.QueryRowContext(ctx, `
		SELECT COALESCE(preferences, '{}'::jsonb)::text
		FROM users
		WHERE username = $1`, strings.TrimSpace(username)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get user preferences: %w", err)
	}
	return []byte(raw), nil
}

func (r *pgUserRepo) SavePreferences(ctx context.Context, username string, prefsJSON []byte) error {
	if r.db == nil {
		return nil
	}
	payload := strings.TrimSpace(string(prefsJSON))
	if payload == "" {
		payload = "{}"
	}
	_, err := r.db.ExecContext(ctx, `UPDATE users SET preferences = $2::jsonb WHERE username = $1`, strings.TrimSpace(username), payload)
	if err != nil {
		return fmt.Errorf("save user preferences: %w", err)
	}
	return nil
}

func (r *pgStateRepo) ListImportLists(ctx context.Context) ([]ImportListRecord, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, name, kind, source, enabled,
		       COALESCE(to_char(last_synced_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI'), ''),
		       COALESCE(last_error, '')
		FROM import_lists
		ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list import lists: %w", err)
	}
	defer rows.Close()
	var out []ImportListRecord
	for rows.Next() {
		var rec ImportListRecord
		if err := rows.Scan(&rec.ID, &rec.Name, &rec.Kind, &rec.Source, &rec.Enabled, &rec.LastSyncedAt, &rec.LastError); err != nil {
			return nil, fmt.Errorf("scan import list: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate import lists: %w", err)
	}
	return out, nil
}

func (r *pgStateRepo) GetImportList(ctx context.Context, id int64) (ImportListRecord, bool, error) {
	if r.db == nil {
		return ImportListRecord{}, false, nil
	}
	var rec ImportListRecord
	err := r.db.QueryRowContext(ctx, `
		SELECT id, name, kind, source, enabled
		FROM import_lists
		WHERE id = $1`, id).Scan(&rec.ID, &rec.Name, &rec.Kind, &rec.Source, &rec.Enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return ImportListRecord{}, false, nil
	}
	if err != nil {
		return ImportListRecord{}, false, fmt.Errorf("get import list: %w", err)
	}
	return rec, true, nil
}

func (r *pgStateRepo) AddImportList(ctx context.Context, name, kind, source string) error {
	if r.db == nil {
		return fmt.Errorf("store is nil")
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO import_lists (name, kind, source, enabled)
		VALUES ($1, $2, $3, TRUE)`, name, kind, source)
	if err != nil {
		return fmt.Errorf("AddImportList: %w", err)
	}
	return nil
}

func (r *pgStateRepo) DeleteImportList(ctx context.Context, id int64) error {
	if r.db == nil {
		return fmt.Errorf("store is nil")
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM import_lists WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("DeleteImportList: %w", err)
	}
	return nil
}
