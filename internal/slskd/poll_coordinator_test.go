package slskd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedPollCoordinatorDeduplicatesConcurrentListDownloads(t *testing.T) {
	var listCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v0/transfers/downloads" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		tick := listCalls.Add(1)
		state := "InProgress"
		bytes := int64(tick * 100)
		if tick >= 3 {
			state = "Completed, Succeeded"
			bytes = 1000
		}
		payload := []map[string]any{
			{
				"username": "peer-shared",
				"directories": []map[string]any{{
					"directory": "Album",
					"files": []map[string]any{
						{"id": "tr-1", "filename": "01.flac", "state": state, "bytesTransferred": bytes, "size": 1000},
						{"id": "tr-2", "filename": "02.flac", "state": state, "bytesTransferred": bytes, "size": 1000},
						{"id": "tr-3", "filename": "03.flac", "state": state, "bytesTransferred": bytes, "size": 1000},
						{"id": "tr-4", "filename": "04.flac", "state": state, "bytesTransferred": bytes, "size": 1000},
					},
				}},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	cli := NewClient(
		srv.URL,
		WithPollInterval(25*time.Millisecond),
		WithStallTimeout(2*time.Second),
	)

	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 1; i <= workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			id := fmt.Sprintf("tr-%d", idx)
			trs, err := cli.WaitForTransfers(context.Background(), "peer-shared", []string{id})
			if err != nil {
				errs <- err
				return
			}
			if len(trs) != 1 || trs[0].ID != id {
				errs <- fmt.Errorf("unexpected transfers for %s: %+v", id, trs)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent WaitForTransfers failed: %v", err)
	}

	// With 4 concurrent callers and completion on tick 3, shared polling should issue ~3 calls (certainly <= 5, not 12+).
	if got := listCalls.Load(); got > 5 {
		t.Fatalf("expected shared poll coordinator to issue <= 5 ListDownloads calls across 4 concurrent callers, got %d", got)
	}
}

func TestSharedPollCoordinatorStallAndContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v0/transfers/downloads" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"username": "peer-stall",
			"directories": []map[string]any{{
				"directory": "Album",
				"files": []map[string]any{
					{"id": "tr-stall", "filename": "01.flac", "state": "InProgress", "bytesTransferred": 10, "size": 1000},
					{"id": "tr-cancel", "filename": "02.flac", "state": "InProgress", "bytesTransferred": 10, "size": 1000},
				},
			}},
		}})
	}))
	defer srv.Close()

	cli := NewClient(
		srv.URL,
		WithPollInterval(15*time.Millisecond),
		WithStallTimeout(90*time.Millisecond),
	)

	// 1. Context cancellation exits immediately without waiting for stall timeout.
	ctxCancel, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	_, err := cli.WaitForTransfers(ctxCancel, "peer-stall", []string{"tr-cancel"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}

	// 2. Stalled transfer returns ErrTransferStalled.
	_, err = cli.WaitForTransfers(context.Background(), "peer-stall", []string{"tr-stall"})
	if !errors.Is(err, ErrTransferStalled) {
		t.Fatalf("expected ErrTransferStalled, got %v", err)
	}
}

func TestDownloadPollerNoBusyLoopAfterWaiterChurn(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, WithPollInterval(40*time.Millisecond))
	ctx := context.Background()

	// Trigger waiter churn: add -> remove (closes stopCh) -> add again before loop exits.
	cli.poller.addWaiter(ctx, cli)
	cli.poller.removeWaiter()
	cli.poller.addWaiter(ctx, cli)
	time.Sleep(120 * time.Millisecond)
	cli.poller.removeWaiter()

	// At 40ms poll interval over 120ms, we expect ~3-4 calls, never a tight busy-loop (e.g. > 20).
	if got := calls.Load(); got > 15 {
		t.Fatalf("poller busy-looped after waiter churn: %d calls in 120ms", got)
	}
}
