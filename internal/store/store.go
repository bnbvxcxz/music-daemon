// Package store provides the concrete PostgreSQL handle, embedded schema migration
// runner, and driver-agnostic repository abstractions used across workers and HTTP handlers.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// migrationAdvisoryLockID is a fixed 64-bit key used with pg_advisory_lock so
// concurrent daemon and CLI startups serialize schema migrations safely.
const migrationAdvisoryLockID int64 = 783421901

// Migration represents a single versioned SQL script embedded in the binary.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

// ErrNotFound is returned by repository lookups when a requested record does not exist.
var ErrNotFound = errors.New("record not found")

// Store wraps the PostgreSQL connection pool and exposes domain-oriented repositories.
type Store struct {
	db                    *sql.DB
	tx                    *sql.Tx
	librarySeq            *atomic.Uint64
	summarySched          *summaryScheduler
	pendingSummaryRefresh *atomic.Bool
	nowFn                 func() time.Time
}

const (
	summaryDebounceDelay = 1500 * time.Millisecond
	summaryMaxDelay      = 10 * time.Second
)

type summaryScheduler struct {
	mu             sync.Mutex
	timer          *time.Timer
	firstScheduled time.Time
	maxDelay       time.Duration
	debounceDelay  time.Duration
	stopped        bool
}

func (sc *summaryScheduler) schedule(fn func()) {
	if sc == nil {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.stopped {
		return
	}
	debounce := sc.debounceDelay
	if debounce <= 0 {
		debounce = summaryDebounceDelay
	}
	maxD := sc.maxDelay
	if maxD <= 0 {
		maxD = summaryMaxDelay
	}
	now := time.Now()
	if sc.firstScheduled.IsZero() {
		sc.firstScheduled = now
	}
	delay := debounce
	if elapsed := now.Sub(sc.firstScheduled); elapsed >= maxD {
		delay = 0
	} else if elapsed+delay > maxD {
		delay = maxD - elapsed
	}
	if sc.timer != nil {
		sc.timer.Stop()
	}
	sc.timer = time.AfterFunc(delay, func() {
		sc.mu.Lock()
		sc.firstScheduled = time.Time{}
		sc.mu.Unlock()
		fn()
	})
}

func (sc *summaryScheduler) stop() {
	if sc == nil {
		return
	}
	sc.mu.Lock()
	sc.stopped = true
	sc.firstScheduled = time.Time{}
	if sc.timer != nil {
		sc.timer.Stop()
		sc.timer = nil
	}
	sc.mu.Unlock()
}

// StopSummaryScheduler cancels any pending debounced summary refresh timer.
func (s *Store) StopSummaryScheduler() {
	if s != nil && s.summarySched != nil {
		s.summarySched.stop()
	}
}

type dbConn interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// New constructs a Store backed by db with bounded connection pool limits.
func New(db *sql.DB) *Store {
	if db != nil {
		db.SetMaxOpenConns(25)
		db.SetMaxIdleConns(10)
		db.SetConnMaxIdleTime(5 * time.Minute)
		db.SetConnMaxLifetime(30 * time.Minute)
	}
	return &Store{db: db, librarySeq: &atomic.Uint64{}, summarySched: &summaryScheduler{}}
}

// LibrarySeq returns a monotonically increasing sequence number bumped on library/catalog mutations.
func (s *Store) LibrarySeq() uint64 {
	if s == nil || s.librarySeq == nil {
		return 0
	}
	return s.librarySeq.Load()
}

// BumpLibrarySeq increments the in-process library mutation sequence counter.
func (s *Store) BumpLibrarySeq() {
	if s != nil && s.librarySeq != nil {
		s.librarySeq.Add(1)
	}
}

// DefaultStatementTimeout is the default PostgreSQL statement_timeout applied to connections.
const DefaultStatementTimeout = 60 * time.Second

// WithDSNStatementTimeout injects statement_timeout (in milliseconds) into a PostgreSQL
// URL or key=value DSN unless statement_timeout is already specified.
func WithDSNStatementTimeout(dsn string, timeout time.Duration) string {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" || timeout <= 0 {
		return dsn
	}
	if strings.Contains(strings.ToLower(trimmed), "statement_timeout") {
		return dsn
	}
	ms := strconv.FormatInt(timeout.Milliseconds(), 10)
	if strings.HasPrefix(trimmed, "postgres://") || strings.HasPrefix(trimmed, "postgresql://") {
		u, err := url.Parse(trimmed)
		if err == nil {
			q := u.Query()
			q.Set("statement_timeout", ms)
			u.RawQuery = q.Encode()
			return u.String()
		}
	}
	return trimmed + " statement_timeout=" + ms
}

