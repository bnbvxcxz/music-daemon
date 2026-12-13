package worker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
			_ = json.NewEncoder(w).Encode(map[string]any{"directories": map[string]string{"downloads": "/downloads"}})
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
