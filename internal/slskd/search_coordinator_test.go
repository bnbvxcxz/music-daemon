package slskd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSearchCoordinatorSerializesAndPreemptsBackground(t *testing.T) {
	var active atomic.Int32
	var maxActive atomic.Int32
	var mu sync.Mutex
	var order []string

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v0/searches":
			var body struct {
				ID         string `json:"id"`
				SearchText string `json:"searchText"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode search body: %v", err)
			}
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			mu.Lock()
			order = append(order, body.SearchText)
			mu.Unlock()
			if body.SearchText == "bg-1" {
				close(firstEntered)
				<-releaseFirst
			}
			id := body.ID
			if id == "" {
				id = "search-" + body.SearchText
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "state": "InProgress"})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v0/searches/"):
			_ = json.NewEncoder(w).Encode(Search{
				ID:         strings.TrimPrefix(r.URL.Path, "/api/v0/searches/"),
				State:      "Completed",
				IsComplete: true,
				Responses: []SearchResponse{{
					Username: "peer1",
					Files:    []SearchFile{{Filename: "track.flac", BitRate: 900}},
				}},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v0/searches/"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v0/searches/"):
			active.Add(-1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient(
		srv.URL,
		WithHTTPClient(srv.Client()),
		WithPollInterval(time.Millisecond),
		WithSearchSpacing(time.Millisecond),
	)

	var wg sync.WaitGroup
	errs := make(chan error, 3)

	// Start bg-1 and wait until it holds the search slot.
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := cli.SearchAndPoll(context.Background(), "bg-1", SearchOptions{BypassCache: true})
		if err != nil {
			errs <- fmt.Errorf("bg-1: %w", err)
		}
	}()
	<-firstEntered

	// Queue bg-2 behind bg-1.
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := cli.SearchAndPoll(context.Background(), "bg-2", SearchOptions{BypassCache: true})
		if err != nil {
			errs <- fmt.Errorf("bg-2: %w", err)
		}
	}()
	// Wait until bg-2 is queued in the coordinator.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		cli.searchCoord.mu.Lock()
		n := len(cli.searchCoord.background)
		cli.searchCoord.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	// Queue interactive-1 after bg-2; it must preempt bg-2 once bg-1 completes.
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := cli.SearchAndPoll(context.Background(), "interactive-1", SearchOptions{BypassCache: true, Interactive: true})
		if err != nil {
			errs <- fmt.Errorf("interactive-1: %w", err)
		}
	}()
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		cli.searchCoord.mu.Lock()
		n := len(cli.searchCoord.interactive)
		cli.searchCoord.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	close(releaseFirst)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if got := maxActive.Load(); got != 1 {
		t.Fatalf("expected max concurrent slskd searches = 1, got %d", got)
	}
	want := []string{"bg-1", "interactive-1", "bg-2"}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != len(want) {
		t.Fatalf("expected search order %v, got %v", want, order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("expected search order %v, got %v", want, order)
		}
	}
}

func TestSearchCoordinatorCanceledWaiterDoesNotLeakSlot(t *testing.T) {
	sc := newSearchCoordinator()
	rel1, err := sc.Acquire(context.Background(), false)
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := sc.Acquire(ctx, true); err == nil {
		t.Fatal("expected canceled acquire error")
	}
	rel1()

	rel2, err := sc.Acquire(context.Background(), false)
	if err != nil {
		t.Fatalf("acquire after cancel: %v", err)
	}
	rel2()
}
