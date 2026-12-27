package subsonic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestStartScanGetScanStatusAndDebounce(t *testing.T) {
	var startCalls atomic.Int32
	var gotUser, gotToken, gotSalt string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotUser = q.Get("u")
		gotToken = q.Get("t")
		gotSalt = q.Get("s")
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/rest/startScan":
			startCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status": "ok",
					"scanStatus": map[string]any{
						"scanning": true,
						"count":    120,
					},
				},
			})
		case "/rest/getScanStatus":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status": "ok",
					"scanStatus": map[string]any{
						"scanning":    false,
						"count":       125,
						"folderCount": 12,
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "admin", "secret")
	st, err := client.StartScan(context.Background())
	if err != nil {
		t.Fatalf("StartScan: %v", err)
	}
	if !st.Scanning || st.Count != 120 {
		t.Fatalf("unexpected startScan status: %+v", st)
	}
	if gotUser != "admin" || gotToken == "" || gotSalt == "" {
		t.Fatalf("expected salted token auth params, got u=%q t=%q s=%q", gotUser, gotToken, gotSalt)
	}

	st2, err := client.GetScanStatus(context.Background())
	if err != nil {
		t.Fatalf("GetScanStatus: %v", err)
	}
	if st2.Scanning || st2.Count != 125 || st2.FolderCount != 12 {
		t.Fatalf("unexpected getScanStatus: %+v", st2)
	}

	// Verify DebouncedScanner coalesces rapid TriggerScan bursts into a single startScan call.
	startCalls.Store(0)
	debounced := NewDebouncedScanner(context.Background(), client, 30*time.Millisecond, nil)
	defer debounced.Stop()

	debounced.TriggerScan()
	time.Sleep(10 * time.Millisecond)
	debounced.TriggerScan()
	time.Sleep(10 * time.Millisecond)
	debounced.TriggerScan()

	time.Sleep(80 * time.Millisecond)
	if got := startCalls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced startScan call, got %d", got)
	}
}

func TestStartScanUnsupportedCapabilityIsRecordedAndMuted(t *testing.T) {
	var startCalls atomic.Int32
	var errCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/startScan" {
			startCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status": "failed",
					"error": map[string]any{
						"code":    0,
						"message": "Unsupported request: startscan",
					},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "admin", "secret")
	if _, err := client.StartScan(context.Background()); !errors.Is(err, ErrScanUnsupported) {
		t.Fatalf("expected ErrScanUnsupported, got %v", err)
	}
	if !client.IsScanUnsupported() {
		t.Fatal("expected IsScanUnsupported() == true")
	}
	// Repeat calls skip HTTP entirely.
	if _, err := client.StartScan(context.Background()); !errors.Is(err, ErrScanUnsupported) {
		t.Fatalf("expected cached ErrScanUnsupported, got %v", err)
	}
	if got := startCalls.Load(); got != 1 {
		t.Fatalf("expected 1 HTTP attempt before caching capability, got %d", got)
	}

	// DebouncedScanner skips calling onErr for unsupported startScan.
	d := NewDebouncedScanner(context.Background(), client, 15*time.Millisecond, func(error) {
		errCount.Add(1)
	})
	defer d.Stop()
	d.TriggerScan()
	time.Sleep(50 * time.Millisecond)
	if errCount.Load() != 0 {
		t.Fatalf("expected 0 onErr invocations when startScan unsupported, got %d", errCount.Load())
	}
}

func TestSearch3AndBuildStreamURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("u") != "alice" || q.Get("t") == "" || q.Get("s") == "" {
			t.Fatalf("missing salted token auth: %v", q)
		}
		if q.Get("p") != "" {
			t.Fatalf("plaintext password should never be sent")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/rest/search3":
			if q.Get("query") != "Boris Pink" || q.Get("songCount") != "2" {
				t.Fatalf("unexpected search3 query params: %v", q)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status": "ok",
					"searchResult3": map[string]any{
						"song": []map[string]any{
							{"id": "tr-42", "title": "Farewell", "artist": "Boris", "album": "Pink", "track": 1, "duration": 452},
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "alice", "hunter2")
	songs, err := client.Search3(context.Background(), "Boris Pink", 2)
	if err != nil {
		t.Fatalf("Search3: %v", err)
	}
	if len(songs) != 1 || songs[0].ID != "tr-42" || songs[0].Title != "Farewell" {
		t.Fatalf("unexpected songs: %+v", songs)
	}

	streamURL, err := client.BuildStreamURL("tr-42")
	if err != nil {
		t.Fatalf("BuildStreamURL: %v", err)
	}
	if streamURL == "" || !containsAll(streamURL, "/rest/stream?", "id=tr-42", "u=alice", "t=", "s=") {
		t.Fatalf("unexpected stream URL: %q", streamURL)
	}
	if containsAll(streamURL, "hunter2") {
		t.Fatalf("stream URL leaked plaintext password: %q", streamURL)
	}
}

func TestDebouncedScannerResetGenerationNoDoubleScan(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","scanStatus":{"scanning":true}}}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "u", "p")
	d := NewDebouncedScanner(context.Background(), c, 20*time.Millisecond, nil)
	defer d.Stop()

	for i := 0; i < 8; i++ {
		d.TriggerScan()
		time.Sleep(8 * time.Millisecond)
	}
	time.Sleep(70 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 scan after overlapping resets, got %d", got)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestDebouncedScannerRetriesOnceAndWaitsOnStop(t *testing.T) {
	// 1. Single bounded retry on transient error.
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","scanStatus":{"scanning":true}}}`))
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "u", "p")
	ds := NewDebouncedScanner(context.Background(), cli, 15*time.Millisecond, nil)
	ds.TriggerScan()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	ds.Stop()
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 1 retry (2 total calls), got %d", got)
	}

	// 2. Stop cancels in-flight StartScan and waits for callback completion.
	started := make(chan struct{})
	srvBlock := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer func() {
		srvBlock.CloseClientConnections()
		srvBlock.Close()
	}()

	errCh := make(chan error, 1)
	ds2 := NewDebouncedScanner(context.Background(), NewClient(srvBlock.URL, "u", "p"), 10*time.Millisecond, func(err error) {
		errCh <- err
	})
	ds2.TriggerScan()
	<-started
	ds2.Stop()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from StartScan on Stop, got %v", err)
		}
	default:
		t.Fatal("expected Stop to wait for in-flight StartScan callback to finish")
	}
}
