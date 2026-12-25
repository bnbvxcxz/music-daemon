package app

import (
	"archive/zip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func TestRotatingFileWriterReturnsErrorAndDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	w, err := NewRotatingFileWriter(dir, 32, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// Make directory read-only so rotateLocked/openCurrent fails cleanly without nil-deref.
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o755) }()
	w.file = nil
	if _, err := w.Write([]byte("hello")); err == nil {
		t.Skip("running as root or chmod 0555 allowed file creation")
	}
}

func TestHomeStatusBadgeClassAndArtistCSVPrecedence(t *testing.T) {
	if got := (WantedRow{Status: domain.WantedStatusFailed}).HomeStatusBadgeClass(); got != "badge-err" {
		t.Fatalf("failed badge = %q, want badge-err", got)
	}
	if got := (WantedRow{Status: domain.WantedStatusCanceled}).HomeStatusBadgeClass(); got != "" {
		t.Fatalf("canceled badge = %q, want empty", got)
	}
	if got := (WantedRow{Status: domain.WantedStatusSkipped}).HomeStatusBadgeClass(); got != "" {
		t.Fatalf("skipped badge = %q, want empty", got)
	}

	// Artist name containing '|' in CSV must split on ',' first.
	cols := splitArtistLineFields(`"Artist | Band",11111111-1111-4111-8111-111111111111,true,custom,,selected,Album|EP`)
	if len(cols) != 7 || cols[0] != "Artist | Band" || cols[6] != "Album|EP" {
		t.Fatalf("splitArtistLineFields CSV with pipe = %q", cols)
	}
}

func TestDotDotSegmentBoundaryHelpersApp(t *testing.T) {
	root := t.TempDir()
	if got := firstChildDirName(root, filepath.Join(root, "..hidden", "01.flac")); got != "..hidden" {
		t.Fatalf("firstChildDirName(..hidden) = %q, want ..hidden", got)
	}
	rawDir := filepath.Join(root, "raw")
	extDir := filepath.Join(root, "ext")
	_ = os.MkdirAll(filepath.Join(rawDir, "..hidden"), 0o755)
	if rel, ok := uploadRelForSrc(filepath.Join(rawDir, "..hidden", "01.flac"), rawDir, extDir); !ok || rel != "..hidden/01.flac" {
		t.Fatalf("uploadRelForSrc(..hidden) = (%q, %v)", rel, ok)
	}
	if _, ok := uploadRelForSrc(filepath.Join(root, "outside.flac"), rawDir, extDir); ok {
		t.Fatal("expected uploadRelForSrc to reject outside path")
	}
}

func TestListenBrainzSSRFProbeAndMutationCallback(t *testing.T) {
	lbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer lbSrv.Close()

	b := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	_ = b.SaveDownloaderConfig(context.Background(), DownloaderConfig{
		ListenBrainzURL: lbSrv.URL,
		SlskdURL:        lbSrv.URL,
	})
	checks := b.TestConnections(context.Background())
	var lbOK, slskdOK bool
	for _, c := range checks {
		if c.Name == "service:listenbrainz" {
			lbOK = c.OK
		}
		if c.Name == "service:slskd" {
			slskdOK = c.OK
		}
	}
	if lbOK {
		t.Fatal("expected ListenBrainz loopback probe to be blocked by SSRF-safe client")
	}
	if !slskdOK {
		t.Fatal("expected LAN slskd loopback probe to succeed via NewClient")
	}

	called := false
	b.SetOnMutationWrite(func() { called = true })
	b.notifyMutationWrite()
	if !called {
		t.Fatal("expected SetOnMutationWrite callback to fire")
	}
}

func TestExtractZipSafeValidArchive(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "test.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("track.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("ok"))
	_ = zw.Close()
	_ = f.Close()

	dst := filepath.Join(dir, "out")
	if err := extractZipSafe(zipPath, dst); err != nil {
		t.Fatalf("extractZipSafe: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dst, "track.txt"))
	if err != nil || string(raw) != "ok" {
		t.Fatalf("extracted content = (%q, %v)", string(raw), err)
	}
}

func TestSaveExtendedSettingsNoMutationOnNilOrError(t *testing.T) {
	b := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sched := worker.NewUsageScheduler(worker.DefaultSleepConfig(), time.Now())
	b.SetScheduler(sched)
	// Without DB, stateSet returns nil; verify SaveExtendedSettings updates cleanly.
	hyg := worker.HygieneConfig{EnableReplayGain: true}
	if err := b.SaveExtendedSettings(context.Background(), worker.SleepConfig{ManualSleep: true}, hyg, worker.ReleasePreferences{}); err != nil {
		t.Fatalf("SaveExtendedSettings: %v", err)
	}
	if !b.hygiene.EnableReplayGain || !sched.Config().ManualSleep {
		t.Fatal("expected SaveExtendedSettings to update hygiene and scheduler")
	}
	if err := b.ToggleSleepMode(context.Background(), false); err != nil {
		t.Fatalf("ToggleSleepMode: %v", err)
	}
	if sched.Config().ManualSleep {
		t.Fatal("expected ToggleSleepMode(false) to clear ManualSleep")
	}
	_ = strings.TrimSpace("")
}
