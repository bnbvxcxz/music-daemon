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
