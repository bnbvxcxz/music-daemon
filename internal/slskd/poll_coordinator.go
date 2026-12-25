package slskd

import (
	"context"
	"sync"
	"time"
)

// downloadPoller coordinates concurrent WaitForTransfers callers so they share
// a single periodic ListDownloads request per poll tick.
type downloadPoller struct {
	mu            sync.Mutex
	seq           uint64
	latest        []Transfer
	latestErr     error
	notifyCh      chan struct{}
	stopCh        chan struct{}
	activeWaiters int
	running       bool
}

func newDownloadPoller() *downloadPoller {
	return &downloadPoller{
		notifyCh: make(chan struct{}),
	}
}

func (p *downloadPoller) addWaiter(ctx context.Context, c *Client) {
	p.mu.Lock()
	p.activeWaiters++
	if p.stopCh == nil {
		p.stopCh = make(chan struct{})
	}
	if !p.running {
		p.running = true
		if p.notifyCh == nil {
			p.notifyCh = make(chan struct{})
		}
		stopCh := p.stopCh
		p.mu.Unlock()
		go p.loop(context.WithoutCancel(ctx), c, stopCh)
		return
	}
	p.mu.Unlock()
}

func (p *downloadPoller) removeWaiter() {
	p.mu.Lock()
	if p.activeWaiters > 0 {
		p.activeWaiters--
	}
	if p.activeWaiters == 0 && p.stopCh != nil {
		close(p.stopCh)
		p.stopCh = nil
	}
	p.mu.Unlock()
}

func (p *downloadPoller) waitForTick(ctx context.Context, lastSeq uint64) (uint64, []Transfer, bool, error) {
	for {
		p.mu.Lock()
		if p.seq > lastSeq {
			seq := p.seq
			snapshot := append([]Transfer(nil), p.latest...)
			err := p.latestErr
			p.mu.Unlock()
			return seq, snapshot, true, err
		}
		ch := p.notifyCh
		p.mu.Unlock()

		select {
		case <-ctx.Done():
			return lastSeq, nil, false, ctx.Err()
		case <-ch:
		}
	}
}

func (p *downloadPoller) loop(baseCtx context.Context, c *Client, stopCh chan struct{}) {
	poll := c.pollInterval
	if poll <= 0 {
		poll = defaultPollInterval
	}
	reqTimeout := defaultTimeout
	if poll*4 > reqTimeout {
		reqTimeout = poll * 4
	}

	for {
		p.mu.Lock()
		active := p.activeWaiters
		if active <= 0 {
			p.running = false
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()

		pollCtx, cancel := context.WithTimeout(baseCtx, reqTimeout)
		all, err := c.ListDownloads(pollCtx)
		cancel()

		p.mu.Lock()
		p.latest = all
		p.latestErr = err
		p.seq++
		close(p.notifyCh)
		p.notifyCh = make(chan struct{})
		active = p.activeWaiters
		if active <= 0 {
			p.running = false
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()

		timer := time.NewTimer(poll)
		select {
		case <-stopCh:
			timer.Stop()
			p.mu.Lock()
			if p.activeWaiters <= 0 {
				p.running = false
				p.mu.Unlock()
				return
			}
			if p.stopCh == nil {
				p.stopCh = make(chan struct{})
			}
			stopCh = p.stopCh
			p.mu.Unlock()
		case <-timer.C:
		}
	}
}
