package worker

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestWorkerShutdownNoGoroutineLeak(t *testing.T) {
	st := store.New(nil)
	cfg := Config{
		SweepInterval: 50 * time.Millisecond,
		PollInterval:  50 * time.Millisecond,
		StagingRoot:   t.TempDir(),
	}
	w := NewWorker(cfg, st, NewPostgresQueue(st), nil, nil, nil, nil, nil, nil, nil, nil)

	runtime.GC()
	baseline := runtime.NumGoroutine()

	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- w.Start(ctx)
		}()
		time.Sleep(40 * time.Millisecond)
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Worker.Start did not exit after context cancel")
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
	t.Fatalf("goroutine leak after Worker shutdown: baseline=%d current=%d", baseline, runtime.NumGoroutine())
}

func FuzzParseCueSheet(f *testing.F) {
	f.Add("FILE \"album.flac\" WAVE\n  TRACK 01 AUDIO\n    TITLE \"Intro\"\n    INDEX 01 00:00:00\n  TRACK 02 AUDIO\n    TITLE \"Next\"\n    INDEX 01 03:15:42\n")
	f.Add("REM GENRE Electronic\nFILE \"disc.wav\" WAVE\n  TRACK 01 AUDIO\n    INDEX 00 00:00:00\n    INDEX 01 00:02:00\n")
	f.Add("")
	f.Add("TRACK 999 AUDIO\nINDEX 01 999:99:99\n")

	f.Fuzz(func(t *testing.T, data string) {
		if len(data) > 64*1024 {
			return
		}
		p := filepath.Join(t.TempDir(), "test.cue")
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = ParseCueSheet(p)
	})
}
