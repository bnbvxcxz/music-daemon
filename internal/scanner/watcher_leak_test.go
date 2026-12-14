package scanner

import (
	"context"
	"runtime"
	"testing"
	"time"
)

func TestWatcherStopNoGoroutineLeak(t *testing.T) {
	dir := t.TempDir()
	w := NewWatcher(WatcherConfig{
		Roots:         []string{dir},
		Debounce:      20 * time.Millisecond,
		InitialRetry:  20 * time.Millisecond,
		MaxRetryDelay: 50 * time.Millisecond,
	}, func(context.Context) {})

	runtime.GC()
	baseline := runtime.NumGoroutine()

	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- w.Run(ctx)
		}()
		time.Sleep(40 * time.Millisecond)
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Watcher.Run did not exit after context cancel")
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+1 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("goroutine leak after Watcher stop: baseline=%d current=%d", baseline, runtime.NumGoroutine())
}
