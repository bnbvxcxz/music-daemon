package slskd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

// EnqueueFile represents EnqueueFile data.
type EnqueueFile struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
}

// Transfer represents Transfer data.
type Transfer struct {
	ID               string `json:"id"`
	Username         string `json:"username"`
	Filename         string `json:"filename"`
	State            string `json:"state"`
	Exception        string `json:"exception"`
	BytesTransferred int64  `json:"bytesTransferred"`
	Size             int64  `json:"size"`
	PlaceInQueue     int    `json:"placeInQueue"`
}

// EnqueueFailure represents EnqueueFailure data.
type EnqueueFailure struct {
	Filename string `json:"filename"`
	Message  string `json:"message"`
}

// EnqueueResult represents EnqueueResult data.
type EnqueueResult struct {
	Username   string
	TransferID string
	Transfers  []Transfer
	Failed     []EnqueueFailure
}

// EnqueueBatch implements EnqueueBatch.
func (c *Client) EnqueueBatch(ctx context.Context, username string, files []EnqueueFile) (EnqueueResult, error) {
	user := strings.TrimSpace(username)
	if user == "" || len(files) == 0 {
		return EnqueueResult{}, fmt.Errorf("username and at least one file are required")
	}
	if c.IsPeerOnCooldown(user) {
		return EnqueueResult{}, fmt.Errorf("%w: peer %s in stall cooldown", ErrTransferStalled, user)
	}

	endpoint := fmt.Sprintf("/api/v0/transfers/downloads/%s", url.PathEscape(user))
	var raw struct {
		Enqueued []Transfer       `json:"enqueued"`
		Failed   []EnqueueFailure `json:"failed"`
	}
	if err := c.doJSON(ctx, http.MethodPost, endpoint, files, &raw); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "must be connected and logged in") {
			return EnqueueResult{}, fmt.Errorf("%w: %w", ErrSoulseekLoggedOut, err)
		}
		return EnqueueResult{}, err
	}
	domain.Debugf("slskd: enqueue user=%s files=%d enqueued=%d failed=%d", user, len(files), len(raw.Enqueued), len(raw.Failed))
	if len(raw.Enqueued) == 0 && len(raw.Failed) > 0 {
		return EnqueueResult{}, fmt.Errorf("slskd enqueue failed: %s", raw.Failed[0].Message)
	}
	res := EnqueueResult{
		Username:  user,
		Transfers: raw.Enqueued,
		Failed:    raw.Failed,
	}
	if len(raw.Enqueued) > 0 {
		res.TransferID = raw.Enqueued[0].ID
	}
	return res, nil
}

