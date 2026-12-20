package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// AuditRecord represents a single row in audit_log.
type AuditRecord struct {
	ID          int64
	CreatedAt   time.Time
	Action      string
	Target      string
	Detail      string
	UndoKind    string
	UndoPayload json.RawMessage
	Actor       string
	Reverted    bool
}

// AuditRepo encapsulates all audit_log persistence.
type AuditRepo interface {
	Record(ctx context.Context, action, target, detail, undoKind string, undoPayload []byte, actor string) (int64, error)
	List(ctx context.Context, actionFilter string, limit int) ([]AuditRecord, error)
	ListFiltered(ctx context.Context, actionFilter, actorFilter string, limit int) ([]AuditRecord, error)
	ListPage(ctx context.Context, actionFilter, actorFilter string, limit, offset int) ([]AuditRecord, int, error)
	ListPageWithCursor(ctx context.Context, actionFilter, actorFilter string, limit int, cursorID int64) ([]AuditRecord, int, int64, error)
	ListActors(ctx context.Context) ([]string, error)
	ListUnrevertedByActor(ctx context.Context, actor string, limit int) ([]AuditRecord, error)
	HasNewerUnrevertedTarget(ctx context.Context, afterID int64, target string) (bool, error)
	Get(ctx context.Context, id int64) (AuditRecord, error)
	MarkReverted(ctx context.Context, id int64) error
	ListRevertedBackupPaths(ctx context.Context, limit int) ([]string, error)
	PruneOld(ctx context.Context, maxAge time.Duration, keepMin int) (int64, error)
}

type pgAuditRepo struct{ db dbConn }

func (r *pgAuditRepo) Record(ctx context.Context, action, target, detail, undoKind string, undoPayload []byte, actor string) (int64, error) {
	if r.db == nil {
		return 0, nil
	}
	if len(undoPayload) == 0 {
		undoPayload = []byte("{}")
	}
	var id int64
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO audit_log (action, target, detail, undo_kind, undo_payload, actor)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6)
		RETURNING id`,
		action, target, detail, undoKind, string(undoPayload), actor).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("insert audit log: %w", err)
	}
	return id, nil
}

func (r *pgAuditRepo) List(ctx context.Context, actionFilter string, limit int) ([]AuditRecord, error) {
	return r.ListFiltered(ctx, actionFilter, "", limit)
}

func (r *pgAuditRepo) ListPage(ctx context.Context, actionFilter, actorFilter string, limit, offset int) ([]AuditRecord, int, error) {
	if r.db == nil {
		return nil, 0, nil
	}
	limit = clampPageLimit(limit, 50, 500)
	offset = max(0, offset)
	act := strings.TrimSpace(actionFilter)
	actor := strings.TrimSpace(actorFilter)
	var conds []string
	var args []any
	if act != "" {
		args = append(args, act)
		conds = append(conds, fmt.Sprintf("action = $%d", len(args)))
	}
	if actor != "" {
		args = append(args, actor)
		conds = append(conds, fmt.Sprintf("actor = $%d", len(args)))
	}
	whereSQL := ""
	if len(conds) > 0 {
		whereSQL = "WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log "+whereSQL, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count audit page: %w", err)
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, created_at, action, target, detail, undo_kind, undo_payload, actor, reverted
		FROM audit_log
		%s
		ORDER BY id DESC
		LIMIT $%d OFFSET $%d`, whereSQL, len(pageArgs)-1, len(pageArgs)), pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list audit page: %w", err)
	}
	defer rows.Close()
	var out []AuditRecord
	for rows.Next() {
		var rec AuditRecord
		if err := rows.Scan(&rec.ID, &rec.CreatedAt, &rec.Action, &rec.Target, &rec.Detail, &rec.UndoKind, &rec.UndoPayload, &rec.Actor, &rec.Reverted); err != nil {
			return nil, 0, fmt.Errorf("scan audit page record: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate audit page records: %w", err)
	}
	return out, total, nil
}

