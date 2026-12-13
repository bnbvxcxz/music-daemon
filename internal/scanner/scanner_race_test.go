package scanner

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/judge"
)

func TestScannerConcurrentSetRootsAndScan(t *testing.T) {
	tmp := t.TempDir()
	rw := filepath.Join(tmp, "rw")
	ro := filepath.Join(tmp, "ro")
	if err := os.MkdirAll(filepath.Join(rw, "Artist", "Album"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rw, "Artist", "Album", "01.flac"), []byte("fLaC"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ro, 0o755); err != nil {
		t.Fatal(err)
	}

	s := New(RootConfig{WritableRoots: []string{rw}, ReadOnlyRoots: []string{ro}}, nil)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if _, err := s.Scan(context.Background()); err != nil {
					t.Errorf("Scan err: %v", err)
					return
				}
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				s.SetRoots(RootConfig{WritableRoots: []string{rw}, ReadOnlyRoots: []string{ro}})
				s.WithQualityProfile(judge.DefaultQualityProfile())
			}
		}()
	}
	wg.Wait()
}
