package scanner

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatcherDebounceAndIgnores(t *testing.T) {
	root := t.TempDir()
	ignoreDir := filepath.Join(root, "staging")
	if err := os.MkdirAll(ignoreDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	w := NewWatcher(WatcherConfig{
		Roots:      []string{root},
		IgnoreDirs: []string{ignoreDir},
		Debounce:   60 * time.Millisecond,
	}, func(context.Context) {
		calls.Add(1)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = w.Run(ctx) }()

	// Give fsnotify a moment to attach watches.
	time.Sleep(80 * time.Millisecond)

	// Ignored temp/staging/write-probe files should not trigger a scan.
	_ = os.WriteFile(filepath.Join(root, ".music-daemon-tmp.flac"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".md-perm-12345"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".md-rollback-12345"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(root, ".quarantine-copy-12345"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(ignoreDir, "ignored.flac"), []byte("x"), 0o644)
	time.Sleep(150 * time.Millisecond)
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected 0 callbacks for ignored paths, got %d", got)
	}

	// Burst of real file writes should debounce into 1 callback.
	_ = os.WriteFile(filepath.Join(root, "track1.flac"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "track2.flac"), []byte("b"), 0o644)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 debounced callback, got %d", got)
	}

	// Subdirectory created during SuppressFor must still be added to fsnotify watch tree.
	w.SuppressFor(120 * time.Millisecond)
	subDir := filepath.Join(root, "NewAlbum")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	_ = os.WriteFile(filepath.Join(subDir, "01.flac"), []byte("x"), 0o644)
	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		if calls.Load() >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := calls.Load(); got < 2 {
		t.Fatalf("expected new subdir created during suppress window to trigger callback, got calls=%d", got)
	}
}

func TestWatcherPanicPreservesPendingChange(t *testing.T) {
	root := t.TempDir()
	var calls atomic.Int32
	inFirst := make(chan struct{})
	releaseFirst := make(chan struct{})
	w := NewWatcher(WatcherConfig{
		Roots:    []string{root},
		Debounce: 25 * time.Millisecond,
	}, func(context.Context) {
		n := calls.Add(1)
		if n == 1 {
			close(inFirst)
			<-releaseFirst
			panic("boom")
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = w.Run(ctx) }()

	time.Sleep(50 * time.Millisecond)
	_ = os.WriteFile(filepath.Join(root, "a.flac"), []byte("a"), 0o644)
	select {
	case <-inFirst:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first onChange")
	}

	// Trigger a second change while first is running, then let first panic.
	_ = os.WriteFile(filepath.Join(root, "b.flac"), []byte("b"), 0o644)
	time.Sleep(60 * time.Millisecond)
	close(releaseFirst)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= 2 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected pending change to run after panic recovery, got calls=%d", calls.Load())
}