func (r *pgAuditRepo) ListPageWithCursor(ctx context.Context, actionFilter, actorFilter string, limit int, cursorID int64) ([]AuditRecord, int, int64, error) {
	if r.db == nil {
		return nil, 0, 0, nil
	}
	limit = clampPageLimit(limit, 50, 500)
	act := strings.TrimSpace(actionFilter)
	actor := strings.TrimSpace(actorFilter)
	var conds []string
	var args []any
	if act != "" {
		args = append(args, act)
		conds = append(conds, fmt.Sprintf("action = $%d", len(args)))
	}
	if actor != "" {
		args = append(args, actor)
		conds = append(conds, fmt.Sprintf("actor = $%d", len(args)))
	}
	countWhere := ""
	if len(conds) > 0 {
		countWhere = "WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log "+countWhere, args...).Scan(&total); err != nil {
		return nil, 0, 0, fmt.Errorf("count audit cursor page: %w", err)
	}
	pageConds := append([]string(nil), conds...)
	pageArgs := append([]any(nil), args...)
	if cursorID > 0 {
		pageArgs = append(pageArgs, cursorID)
		pageConds = append(pageConds, fmt.Sprintf("id < $%d", len(pageArgs)))
	}
	pageWhere := ""
	if len(pageConds) > 0 {
		pageWhere = "WHERE " + strings.Join(pageConds, " AND ")
	}
	pageArgs = append(pageArgs, limit+1)
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, created_at, action, target, detail, undo_kind, undo_payload, actor, reverted
		FROM audit_log
		%s
		ORDER BY id DESC
		LIMIT $%d`, pageWhere, len(pageArgs)), pageArgs...)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("list audit cursor page: %w", err)
	}
	defer rows.Close()
	var out []AuditRecord
	for rows.Next() {
		var rec AuditRecord
		if err := rows.Scan(&rec.ID, &rec.CreatedAt, &rec.Action, &rec.Target, &rec.Detail, &rec.UndoKind, &rec.UndoPayload, &rec.Actor, &rec.Reverted); err != nil {
			return nil, 0, 0, fmt.Errorf("scan audit cursor record: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, fmt.Errorf("iterate audit cursor records: %w", err)
	}
	var nextCursor int64
	if len(out) > limit {
		out = out[:limit]
		nextCursor = out[len(out)-1].ID
	}
	return out, total, nextCursor, nil
}

func (r *pgAuditRepo) ListFiltered(ctx context.Context, actionFilter, actorFilter string, limit int) ([]AuditRecord, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	act := strings.TrimSpace(actionFilter)
	actor := strings.TrimSpace(actorFilter)
	var rows *sql.Rows
	var err error
	switch {
	case act != "" && actor != "":
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, created_at, action, target, detail, undo_kind, undo_payload, actor, reverted
			FROM audit_log
			WHERE action = $1 AND actor = $2
			ORDER BY id DESC
			LIMIT $3`, act, actor, limit)
	case act != "":
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, created_at, action, target, detail, undo_kind, undo_payload, actor, reverted
			FROM audit_log
			WHERE action = $1
			ORDER BY id DESC
			LIMIT $2`, act, limit)
	case actor != "":
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, created_at, action, target, detail, undo_kind, undo_payload, actor, reverted
			FROM audit_log
			WHERE actor = $1
			ORDER BY id DESC
			LIMIT $2`, actor, limit)
	default:
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, created_at, action, target, detail, undo_kind, undo_payload, actor, reverted
			FROM audit_log
			ORDER BY id DESC
			LIMIT $1`, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list audit records: %w", err)
	}
	defer rows.Close()
	return scanAuditRows(rows)
}

func (r *pgAuditRepo) ListActors(ctx context.Context) ([]string, error) {
	if r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT actor FROM audit_log WHERE actor <> '' ORDER BY actor ASC`)
	if err != nil {
		return nil, fmt.Errorf("list audit actors: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var actor string
		if err := rows.Scan(&actor); err != nil {
			return nil, fmt.Errorf("scan audit actor: %w", err)
		}
		out = append(out, actor)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit actors: %w", err)
	}
	return out, nil
}