// WithStatementTimeout bounds a database query context so slow searches cannot stall handlers.
func WithStatementTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

// DB exposes the underlying *sql.DB for internal store packages and low-level checks.
func (s *Store) DB() *sql.DB {
	return s.db
}

// HasDB implements HasDB.
func (s *Store) HasDB() bool {
	return s != nil && (s.db != nil || s.tx != nil)
}

func (s *Store) conn() dbConn {
	if s == nil {
		return nil
	}
	if s.tx != nil {
		return s.tx
	}
	if s.db == nil {
		return nil
	}
	return s.db
}

// InTx executes fn inside a PostgreSQL transaction when backed by a live database,
// passing a scoped *Store whose Tracks() and Audit() repositories share the transaction.
func (s *Store) InTx(ctx context.Context, op string, fn func(txStore *Store) error) error {
	if s == nil || s.db == nil || s.tx != nil {
		return fn(s)
	}
	pendingSummary := &atomic.Bool{}
	if err := withTx(ctx, s.db, op, func(tx *sql.Tx) error {
		return fn(&Store{
			db:                    s.db,
			tx:                    tx,
			librarySeq:            s.librarySeq,
			summarySched:          s.summarySched,
			pendingSummaryRefresh: pendingSummary,
		})
	}); err != nil {
		return err
	}
	if pendingSummary.Load() && s.summarySched != nil && s.db != nil {
		bgRepo := &pgTrackRepo{db: s.db, rawDB: s.db, librarySeq: s.librarySeq}
		baseCtx := context.WithoutCancel(ctx)
		s.summarySched.schedule(func() {
			bgCtx, cancel := context.WithTimeout(baseCtx, defaultSummaryRefreshTimeout)
			defer cancel()
			if err := bgRepo.RefreshLibrarySummaries(bgCtx); err != nil {
				log.Printf("WARN background library summary refresh failed: %v", err)
			}
		})
	}
	return nil
}

// Ping verifies connectivity to the underlying PostgreSQL database.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("store db is nil")
	}
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}
	return nil
}

// State returns the StateRepo backed by this Store.
func (s *Store) State() StateRepo { return &pgStateRepo{db: s.conn()} }

// Audit returns the AuditRepo backed by this Store.
func (s *Store) Audit() AuditRepo { return &pgAuditRepo{db: s.conn()} }

// Jobs returns the JobRepo backed by this Store.
func (s *Store) Jobs() JobRepo { return &pgJobRepo{db: s.conn()} }

// Artists returns the ArtistRepo backed by this Store.
func (s *Store) Artists() ArtistRepo { return &pgArtistRepo{db: s.conn(), librarySeq: s.librarySeq} }

// Wanted returns the WantedRepo backed by this Store.
func (s *Store) Wanted() WantedRepo { return &pgWantedRepo{db: s.conn()} }

// Tracks returns the TrackRepo backed by this Store.
func (s *Store) Tracks() TrackRepo {
	return &pgTrackRepo{
		db:                    s.conn(),
		rawDB:                 s.db,
		inTx:                  s.tx,
		librarySeq:            s.librarySeq,
		summarySched:          s.summarySched,
		pendingSummaryRefresh: s.pendingSummaryRefresh,
	}
}

// EntityCache returns the EntityCacheRepo backed by this Store.
func (s *Store) EntityCache() EntityCacheRepo { return &pgEntityCacheRepo{db: s.conn()} }

// Uploads returns the durable upload pipeline repository.
func (s *Store) Uploads() UploadRepo { return &pgUploadRepo{db: s.conn()} }

// ProviderBudget returns a persistent provider rate-limit budget tracker.
func (s *Store) ProviderBudget() *ProviderBudget {
	if s == nil {
		return nil
	}
	return NewProviderBudget(s.conn())
}

func runConnTx(ctx context.Context, conn dbConn, op string, fn func(tx dbConn) error) error {
	if _, ok := conn.(*sql.Tx); ok {
		return fn(conn)
	}
	beginner, ok := conn.(txBeginner)
	if !ok {
		return fmt.Errorf("%s: connection does not support transactions", op)
	}
	return withTx(ctx, beginner, op, func(tx *sql.Tx) error {
		return fn(tx)
	})
}

