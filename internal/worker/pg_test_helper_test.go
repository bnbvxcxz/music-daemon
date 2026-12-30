package worker

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func openTestPostgres(t *testing.T) *store.Store {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PG_TEST_DSN"))
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	}
	if dsn == "" {
		if strings.TrimSpace(os.Getenv("REQUIRE_PG_TESTS")) == "1" {
			t.Fatal("REQUIRE_PG_TESTS=1 but PG_TEST_DSN / TEST_DATABASE_URL is not set")
		}
		t.Skip("PG_TEST_DSN / TEST_DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping postgres: %v", err)
	}
	// Serialize Postgres tests across packages running in parallel (e.g. go test ./...)
	// since each test resets and migrates the shared public schema.
	const testDBAdvisoryLockID int64 = 904217835619
	lockConn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("acquire postgres lock connection: %v", err)
	}
	lockCtx, lockCancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer lockCancel()
	if _, err := lockConn.ExecContext(lockCtx, `SELECT pg_advisory_lock($1)`, testDBAdvisoryLockID); err != nil {
		_ = lockConn.Close()
		t.Fatalf("acquire postgres test advisory lock: %v", err)
	}
	t.Cleanup(func() {
		unlockCtx, unlockCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer unlockCancel()
		_, _ = lockConn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, testDBAdvisoryLockID)
		_ = lockConn.Close()
	})
	resetCtx, resetCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer resetCancel()
	if _, err := db.ExecContext(resetCtx, `DROP SCHEMA IF EXISTS public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset public schema: %v", err)
	}
	st := store.New(db)
	if err := st.Migrate(resetCtx); err != nil {
		t.Fatalf("migrate postgres: %v", err)
	}
	return st
}
