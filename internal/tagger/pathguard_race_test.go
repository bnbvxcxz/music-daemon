package tagger

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestPathGuardConcurrentSetRootsAndAssertWritableNoDeadlock(t *testing.T) {
	tmp := t.TempDir()
	rw := filepath.Join(tmp, "rw")
	ro := filepath.Join(tmp, "ro")
	target := filepath.Join(rw, "Artist", "Album", "01.flac")

	g := NewPathGuard([]string{rw}, []string{ro})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if _, err := g.AssertWritablePath(target); err != nil {
					t.Errorf("AssertWritablePath unexpected err: %v", err)
					return
				}
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				g.SetRoots([]string{rw}, []string{ro})
			}
		}()
	}
	wg.Wait()
}

func TestPathGuardBlocksDanglingSymlinkToReadOnlyRoot(t *testing.T) {
	tmp := t.TempDir()
	rw := filepath.Join(tmp, "rw")
	ro := filepath.Join(tmp, "ro")
	if err := os.MkdirAll(rw, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(rw, "01.flac")
	if err := os.Symlink(filepath.Join(ro, "nonexistent.flac"), dangling); err != nil {
		t.Fatal(err)
	}

	g := NewPathGuard([]string{rw}, []string{ro})
	roHit, err := g.IsReadOnlyPath(dangling)
	if err != nil || !roHit {
		t.Fatalf("IsReadOnlyPath(dangling) = (%v, %v), want (true, nil)", roHit, err)
	}
	if _, err := g.AssertWritablePath(dangling); !errors.Is(err, ErrReadOnlyPath) {
		t.Fatalf("AssertWritablePath(dangling) = %v, want ErrReadOnlyPath", err)
	}
}