// LoadMigrations parses and sorts all embedded SQL migrations by ascending version.
func LoadMigrations() ([]Migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}

	migs := make([]Migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		ver, name, err := parseMigrationFilename(entry.Name())
		if err != nil {
			return nil, err
		}
		raw, err := fs.ReadFile(migrationsFS, path.Join("migrations", entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", entry.Name(), err)
		}
		migs = append(migs, Migration{
			Version: ver,
			Name:    name,
			SQL:     string(raw),
		})
	}

	sort.Slice(migs, func(i, j int) bool {
		return migs[i].Version < migs[j].Version
	})
	return migs, nil
}

// Migrate applies all pending embedded SQL migrations under a Postgres session
// advisory lock, running each migration inside an explicit transaction.
func (s *Store) Migrate(ctx context.Context) error {
	if s.db == nil {
		return fmt.Errorf("store db is nil")
	}

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Close()

	if err := acquireAdvisoryLock(ctx, conn, migrationAdvisoryLockID); err != nil {
		return err
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = releaseAdvisoryLock(unlockCtx, conn, migrationAdvisoryLockID)
	}()

	// Bootstrap the tracking table before querying applied versions on a fresh database.
	const ensureTable = `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`
	if _, err := conn.ExecContext(ctx, ensureTable); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	applied, err := appliedVersionsConn(ctx, conn)
	if err != nil {
		return err
	}

	migs, err := LoadMigrations()
	if err != nil {
		return err
	}

	maxKnown := 0
	if len(migs) > 0 {
		maxKnown = migs[len(migs)-1].Version
	}
	maxApplied := 0
	for ver := range applied {
		if ver > maxApplied {
			maxApplied = ver
		}
	}
	if maxApplied > maxKnown {
		return fmt.Errorf("database schema version %d is newer than this binary supports (max %d); upgrade binary before starting", maxApplied, maxKnown)
	}

	for _, m := range migs {
		if applied[m.Version] {
			continue
		}
		if err := applyOneConn(ctx, conn, m); err != nil {
			return err
		}
	}
	return nil
}

func acquireAdvisoryLock(ctx context.Context, conn *sql.Conn, lockID int64) error {
	var ignored any
	if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_lock($1)`, lockID).Scan(&ignored); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	return nil
}

func releaseAdvisoryLock(ctx context.Context, conn *sql.Conn, lockID int64) error {
	var ignored any
	if err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, lockID).Scan(&ignored); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("release advisory lock: %w", err)
	}
	return nil
}

func appliedVersionsConn(ctx context.Context, conn *sql.Conn) (map[int]bool, error) {
	rows, err := conn.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("query applied migrations: %w", err)
	}
	defer rows.Close()

	applied := make(map[int]bool)
	for rows.Next() {
		var ver int
		if err := rows.Scan(&ver); err != nil {
			return nil, fmt.Errorf("scan migration version: %w", err)
		}
		applied[ver] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate migration versions: %w", err)
	}
	return applied, nil
}

type txBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

func withTx(ctx context.Context, db txBeginner, op string, fn func(tx *sql.Tx) error) error {
	if db == nil {
		return fmt.Errorf("%s: store is nil", op)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin %s: %w", op, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s: %w", op, err)
	}
	return nil
}

func applyOneConn(ctx context.Context, conn *sql.Conn, m Migration) error {
	return withTx(ctx, conn, fmt.Sprintf("migration %d (%s)", m.Version, m.Name), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			return fmt.Errorf("exec migration %d (%s): %w", m.Version, m.Name, err)
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO schema_migrations (version, name) VALUES ($1, $2)`,
			m.Version,
			m.Name,
		); err != nil {
			return fmt.Errorf("record migration %d (%s): %w", m.Version, m.Name, err)
		}
		return nil
	})
}

func parseMigrationFilename(filename string) (int, string, error) {
	base := strings.TrimSuffix(filename, ".sql")
	verStr, name, ok := strings.Cut(base, "_")
	if !ok || name == "" {
		return 0, "", fmt.Errorf("invalid migration filename %q: expected <version>_<name>.sql", filename)
	}
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver <= 0 {
		return 0, "", fmt.Errorf("invalid migration version in %q", filename)
	}
	return ver, name, nil
}
