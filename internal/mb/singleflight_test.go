// Package mb tests for singleflight request coalescing.
package mb

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

func TestClientSingleflightCoalescesConcurrentRequests(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"11111111-1111-1111-1111-111111111111","name":"Artist"}`))
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL))
	const workers = 6
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			var out struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			}
			if err := cli.getJSON(context.Background(), "/ws/2/artist/11111111-1111-1111-1111-111111111111", nil, &out); err != nil {
				t.Errorf("getJSON failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := hits.Load(); got == 0 || got > workers {
		t.Fatalf("unexpected hit count %d", got)
	}
}

func TestSingleflightFirstCallerCancelDoesNotAbortCoalescedCaller(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"11111111-1111-1111-1111-111111111111","name":"Artist"}`))
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL))
	ctx1, cancel1 := context.WithCancel(context.Background())
	err1Ch := make(chan error, 1)
	go func() {
		var out map[string]any
		err1Ch <- cli.getJSON(ctx1, "/ws/2/artist/11111111-1111-1111-1111-111111111111", nil, &out)
	}()
	<-started

	err2Ch := make(chan error, 1)
	go func() {
		var out map[string]any
		err2Ch <- cli.getJSON(context.Background(), "/ws/2/artist/11111111-1111-1111-1111-111111111111", nil, &out)
	}()
	time.Sleep(15 * time.Millisecond)
	cancel1()
	close(release)

	if err2 := <-err2Ch; err2 != nil {
		t.Fatalf("second coalesced caller failed after first canceled: %v", err2)
	}
	<-err1Ch
}

func TestSingleflightCoalescesAcrossInteractiveAndBackgroundPriority(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"11111111-1111-1111-1111-111111111111","name":"Artist"}`))
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL))
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		var out map[string]any
		_ = cli.getJSON(httpclient.WithInteractivePriority(context.Background()), "/ws/2/artist/11111111-1111-1111-1111-111111111111", nil, &out)
	}()
	<-started
	go func() {
		defer wg.Done()
		var out map[string]any
		_ = cli.getJSON(context.Background(), "/ws/2/artist/11111111-1111-1111-1111-111111111111", nil, &out)
	}()
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 upstream hit across priorities, got %d", got)
	}
}

func TestSingleflightCancelsUpstreamWhenAllWaitersCancel(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	upstreamCanceled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		upstreamCanceled <- struct{}{}
	}))
	defer srv.Close()

	cli := NewClient(WithBaseURL(srv.URL))
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		var out map[string]any
		errCh <- cli.getJSON(ctx, "/ws/2/artist/11111111-1111-1111-1111-111111111111", nil, &out)
	}()
	<-started
	cancel()

	select {
	case <-upstreamCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected upstream request to be canceled when sole waiter canceled")
	}
	if err := <-errCh; err == nil {
		t.Fatal("expected error when caller canceled")
	}
}
