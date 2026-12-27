package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
)

func TestWorkerProbeServicesPopulatesLeechWarningAndUpdate(t *testing.T) {
	slskdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v0/application":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": map[string]string{"current": "0.22.1"},
				"server":  map[string]any{"state": "Connected, LoggedIn", "isConnected": true, "isLoggedIn": true},
			})
		case "/api/v0/options":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"directories": map[string]string{"downloads": "/downloads"},
				"transfers": map[string]any{
					"upload": map[string]int{"slots": 2, "speedLimit": 10000},
				},
			})
		case "/api/v0/shares":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer slskdSrv.Close()

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "0.22.3"})
	}))
	defer ghSrv.Close()

	reg := domain.NewServiceHealthRegistry()
	wrk := NewWorker(Config{}, nil, nil, nil, slskd.NewClient(slskdSrv.URL), nil, nil, nil, nil, nil, nil)
	wrk.SetHealthRegistry(reg)
	wrk.SetReleaseChecker(slskd.NewReleaseCheckerWithClient(ghSrv.Client(), ghSrv.URL, 12*time.Hour, time.Now))

	wrk.ProbeServicesNow(context.Background())

	snap := reg.Slskd()
	if !snap.Configured || !snap.Reachable {
		t.Fatalf("expected slskd configured & reachable, got %+v", snap)
	}
	if !snap.NotSharing || !snap.SharesLoaded || snap.SharedFiles != 0 || snap.SharedDirs != 0 {
		t.Fatalf("expected NotSharing=true with 0 shares, got %+v", snap)
	}
	if !snap.UpdateAvailable || snap.Version != "0.22.1" || snap.LatestVersion != "0.22.3" {
		t.Fatalf("expected UpdateAvailable 0.22.1 -> 0.22.3, got %+v", snap)
	}
	if !snap.UploadThrottled || snap.UploadSlots != 2 || snap.UploadSpeedLimit != 10000 {
		t.Fatalf("expected UploadThrottled=true (slots=2, speed=10000), got %+v", snap)
	}
}

func TestWorkerProbeServicesDoesNotOverwriteReplacedClient(t *testing.T) {
	inFlight := make(chan struct{})
	release := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v0/application":
			close(inFlight)
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.22.1",
				"server":  map[string]any{"state": "Connected, LoggedIn", "isConnected": true, "isLoggedIn": true},
			})
		case "/api/v0/shares":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer slowSrv.Close()

	reg := domain.NewServiceHealthRegistry()
	wrk := NewWorker(Config{}, nil, nil, nil, slskd.NewClient(slowSrv.URL), nil, nil, nil, nil, nil, nil)
	wrk.SetHealthRegistry(reg)

	done := make(chan struct{})
	go func() {
		wrk.ProbeServicesNow(context.Background())
		close(done)
	}()

	<-inFlight
	// Swap out slskd while the probe is mid-flight, then allow the old probe to finish.
	wrk.SetDownloaders(nil, nil, nil)
	close(release)
	<-done

	if snap := reg.Slskd(); snap.Configured || snap.NotSharing {
		t.Fatalf("stale in-flight probe overwrote cleared slskd config: %+v", snap)
	}
}

func TestWorkerProbeServicesFlagsSoulseekBanDisconnect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v0/application" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.22.3",
				"server":  map[string]any{"state": "Disconnected", "isConnected": false, "isLoggedIn": false},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	reg := domain.NewServiceHealthRegistry()
	wrk := NewWorker(Config{}, nil, nil, nil, slskd.NewClient(srv.URL), nil, nil, nil, nil, nil, nil)
	wrk.SetHealthRegistry(reg)
	wrk.ProbeServicesNow(context.Background())

	snap := reg.Slskd()
	if !snap.Disconnected || snap.BanReason == "" {
		t.Fatalf("expected Disconnected=true and BanReason populated, got %+v", snap)
	}
	if st, ok := reg.Get("slskd"); !ok || st.OK {
		t.Fatalf("expected slskd service status OK=false, got %+v (ok=%v)", st, ok)
	}
}

