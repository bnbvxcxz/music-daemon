// Package scanner provides a debounced fsnotify filesystem watcher for music roots.
package scanner

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/fsnotify/fsnotify"
)

// WatcherConfig represents WatcherConfig data.
type WatcherConfig struct {
	Roots         []string
	IgnoreDirs    []string
	Debounce      time.Duration
	InitialRetry  time.Duration
	MaxRetryDelay time.Duration
}

// Watcher represents Watcher data.
type Watcher struct {
	cfg           WatcherConfig
	onChange      func(context.Context)
	suppressUntil atomic.Int64
}

// NewWatcher performs NewWatcher.
func NewWatcher(cfg WatcherConfig, onChange func(context.Context)) *Watcher {
	if cfg.Debounce <= 0 {
		cfg.Debounce = 2 * time.Second
	}
	if cfg.InitialRetry <= 0 {
		cfg.InitialRetry = 2 * time.Second
	}
	if cfg.MaxRetryDelay <= 0 {
		cfg.MaxRetryDelay = 60 * time.Second
	}
	return &Watcher{cfg: cfg, onChange: onChange}
}

// SuppressFor ignores fsnotify events for d (used to suppress daemon-written .lrc/cover bursts).
func (w *Watcher) SuppressFor(d time.Duration) {
	w.suppressUntil.Store(time.Now().Add(d).UnixNano())
}

// Run implements Run.
func (w *Watcher) Run(ctx context.Context) error {
	backoff := w.cfg.InitialRetry
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		start := time.Now()
		err := w.runOnce(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil || time.Since(start) >= w.cfg.InitialRetry {
			backoff = w.cfg.InitialRetry
		}
		if err != nil {
			log.Printf("WARN fs watcher error (retrying in %s): %v", backoff, err)
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
		backoff *= 2
		if backoff > w.cfg.MaxRetryDelay {
			backoff = w.cfg.MaxRetryDelay
		}
	}
}

func (w *Watcher) runOnce(ctx context.Context) error {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create fsnotify watcher: %w", err)
	}
	defer func() { _ = fw.Close() }()

	if w.watchConfiguredRoots(fw) == 0 {
		return os.ErrNotExist
	}

	var timer *time.Timer
	var timerCh <-chan time.Time
	var changeMu sync.Mutex
	var changeRunning bool
	var changePending bool
	var wg sync.WaitGroup
	defer func() {
		if timer != nil {
			timer.Stop()
		}
		wg.Wait()
	}()

	var triggerChange func()
	triggerChange = func() {
		w.startWatcherChange(ctx, &wg, &changeMu, &changeRunning, &changePending, triggerChange)
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-fw.Events:
			if !ok {
				return nil
			}
			trigger, suppressed := w.handleWatchEvent(fw, ev)
			if trigger {
				timer, timerCh = resetDebounceTimer(timer, w.cfg.Debounce)
			} else if suppressed && timer == nil {
				until := time.Unix(0, w.suppressUntil.Load())
				delay := time.Until(until) + w.cfg.Debounce
				if delay < w.cfg.Debounce {
					delay = w.cfg.Debounce
				}
				timer, timerCh = resetDebounceTimer(timer, delay)
			}
		case err, ok := <-fw.Errors:
			if !ok {
				return nil
			}
			return err
		case <-timerCh:
			timerCh = nil
			timer = nil
			triggerChange()
		}
	}
}

func (w *Watcher) startWatcherChange(
	ctx context.Context,
	wg *sync.WaitGroup,
	changeMu *sync.Mutex,
	changeRunning, changePending *bool,
	retrigger func(),
) {
	if w.onChange == nil {
		return
	}
	changeMu.Lock()
	if *changeRunning {
		*changePending = true
		changeMu.Unlock()
		return
	}
	*changeRunning = true
	changeMu.Unlock()
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				domain.RecoverPanic("fsnotify watcher", r)
				changeMu.Lock()
				shouldRetry := *changePending && ctx.Err() == nil
				*changeRunning = false
				*changePending = false
				changeMu.Unlock()
				if shouldRetry {
					retrigger()
				}
			}
		}()
		for {
			w.onChange(ctx)
			changeMu.Lock()
			if !*changePending || ctx.Err() != nil {
				*changeRunning = false
				*changePending = false
				changeMu.Unlock()
				return
			}
			*changePending = false
			changeMu.Unlock()
		}
	}()
}

func (w *Watcher) watchConfiguredRoots(fw *fsnotify.Watcher) int {
	added := 0
	for _, root := range w.cfg.Roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		if err := w.addTree(fw, root); err == nil {
			added++
		}
	}
	return added
}

func (w *Watcher) handleWatchEvent(fw *fsnotify.Watcher, ev fsnotify.Event) (trigger bool, suppressed bool) {
	if w.shouldIgnorePath(ev.Name) {
		return false, false
	}
	if ev.Has(fsnotify.Create) {
		if info, sErr := os.Stat(ev.Name); sErr == nil && info.IsDir() {
			_ = w.addTree(fw, ev.Name)
		}
	}
	relevant := ev.Has(fsnotify.Create) || ev.Has(fsnotify.Write) || ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename)
	if !relevant {
		return false, false
	}
	if time.Now().UnixNano() < w.suppressUntil.Load() {
		return false, true
	}
	return true, false
}

func resetDebounceTimer(timer *time.Timer, debounce time.Duration) (*time.Timer, <-chan time.Time) {
	if timer == nil {
		t := time.NewTimer(debounce)
		return t, t.C
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(debounce)
	return timer, timer.C
}

func (w *Watcher) addTree(fw *fsnotify.Watcher, root string) error {
	cleanRoot := filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		cleanRoot = filepath.Clean(resolved)
	}
	if err := filepath.WalkDir(cleanRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr == nil && d.IsDir() {
			if w.shouldIgnorePath(p) {
				return filepath.SkipDir
			}
			if addErr := fw.Add(p); addErr != nil && p == cleanRoot {
				return fmt.Errorf("watch root %s: %w", p, addErr)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("walk watch tree %s: %w", cleanRoot, err)
	}
	return nil
}

func (w *Watcher) shouldIgnorePath(p string) bool {
	clean := filepath.Clean(p)
	base := filepath.Base(clean)
	if strings.HasPrefix(base, ".music-daemon-") || strings.HasPrefix(base, ".md-") || strings.HasPrefix(base, ".quarantine-copy-") {
		return true
	}
	if base == "@eaDir" || base == ".AppleDouble" || base == "__MACOSX" || base == ".git" || base == ".Trashes" || base == "#recycle" {
		return true
	}
	for _, ign := range w.cfg.IgnoreDirs {
		ign = strings.TrimSpace(ign)
		if ign == "" {
			continue
		}
		cleanIgn := filepath.Clean(ign)
		if clean == cleanIgn || strings.HasPrefix(clean, cleanIgn+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