// ListDownloads implements ListDownloads.
func (c *Client) ListDownloads(ctx context.Context) ([]Transfer, error) {
	var dirs []struct {
		Username    string `json:"username"`
		Directories []struct {
			Files []Transfer `json:"files"`
		} `json:"directories"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v0/transfers/downloads", nil, &dirs); err != nil {
		return nil, err
	}
	var out []Transfer
	for _, user := range dirs {
		for _, dir := range user.Directories {
			for _, f := range dir.Files {
				if strings.TrimSpace(f.Username) == "" {
					f.Username = user.Username
				}
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// DeleteTransfer implements DeleteTransfer.
func (c *Client) DeleteTransfer(ctx context.Context, username, transferID string, remove bool) error {
	user := strings.TrimSpace(username)
	id := strings.TrimSpace(transferID)
	if user == "" || id == "" {
		return nil
	}
	endpoint := fmt.Sprintf("/api/v0/transfers/downloads/%s/%s", url.PathEscape(user), url.PathEscape(id))
	if remove {
		endpoint += "?remove=true"
	}
	err := c.doJSON(ctx, http.MethodDelete, endpoint, nil, nil)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
			return nil
		}
	}
	return err
}

// WaitForTransfers polls slskd until all N enqueued transfers reach "Completed, Succeeded",
// returning ErrTransferFailed on terminal failure or ErrTransferStalled if no bytes advance.
func (c *Client) WaitForTransfers(ctx context.Context, username string, transferIDs []string) ([]Transfer, error) {
	if len(transferIDs) == 0 {
		return nil, nil
	}
	wanted := make(map[string]bool, len(transferIDs))
	for _, id := range transferIDs {
		wanted[id] = true
	}

	lastBytes := make(map[string]int64, len(transferIDs))
	lastQueue := make(map[string]int, len(transferIDs))
	started := time.Now()
	lastProgress := started
	var missingSince, tailSince time.Time
	missingGrace, maxWait, tailTimeout := computeTransferTimeouts(c.stallTimeout)
	if c.poller == nil {
		c.poller = newDownloadPoller()
	}
	c.poller.addWaiter(ctx, c)
	defer c.poller.removeWaiter()

	var lastSeq uint64
	for {
		seq, all, ok, err := c.poller.waitForTick(ctx, lastSeq)
		if !ok {
			return nil, err
		}
		lastSeq = seq
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if time.Since(lastProgress) >= c.stallTimeout {
				return nil, fmt.Errorf("%w: slskd unreachable: %w", ErrTransientOutage, err)
			}
			domain.Debugf("slskd: transient ListDownloads error during transfer poll (retrying): %v", err)
			continue
		}

		matched, succeeded, pendingTailIDs, activeDownloading, evalErr := evalTransferSnapshot(username, wanted, all, lastBytes, lastQueue, &lastProgress)
		if evalErr != nil {
			return matched, evalErr
		}
		if succeeded == len(transferIDs) && len(matched) == len(transferIDs) {
			domain.Debugf("slskd: transfers complete user=%s count=%d", username, len(matched))
			return matched, nil
		}
		tailActive := len(pendingTailIDs) > 0 && activeDownloading == 0 && (succeeded > 0 || len(transferIDs) > 1)
		if advanceSinceTimer(&tailSince, tailActive, tailTimeout) {
			c.cancelPendingTailTransfers(ctx, username, pendingTailIDs)
			return matched, fmt.Errorf("%w: queued/untouched tail timed out after %s for peer %s", ErrTransferStalled, tailTimeout, username)
		}
		if advanceSinceTimer(&missingSince, len(matched) < len(transferIDs), missingGrace) {
			return matched, fmt.Errorf("%w: transfer disappeared from slskd queue for peer %s", ErrTransferFailed, username)
		}
		if time.Since(lastProgress) >= c.stallTimeout {
			c.markPeerStalled(username)
			return matched, fmt.Errorf("%w after %s for peer %s", ErrTransferStalled, c.stallTimeout, username)
		}
		if time.Since(started) >= maxWait {
			c.markPeerStalled(username)
			return matched, fmt.Errorf("%w: exceeded max transfer time %s for peer %s", ErrTransferStalled, maxWait, username)
		}
	}
}

func computeTransferTimeouts(stallTimeout time.Duration) (missingGrace, maxWait, tailTimeout time.Duration) {
	missingGrace = min(stallTimeout, 30*time.Second)
	if missingGrace <= 0 {
		missingGrace = 30 * time.Second
	}
	maxWait = max(stallTimeout*6, 30*time.Minute)
	tailTimeout = min(maxWait, 10*time.Minute)
	if stallTimeout > 0 && stallTimeout < time.Minute {
		maxWait = stallTimeout * 10
		tailTimeout = stallTimeout * 4
	}
	return missingGrace, maxWait, tailTimeout
}

func advanceSinceTimer(since *time.Time, active bool, limit time.Duration) bool {
	if !active {
		*since = time.Time{}
		return false
	}
	if since.IsZero() {
		*since = time.Now()
		return false
	}
	return time.Since(*since) >= limit
}

func (c *Client) cancelPendingTailTransfers(ctx context.Context, username string, pendingTailIDs []string) {
	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	for _, tid := range pendingTailIDs {
		_ = c.DeleteTransfer(cancelCtx, username, tid, false)
	}
	cancel()
	c.markPeerStalled(username)
}

func evalTransferSnapshot(username string, wanted map[string]bool, all []Transfer, lastBytes map[string]int64, lastQueue map[string]int, lastProgress *time.Time) ([]Transfer, int, []string, int, error) {
	matched := make([]Transfer, 0, len(wanted))
	succeeded := 0
	var pendingTailIDs []string
	activeDownloading := 0
	for _, tr := range all {
		if !wanted[tr.ID] {
			continue
		}
		if username != "" && !strings.EqualFold(tr.Username, username) {
			continue
		}
		matched = append(matched, tr)
		if prev, ok := lastBytes[tr.ID]; !ok || tr.BytesTransferred > prev {
			lastBytes[tr.ID] = tr.BytesTransferred
			*lastProgress = time.Now()
		}
		if tr.PlaceInQueue > 0 {
			if prevQ, ok := lastQueue[tr.ID]; !ok || tr.PlaceInQueue < prevQ {
				lastQueue[tr.ID] = tr.PlaceInQueue
				*lastProgress = time.Now()
			}
		}
		if IsPeerRejection(tr.State, tr.Exception) {
			return matched, succeeded, pendingTailIDs, activeDownloading, fmt.Errorf("%w: %s (%s)", ErrPeerRejected, tr.Filename, tr.State)
		}
		if IsTransferFailed(tr.State) {
			return matched, succeeded, pendingTailIDs, activeDownloading, fmt.Errorf("%w: %s (%s)", ErrTransferFailed, tr.Filename, tr.State)
		}
		if IsTransferSucceeded(tr.State) {
			succeeded++
			continue
		}
		if tr.BytesTransferred == 0 || strings.Contains(strings.ToLower(tr.State), "queued") {
			pendingTailIDs = append(pendingTailIDs, tr.ID)
		} else {
			activeDownloading++
		}
	}
	return matched, succeeded, pendingTailIDs, activeDownloading, nil
}

// IsTransferSucceeded performs IsTransferSucceeded.
func IsTransferSucceeded(state string) bool {
	lower := strings.ToLower(state)
	return strings.Contains(lower, "completed") && strings.Contains(lower, "succeeded")
}

// IsTransferFailed performs IsTransferFailed.
func IsTransferFailed(state string) bool {
	lower := strings.ToLower(state)
	for _, bad := range []string{"cancelled", "timedout", "errored", "rejected", "aborted"} {
		if strings.Contains(lower, bad) {
			return true
		}
	}
	return false
}

// TranslateDownloadPath maps a Soulseek remote path or slskd container path
// into the local host filesystem path under localDownloadRoot.
func TranslateDownloadPath(slskdDownloadRoot, localDownloadRoot, remotePath string) (string, error) {
	cleanLocal := filepath.Clean(strings.TrimSpace(localDownloadRoot))
	if cleanLocal == "" || cleanLocal == "." {
		return "", fmt.Errorf("local download root is required")
	}

	normRemote := strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/")
	if normRemote == "" {
		return "", fmt.Errorf("remote path is empty")
	}

	// Strip Soulseek share prefix (e.g. "@@peername/...") if present.
	if strings.HasPrefix(normRemote, "@@") {
		if idx := strings.IndexByte(normRemote, '/'); idx >= 0 {
			normRemote = normRemote[idx+1:]
		}
	}

	normSlskdRoot := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(slskdDownloadRoot), "\\", "/"), "/")
	rel := normRemote
	if normSlskdRoot != "" && strings.HasPrefix(normRemote, normSlskdRoot+"/") {
		rel = strings.TrimPrefix(normRemote, normSlskdRoot+"/")
	} else {
		rel = strings.TrimLeft(rel, "/")
	}

	parts := strings.Split(path.Clean("/"+rel), "/")
	var safe []string
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		safe = append(safe, p)
	}
	if len(safe) == 0 {
		return "", fmt.Errorf("remote path %q resolved to empty relative path", remotePath)
	}

	fullSubpath := filepath.Clean(filepath.Join(append([]string{cleanLocal}, safe...)...))
	if found := probeExistingDownloadPath(cleanLocal, safe, fullSubpath); found != "" {
		domain.Debugf("slskd: TranslatePath matched %q -> %q", remotePath, found)
		return found, nil
	}

	domain.Debugf("slskd: TranslatePath no disk match for %q; fallback %q", remotePath, fullSubpath)
	return fullSubpath, nil
}

type downloadWalkCacheEntry struct {
	builtAt time.Time
	index   map[[2]string]string
}

var downloadWalkCache struct {
	mu    sync.Mutex
	roots map[string]downloadWalkCacheEntry
}

func lookupCachedDownloadPath(cleanLocal, leaf, file string) string {
	const cacheTTL = 60 * time.Second
	key := [2]string{leaf, file}
	now := time.Now()

	downloadWalkCache.mu.Lock()
	entry, ok := downloadWalkCache.roots[cleanLocal]
	if ok && now.Sub(entry.builtAt) < cacheTTL {
		p := entry.index[key]
		if p == "" {
			downloadWalkCache.mu.Unlock()
			return ""
		}
		downloadWalkCache.mu.Unlock()
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
		// Stale cache hit: invalidate if older than 2s and fall through to rescan.
		if now.Sub(entry.builtAt) < 2*time.Second {
			return ""
		}
		downloadWalkCache.mu.Lock()
		if cur, still := downloadWalkCache.roots[cleanLocal]; still && cur.builtAt.Equal(entry.builtAt) {
			delete(downloadWalkCache.roots, cleanLocal)
		}
		downloadWalkCache.mu.Unlock()
	} else {
		downloadWalkCache.mu.Unlock()
	}

	idx := make(map[[2]string]string)
	_ = filepath.WalkDir(cleanLocal, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fs.SkipDir
		}
		if d == nil || d.IsDir() {
			return nil
		}
		k := [2]string{filepath.Base(filepath.Dir(p)), d.Name()}
		if _, exists := idx[k]; !exists {
			idx[k] = filepath.Clean(p)
		}
		return nil
	})

	downloadWalkCache.mu.Lock()
	if downloadWalkCache.roots == nil {
		downloadWalkCache.roots = make(map[string]downloadWalkCacheEntry)
	}
	if len(downloadWalkCache.roots) > 16 {
		downloadWalkCache.roots = make(map[string]downloadWalkCacheEntry)
	}
	downloadWalkCache.roots[cleanLocal] = downloadWalkCacheEntry{builtAt: now, index: idx}
	downloadWalkCache.mu.Unlock()

	return idx[key]
}

func probeExistingDownloadPath(cleanLocal string, safe []string, fullSubpath string) string {
	var probes []string
	if len(safe) >= 2 {
		probes = append(probes, filepath.Clean(filepath.Join(cleanLocal, safe[len(safe)-2], safe[len(safe)-1])))
	}
	probes = append(probes, fullSubpath)
	if len(safe) >= 1 {
		probes = append(probes, filepath.Clean(filepath.Join(cleanLocal, safe[len(safe)-1])))
	}

	seen := make(map[string]bool, len(probes))
	for _, cand := range probes {
		if seen[cand] {
			continue
		}
		seen[cand] = true
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}

	if len(safe) < 2 {
		return ""
	}
	return lookupCachedDownloadPath(cleanLocal, safe[len(safe)-2], safe[len(safe)-1])
}

// TranslatePath implements TranslatePath.
func (c *Client) TranslatePath(remotePath string) (string, error) {
	return TranslateDownloadPath(c.downloadRoot, c.localDownloadRoot, remotePath)
}

const (
	maxActivePerPeer  = 2
	peerStallCooldown = 5 * time.Minute
)

// IsPeerOnCooldown reports whether username is temporarily cooled down after a stalled transfer.
func (c *Client) IsPeerOnCooldown(username string) bool {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return false
	}
	now := c.nowTime()
	c.peerMu.Lock()
	defer c.peerMu.Unlock()
	if len(c.peerCooldown) > 256 {
		c.pruneExpiredPeerCooldownLocked(now)
	}
	until, ok := c.peerCooldown[key]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(c.peerCooldown, key)
		return false
	}
	return true
}

func (c *Client) markPeerStalled(username string) {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return
	}
	now := c.nowTime()
	c.peerMu.Lock()
	if c.peerCooldown == nil {
		c.peerCooldown = make(map[string]time.Time)
	}
	if len(c.peerCooldown) > 256 {
		c.pruneExpiredPeerCooldownLocked(now)
	}
	c.peerCooldown[key] = now.Add(peerStallCooldown)
	c.peerMu.Unlock()
}

func (c *Client) pruneExpiredPeerCooldownLocked(now time.Time) {
	for k, until := range c.peerCooldown {
		if !now.Before(until) {
			delete(c.peerCooldown, k)
		}
	}
}

// AcquirePeer limits concurrent active transfers per peer (max 2) and rejects cooled-down peers.
func (c *Client) AcquirePeer(ctx context.Context, username string) (func(), error) {
	key := strings.ToLower(strings.TrimSpace(username))
	if key == "" {
		return func() {}, nil
	}
	for {
		if c.IsPeerOnCooldown(key) {
			return nil, fmt.Errorf("%w: peer %s in stall cooldown", ErrTransferStalled, username)
		}
		c.peerMu.Lock()
		if c.peerActive == nil {
			c.peerActive = make(map[string]int)
		}
		if c.peerActive[key] < maxActivePerPeer {
			c.peerActive[key]++
			c.peerMu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					c.peerMu.Lock()
					if c.peerActive[key] > 1 {
						c.peerActive[key]--
					} else {
						delete(c.peerActive, key)
					}
					c.peerMu.Unlock()
				})
			}, nil
		}
		c.peerMu.Unlock()
		t := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// RotatePeers returns peers rotated by the client's round-robin cursor, placing cooled-down peers last.
func (c *Client) RotatePeers(peers []string) []string {
	if len(peers) <= 1 {
		return peers
	}
	c.peerMu.Lock()
	start := c.peerRRIdx % len(peers)
	c.peerRRIdx++
	c.peerMu.Unlock()

	var healthy, cooled []string
	for i := 0; i < len(peers); i++ {
		p := peers[(start+i)%len(peers)]
		if c.IsPeerOnCooldown(p) {
			cooled = append(cooled, p)
		} else {
			healthy = append(healthy, p)
		}
	}
	return append(healthy, cooled...)
}
