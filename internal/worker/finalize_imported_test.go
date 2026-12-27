package worker

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type failingEnqueueQueue struct {
	stubCadenceQueue
	err error
}

func (q *failingEnqueueQueue) Enqueue(_ context.Context, _ string, _ any, _ time.Time) (int64, error) {
	return 0, q.err
}

func (q *failingEnqueueQueue) EnqueueIdempotent(_ context.Context, _ string, _ any, _, _ string, _ time.Time) (int64, error) {
	return 0, q.err
}

func TestFinalizeImportedSurfacesDBStateErrorsAndLogsBestEffortSideEffects(t *testing.T) {
	t.Run("state write failures are logged and returned without firing side effects", func(t *testing.T) {
		var buf bytes.Buffer
		origOut := log.Writer()
		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(origOut) })

		state := &workerStubState{
			onExec: func(query string, _ []driver.NamedValue) (sql.Result, error) {
				if strings.Contains(query, "UPDATE wanted_items") {
					return nil, errors.New("db connection lost")
				}
				return driver.RowsAffected(1), nil
			},
		}
		sub := &stubSubsonicNotifier{}
		q := &stubCadenceQueue{}
		w := &Worker{
			st:       openWorkerStubStore(t, state),
			subsonic: sub,
			queue:    q,
		}

		err := w.finalizeImported(context.Background(), 42, "/staging/a.flac", []string{"/music/a.flac"})
		if err == nil {
			t.Fatal("expected error from finalizeImported when DB state writes fail, got nil")
		}
		if !strings.Contains(err.Error(), "update wanted staged") || !strings.Contains(err.Error(), "update wanted status imported") {
			t.Fatalf("unexpected error: %v", err)
		}
		if sub.calls != 0 {
			t.Fatalf("expected 0 Subsonic TriggerScan calls when state writes fail, got %d", sub.calls)
		}
		if len(q.enqueued) != 0 {
			t.Fatalf("expected 0 lyrics backfill enqueues when state writes fail, got %v", q.enqueued)
		}
		logs := buf.String()
		if !strings.Contains(logs, "ERROR acquire: update wanted staged failed") || !strings.Contains(logs, "ERROR acquire: update wanted status imported failed") {
			t.Fatalf("expected ERROR logs for DB failures, got %q", logs)
		}
	})

	t.Run("best-effort webhook and lyrics enqueue failures warn without failing", func(t *testing.T) {
		var buf bytes.Buffer
		origOut := log.Writer()
		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(origOut) })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer srv.Close()

		sched := NewUsageScheduler(SleepConfig{WebhookURL: srv.URL}, time.Time{})
		q := &failingEnqueueQueue{err: errors.New("queue unavailable")}
		sub := &stubSubsonicNotifier{}
		w := &Worker{
			st:        openWorkerStubStore(t, &workerStubState{}),
			subsonic:  sub,
			scheduler: sched,
			queue:     q,
		}

		if err := w.finalizeImported(context.Background(), 7, "/staging/b.flac", []string{"/music/b.flac"}); err != nil {
			t.Fatalf("expected nil error when only best-effort side effects fail, got %v", err)
		}
		if sub.calls != 1 {
			t.Fatalf("expected Subsonic TriggerScan once, got %d", sub.calls)
		}
		logs := buf.String()
		if !strings.Contains(logs, "WARN acquire: fire imported webhook failed") {
			t.Fatalf("expected WARN log for webhook failure, got %q", logs)
		}
		if !strings.Contains(logs, "WARN acquire: enqueue lyrics backfill failed") {
			t.Fatalf("expected WARN log for lyrics backfill enqueue failure, got %q", logs)
		}
	})

	t.Run("skips imported webhook when status already imported", func(t *testing.T) {
		var webhookCalls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			webhookCalls++
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		state := &workerStubState{
			onQuery: func(query string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
				if strings.Contains(query, "FROM wanted_items") {
					return []string{
						"id", "kind", "artist_name", "title", "release_mbid", "release_group_mbid",
						"recording_mbid", "status", "requested_by", "staged_path", "last_error",
						"created_at", "updated_at",
					}, [][]driver.Value{{
						int64(7), "release", "Artist", "Album", "", "", "", "imported", "user", "", "", time.Now().UTC(), time.Now().UTC(),
					}}, nil
				}
				return []string{"id"}, nil, nil
			},
		}
		sched := NewUsageScheduler(SleepConfig{WebhookURL: srv.URL}, time.Time{})
		q := &stubCadenceQueue{}
		w := &Worker{
			st:        openWorkerStubStore(t, state),
			scheduler: sched,
			queue:     q,
		}
		if err := w.finalizeImported(context.Background(), 7, "/staging/b.flac", []string{"/music/b.flac"}); err != nil {
			t.Fatalf("finalizeImported: %v", err)
		}
		if webhookCalls != 0 {
			t.Fatalf("expected 0 webhook calls when already imported, got %d", webhookCalls)
		}
	})
}
