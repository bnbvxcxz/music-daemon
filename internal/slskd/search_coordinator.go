package slskd

import (
	"context"
	"sync"
)

type searchWaiter struct {
	ch chan struct{}
}

// searchCoordinator serializes Soulseek searches across interactive and background
// callers so at most one search runs against slskd at a time. Interactive callers
// preempt queued background callers for the next available search slot.
type searchCoordinator struct {
	mu          sync.Mutex
	inFlight    bool
	interactive []*searchWaiter
	background  []*searchWaiter
}

func newSearchCoordinator() *searchCoordinator {
	return &searchCoordinator{}
}

// Acquire blocks until the caller owns the single search slot or ctx is canceled.
// The returned release function must be called exactly once when the search finishes.
func (sc *searchCoordinator) Acquire(ctx context.Context, interactive bool) (func(), error) {
	sc.mu.Lock()
	if !sc.inFlight {
		sc.inFlight = true
		sc.mu.Unlock()
		return sc.makeRelease(), nil
	}
	w := &searchWaiter{ch: make(chan struct{})}
	if interactive {
		sc.interactive = append(sc.interactive, w)
	} else {
		sc.background = append(sc.background, w)
	}
	sc.mu.Unlock()

	select {
	case <-w.ch:
		if ctx.Err() != nil {
			sc.release()
			return nil, ctx.Err()
		}
		return sc.makeRelease(), nil
	case <-ctx.Done():
		sc.mu.Lock()
		removed := false
		if interactive {
			sc.interactive, removed = removeWaiter(sc.interactive, w)
		} else {
			sc.background, removed = removeWaiter(sc.background, w)
		}
		sc.mu.Unlock()
		if !removed {
			// Ownership was already transferred to this waiter concurrently.
			sc.release()
		}
		return nil, ctx.Err()
	}
}

func (sc *searchCoordinator) makeRelease() func() {
	var once sync.Once
	return func() {
		once.Do(sc.release)
	}
}

func (sc *searchCoordinator) release() {
	sc.mu.Lock()
	if len(sc.interactive) > 0 {
		next := sc.interactive[0]
		sc.interactive[0] = nil
		sc.interactive = sc.interactive[1:]
		sc.mu.Unlock()
		close(next.ch)
		return
	}
	if len(sc.background) > 0 {
		next := sc.background[0]
		sc.background[0] = nil
		sc.background = sc.background[1:]
		sc.mu.Unlock()
		close(next.ch)
		return
	}
	sc.inFlight = false
	sc.mu.Unlock()
}

func removeWaiter(q []*searchWaiter, target *searchWaiter) ([]*searchWaiter, bool) {
	for i, w := range q {
		if w == target {
			copy(q[i:], q[i+1:])
			q[len(q)-1] = nil
			return q[:len(q)-1], true
		}
	}
	return q, false
}