func (r *pgAuditRepo) PruneOld(ctx context.Context, maxAge time.Duration, keepMin int) (int64, error) {
	if r.db == nil || maxAge <= 0 {
		return 0, nil
	}
	if keepMin < 0 {
		keepMin = 0
	}
	cutoff := time.Now().UTC().Add(-maxAge)
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM audit_log
		WHERE created_at < $1
		  AND id NOT IN (SELECT id FROM audit_log ORDER BY id DESC LIMIT $2)`, cutoff, keepMin)
	if err != nil {
		return 0, fmt.Errorf("prune old audit_log: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (r *pgAuditRepo) ListUnrevertedByActor(ctx context.Context, actor string, limit int) ([]AuditRecord, error) {
	if r.db == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(actor)
	if trimmed == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, created_at, action, target, detail, undo_kind, undo_payload, actor, reverted
		FROM audit_log
		WHERE actor = $1 AND reverted = FALSE AND undo_kind <> ''
		ORDER BY id DESC
		LIMIT $2`, trimmed, limit)
	if err != nil {
		return nil, fmt.Errorf("list unreverted audit records by actor: %w", err)
	}
	defer rows.Close()
	return scanAuditRows(rows)
}

func (r *pgAuditRepo) HasNewerUnrevertedTarget(ctx context.Context, afterID int64, target string) (bool, error) {
	if r.db == nil || strings.TrimSpace(target) == "" {
		return false, nil
	}
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM audit_log
			WHERE id > $1 AND target = $2 AND reverted = FALSE
		)`, afterID, target).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check newer unreverted audit entries: %w", err)
	}
	return exists, nil
}

func (r *pgAuditRepo) Get(ctx context.Context, id int64) (AuditRecord, error) {
	if r.db == nil {
		return AuditRecord{}, sql.ErrNoRows
	}
	var rec AuditRecord
	err := r.db.QueryRowContext(ctx, `
		SELECT id, created_at, action, target, detail, undo_kind, undo_payload, actor, reverted
		FROM audit_log
		WHERE id = $1`, id).
		Scan(&rec.ID, &rec.CreatedAt, &rec.Action, &rec.Target, &rec.Detail, &rec.UndoKind, &rec.UndoPayload, &rec.Actor, &rec.Reverted)
	if err != nil {
		return rec, fmt.Errorf("get audit record: %w", err)
	}
	return rec, nil
}

func (r *pgAuditRepo) MarkReverted(ctx context.Context, id int64) error {
	if r.db == nil {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `UPDATE audit_log SET reverted = TRUE WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("mark audit reverted: %w", err)
	}
	return nil
}

func (r *pgAuditRepo) ListRevertedBackupPaths(ctx context.Context, limit int) ([]string, error) {
	if r.db == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT COALESCE(undo_payload->>'backup_path', '')
		FROM audit_log
		WHERE reverted = TRUE AND undo_payload ? 'backup_path'
		ORDER BY id DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list reverted backup paths: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("scan reverted backup path: %w", err)
		}
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate reverted backup paths: %w", err)
	}
	return out, nil
}

func scanAuditRows(rows *sql.Rows) ([]AuditRecord, error) {
	var out []AuditRecord
	for rows.Next() {
		var rec AuditRecord
		if err := rows.Scan(&rec.ID, &rec.CreatedAt, &rec.Action, &rec.Target, &rec.Detail, &rec.UndoKind, &rec.UndoPayload, &rec.Actor, &rec.Reverted); err != nil {
			return nil, fmt.Errorf("scan audit record: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit records: %w", err)
	}
	return out, nil
}
