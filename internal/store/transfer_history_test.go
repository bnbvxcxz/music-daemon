package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestSlskdTransferHistorySQL(t *testing.T) {
	var execQueries []string
	var queryQueries []string
	now := time.Unix(1_700_000_000, 0).UTC()

	drv := &fnDriver{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			execQueries = append(execQueries, q)
			return driver.RowsAffected(1), nil
		},
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			queryQueries = append(queryQueries, q)
			return &fnRows{
				cols: []string{
					"id", "wanted_id", "username", "remote_filename", "transfer_id",
					"status", "reason", "source_path", "final_path", "actual_duration_ms",
					"created_at", "cleaned_at",
				},
				rows: [][]driver.Value{{
					int64(1), int64(42), "peer-a", "@@peer-a\\01.flac", "tr-1",
					"imported", "", "/staging/01.flac", "/music/01.flac", int64(180000),
					now, now,
				}},
			}, nil
		},
	}

	sqlDB := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = sqlDB.Close() })
	st := New(sqlDB)

	err := st.Wanted().RecordSlskdTransferHistory(context.Background(), SlskdTransferHistoryRow{
		WantedID:         42,
		Username:         "peer-a",
		RemoteFilename:   "@@peer-a\\01.flac",
		TransferID:       "tr-1",
		Status:           "imported",
		SourcePath:       "/staging/01.flac",
		FinalPath:        "/music/01.flac",
		ActualDurationMS: 180000,
	})
	if err != nil {
		t.Fatalf("RecordSlskdTransferHistory: %v", err)
	}
	if err := st.Wanted().MarkSlskdTransferCleaned(context.Background(), "tr-1", now); err != nil {
		t.Fatalf("MarkSlskdTransferCleaned: %v", err)
	}
	rows, err := st.Wanted().ListSlskdTransferHistory(context.Background(), 42, 10)
	if err != nil {
		t.Fatalf("ListSlskdTransferHistory: %v", err)
	}
	if len(rows) != 1 || rows[0].TransferID != "tr-1" || rows[0].CleanedAt == nil || rows[0].ActualDurationMS != 180000 {
		t.Fatalf("unexpected rows: %+v", rows)
	}

	joined := strings.Join(execQueries, "\n")
	if !strings.Contains(joined, "INSERT INTO slskd_transfer_history") {
		t.Fatalf("expected INSERT INTO slskd_transfer_history, got:\n%s", joined)
	}
	if !strings.Contains(joined, "UPDATE slskd_transfer_history") {
		t.Fatalf("expected UPDATE slskd_transfer_history, got:\n%s", joined)
	}
	if len(queryQueries) == 0 || !strings.Contains(queryQueries[0], "FROM slskd_transfer_history") {
		t.Fatalf("expected SELECT FROM slskd_transfer_history, got %v", queryQueries)
	}
}