func TestWorkerProbeServicesTransientConnectingClassification(t *testing.T) {
	var state atomic.Value
	state.Store("Connecting")
	var loggedIn atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v0/application":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "0.22.3",
				"server": map[string]any{
					"state":       state.Load().(string),
					"isConnected": false,
					"isLoggedIn":  loggedIn.Load(),
				},
			})
		case "/api/v0/shares":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	reg := domain.NewServiceHealthRegistry()
	wrk := NewWorker(Config{}, nil, nil, nil, slskd.NewClient(srv.URL), nil, nil, nil, nil, nil, nil)
	wrk.SetHealthRegistry(reg)

	// 1st probe: Connecting -> Connecting=true, Disconnected=false.
	wrk.ProbeServicesNow(context.Background())
	snap := reg.Slskd()
	if !snap.Connecting || snap.Disconnected || snap.BanReason != "" {
		t.Fatalf("1st probe expected Connecting=true Disconnected=false, got %+v", snap)
	}
	if st, ok := reg.Get("slskd"); !ok || !st.OK {
		t.Fatalf("expected slskd service status OK=true during transient Connecting, got %+v (ok=%v)", st, ok)
	}

	// 2nd probe: LoggingIn -> still Connecting=true, Disconnected=false.
	state.Store("LoggingIn")
	wrk.ProbeServicesNow(context.Background())
	snap = reg.Slskd()
	if !snap.Connecting || snap.Disconnected {
		t.Fatalf("2nd probe expected Connecting=true Disconnected=false, got %+v", snap)
	}

	// 3rd consecutive probe stuck connecting -> escalates to Disconnected=true.
	wrk.ProbeServicesNow(context.Background())
	snap = reg.Slskd()
	if !snap.Disconnected || snap.Connecting || snap.BanReason == "" {
		t.Fatalf("3rd probe expected Disconnected=true escalation, got %+v", snap)
	}
	if st, ok := reg.Get("slskd"); !ok || st.OK {
		t.Fatalf("expected slskd service status OK=false after sustained connecting, got %+v (ok=%v)", st, ok)
	}
}

type fakeProbeSlskd struct {
	SlskdClient
	calls int
	err   error
	st    slskd.ApplicationStatus
}

func (f *fakeProbeSlskd) TestConnection(context.Context) (slskd.ApplicationStatus, error) {
	f.calls++
	if f.err != nil {
		return slskd.ApplicationStatus{}, f.err
	}
	return f.st, nil
}

func TestWorkerProbeServicesTimeoutBackoff(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	reg := domain.NewServiceHealthRegistry()
	fake := &fakeProbeSlskd{err: context.DeadlineExceeded}
	wrk := NewWorker(Config{}, nil, nil, nil, fake, nil, nil, nil, nil, nil, nil)
	wrk.SetHealthRegistry(reg)
	wrk.probe.nowFn = func() time.Time { return now }

	// 1st probe times out -> sets 30s backoff.
	wrk.ProbeServicesNow(context.Background())
	if fake.calls != 1 {
		t.Fatalf("expected 1 call after first timeout, got %d", fake.calls)
	}

	// 10s later: still in backoff, should NOT probe.
	now = now.Add(10 * time.Second)
	wrk.ProbeServicesNow(context.Background())
	if fake.calls != 1 {
		t.Fatalf("expected backoff to skip probe at +10s, got %d calls", fake.calls)
	}

	// 31s from start: backoff elapsed, 2nd timeout -> 60s backoff.
	now = now.Add(21 * time.Second)
	wrk.ProbeServicesNow(context.Background())
	if fake.calls != 2 {
		t.Fatalf("expected 2 calls after 30s backoff elapsed, got %d", fake.calls)
	}

	// 40s later (< 60s): still backed off.
	now = now.Add(40 * time.Second)
	wrk.ProbeServicesNow(context.Background())
	if fake.calls != 2 {
		t.Fatalf("expected 60s backoff to skip probe at +40s, got %d calls", fake.calls)
	}

	// 25s later (> 60s) with healthy response: succeeds and resets backoff.
	fake.err = nil
	fake.st = slskd.ApplicationStatus{ServerState: "Connected, LoggedIn", IsConnected: true, IsLoggedIn: true, Version: "0.22.3"}
	now = now.Add(25 * time.Second)
	wrk.ProbeServicesNow(context.Background())
	if fake.calls != 3 {
		t.Fatalf("expected probe to resume after 60s backoff, got %d calls", fake.calls)
	}
	if snap := reg.Slskd(); !snap.Reachable || snap.Disconnected {
		t.Fatalf("expected healthy reachable snapshot after recovery, got %+v", snap)
	}
}
