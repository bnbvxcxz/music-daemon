package app

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

const (
	uploadAcoustIDMinDurationMS = 30000
	uploadAcoustIDMaxSample     = 6
	uploadAcoustIDSpacing       = 350 * time.Millisecond
	uploadFPCalcTrackTimeout    = 30 * time.Second
	uploadMatchDeferBase        = 45 * time.Second
	uploadMatchDeferMax         = 2 * time.Minute
	uploadRetryAfterMax         = 15 * time.Second
)

// UploadAcoustIDCandidate stores a persisted AcoustID release match hit for resumable matching.
type UploadAcoustIDCandidate struct {
	RelPath       string  `json:"relpath"`
	RecordingMBID string  `json:"recording_mbid"`
	ReleaseMBID   string  `json:"release_mbid"`
	Score         float64 `json:"score"`
}

// DetectSharedEmbeddedReleaseMBID returns (mbid, true) when strictly more than 75%
// of tracks share the same valid embedded release MBID.
func DetectSharedEmbeddedReleaseMBID(tracks []UploadTrackPreview) (string, bool) {
	if len(tracks) == 0 {
		return "", false
	}
	counts := make(map[string]int)
	for _, tr := range tracks {
		if id := domain.NormalizeMBID(tr.ReleaseMBID); domain.IsValidMBID(id) {
			counts[id]++
		}
	}
	var bestID string
	bestCount := 0
	for id, c := range counts {
		if c > bestCount {
			bestID = id
			bestCount = c
		}
	}
	if bestID != "" && bestCount*4 > len(tracks)*3 {
		return bestID, true
	}
	return "", false
}

// SelectStratifiedAcoustIDSample picks up to 3 tracks for a single-disc upload or
// up to 2 tracks per disc (capped at 6 total) for a multi-disc upload, skipping
// short skits/intros under 30s.
func SelectStratifiedAcoustIDSample(tracks []UploadTrackPreview) []UploadTrackPreview {
	if len(tracks) == 0 {
		return nil
	}
	byDisc := make(map[int][]UploadTrackPreview)
	for _, tr := range tracks {
		if tr.DurationMS > 0 && tr.DurationMS < uploadAcoustIDMinDurationMS {
			continue
		}
		d := max(1, tr.Disc)
		byDisc[d] = append(byDisc[d], tr)
	}
	if len(byDisc) == 0 {
		return nil
	}
	discs := make([]int, 0, len(byDisc))
	for d := range byDisc {
		discs = append(discs, d)
		sort.Slice(byDisc[d], func(i, j int) bool {
			if byDisc[d][i].Track != byDisc[d][j].Track {
				return byDisc[d][i].Track < byDisc[d][j].Track
			}
			return byDisc[d][i].RelPath < byDisc[d][j].RelPath
		})
	}
	sort.Ints(discs)

	var out []UploadTrackPreview
	if len(discs) == 1 {
		list := byDisc[discs[0]]
		if len(list) <= 3 {
			return list
		}
		return []UploadTrackPreview{list[0], list[len(list)/2], list[len(list)-1]}
	}
	for _, d := range discs {
		if len(out) >= uploadAcoustIDMaxSample {
			break
		}
		list := byDisc[d]
		take := min(2, len(list))
		for i := range take {
			if len(out) >= uploadAcoustIDMaxSample {
				break
			}
			idx := 0
			if i == 1 && len(list) > 1 {
				idx = len(list) - 1
			}
			out = append(out, list[idx])
		}
	}
	return out
}

func pickWinningReleaseFromHits(hits []UploadAcoustIDCandidate) (string, bool) {
	if len(hits) == 0 {
		return "", false
	}
	agree := make(map[string]int)
	for _, h := range hits {
		id := domain.NormalizeMBID(h.ReleaseMBID)
		if !domain.IsValidMBID(id) {
			continue
		}
		if h.Score >= 0.92 {
			return id, true
		}
		if h.Score >= 0.85 {
			agree[id]++
			if agree[id] >= 2 {
				return id, true
			}
		}
	}
	return "", false
}

func isActiveUpload503Err(err error) (bool, time.Duration) {
	if err == nil {
		return false, 0
	}
	if errors.Is(err, mb.ErrUpstreamPaused) {
		return true, 0
	}
	var apiErr *mb.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusServiceUnavailable {
		ra := min(apiErr.RetryAfter, uploadRetryAfterMax)
		return true, ra
	}
	var se *httpclient.HTTPStatusError
	if errors.As(err, &se) && se.StatusCode == http.StatusServiceUnavailable {
		return true, 0
	}
	return false, 0
}

func uploadQuickRetryDelay(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return min(retryAfter, uploadRetryAfterMax)
	}
	base := 2 * time.Second
	if attempt >= 1 {
		base = 5 * time.Second
	}
	jitter := time.Duration(rand.Int64N(int64(base/4) + 1))
	return min(base+jitter, uploadRetryAfterMax)
}

func (b *StoreBackend) cachedGetRelease(ctx context.Context, relMBID string) (domain.Release, error) {
	norm := domain.NormalizeMBID(relMBID)
	if !domain.IsValidMBID(norm) {
		return domain.Release{}, errors.New("invalid release mbid")
	}
	b.cat.mu.RLock()
	cached, okMem := b.cat.relCache[norm]
	b.cat.mu.RUnlock()
	if okMem && domain.IsValidMBID(cached.Release.MBID) {
		return cached.Release, nil
	}
	if b.st != nil && b.st.HasDB() {
		var meta cachedReleaseMeta
		if found, _ := store.GetEntityCacheJSON(ctx, b.st, store.EntityCacheKindRelease, norm, releaseEntityCacheTTL, &meta); found && domain.IsValidMBID(meta.Release.MBID) {
			return meta.Release, nil
		}
	}
	b.mu.RLock()
	fetcher := b.catalog
	b.mu.RUnlock()
	if fetcher == nil {
		return domain.Release{}, errors.New("catalog fetcher not configured")
	}
	rel, err := fetcher.GetRelease(ctx, norm)
	if err != nil {
		return domain.Release{}, err
	}
	b.cat.mu.Lock()
	if b.cat.relCache == nil {
		b.cat.relCache = make(map[string]cachedReleaseMeta)
	}
	b.cat.relCache[norm] = cachedReleaseMeta{Release: rel, CheckedAt: time.Now().UTC()}
	b.cat.mu.Unlock()
	return rel, nil
}

func (b *StoreBackend) fetchReleaseWithActive503Policy(ctx context.Context, relMBID string, retrySleep func(context.Context, time.Duration) error) (domain.Release, bool, time.Duration, error) {
	if retrySleep == nil {
		retrySleep = func(c context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-c.Done():
				return c.Err()
			case <-t.C:
				return nil
			}
		}
	}
	var lastErr error
	for attempt := range 3 {
		rel, err := b.cachedGetRelease(ctx, relMBID)
		if err == nil {
			return rel, false, 0, nil
		}
		is503, ra := isActiveUpload503Err(err)
		if !is503 {
			return domain.Release{}, false, 0, err
		}
		lastErr = err
		if attempt < 2 {
			delay := uploadQuickRetryDelay(attempt, ra)
			if sErr := retrySleep(ctx, delay); sErr != nil {
				return domain.Release{}, true, uploadMatchDeferBase, sErr
			}
		}
	}
	deferDelay := min(uploadMatchDeferBase, uploadMatchDeferMax)
	return domain.Release{}, true, deferDelay, lastErr
}

// RunUploadMatchJob executes a durable upload_match job with explicit MBID shortcut,
// stratified AcoustID sampling, persisted partial progress, and active-upload 503 deferral.
func (b *StoreBackend) RunUploadMatchJob(ctx context.Context, sessionID, groupKey string) error {
	if b.st == nil || !b.st.HasDB() {
		return nil
	}
	grp, ok, err := b.st.Uploads().GetAlbumGroup(ctx, sessionID, groupKey)
	if err != nil || !ok {
		return err
	}
	trackRows, err := b.st.Uploads().ListSessionTracksByGroup(ctx, sessionID, groupKey)
	if err != nil || len(trackRows) == 0 {
		return err
	}
	tracks := make([]UploadTrackPreview, 0, len(trackRows))
	for _, tr := range trackRows {
		tracks = append(tracks, UploadTrackPreview{
			RelPath:          tr.RelPath,
			FullPath:         tr.SrcPath,
			Title:            tr.Title,
			Artist:           tr.Artist,
			Album:            tr.Album,
			AlbumArtist:      tr.AlbumArtist,
			Disc:             tr.DiscNumber,
			Track:            tr.TrackNumber,
			DurationMS:       tr.DurationMS,
			ReleaseMBID:      tr.ReleaseMBID,
			RecordingMBID:    tr.RecordingMBID,
			ReleaseGroupMBID: tr.ReleaseGroupMBID,
			ReleaseTrackMBID: tr.ReleaseTrackMBID,
			FPCalcDone:       tr.FPCalcDone,
			AcoustIDDone:     tr.AcoustIDDone,
			MatchDone:        tr.MatchDone,
			AcoustIDScore:    tr.AcoustIDScore,
		})
	}

	stepFlags := make(map[string]bool)
	if len(grp.MatchStepFlags) > 0 {
		_ = json.Unmarshal(grp.MatchStepFlags, &stepFlags)
	}
	var hits []UploadAcoustIDCandidate
	if len(grp.AcoustIDHitsJSON) > 0 {
		_ = json.Unmarshal(grp.AcoustIDHitsJSON, &hits)
	}

	// 1. Explicit MBID or >75% shared embedded release_mbid shortcut.
	targetReleaseMBID := domain.NormalizeMBID(grp.ReleaseMBID)
	if !domain.IsValidMBID(targetReleaseMBID) {
		if shared, okShared := DetectSharedEmbeddedReleaseMBID(tracks); okShared {
			targetReleaseMBID = shared
			stepFlags["shared_mbid"] = true
		}
	}

	// 2. If not already resolved (and AcoustID not already completed), run stratified sampling.
	if !domain.IsValidMBID(targetReleaseMBID) {
		if win, okWin := pickWinningReleaseFromHits(hits); okWin {
			targetReleaseMBID = win
			stepFlags["acoustid_done"] = true
		} else if !stepFlags["acoustid_done"] {
			sample := SelectStratifiedAcoustIDSample(tracks)
			newHits := b.runStratifiedAcoustID(ctx, sessionID, sample)
			hits = append(hits, newHits...)
			stepFlags["acoustid_done"] = true
			flagsJSON, _ := json.Marshal(stepFlags)
			hitsJSON, _ := json.Marshal(hits)
			if win, okWin := pickWinningReleaseFromHits(hits); okWin {
				targetReleaseMBID = win
			}
			_ = b.st.Uploads().UpdateAlbumGroupMatchState(ctx, sessionID, groupKey, "acoustid_done", "", false, true, nil, flagsJSON, hitsJSON, targetReleaseMBID)
		}
	}

	if !domain.IsValidMBID(targetReleaseMBID) {
		flagsJSON, _ := json.Marshal(stepFlags)
		hitsJSON, _ := json.Marshal(hits)
		_ = b.st.Uploads().UpdateAlbumGroupMatchState(ctx, sessionID, groupKey, "unmatched", "No confident MusicBrainz match found", true, true, nil, flagsJSON, hitsJSON, "")
		return nil
	}

	// 3. Hydrate all tracks locally via 1 cachedGetRelease call with active-upload 503 policy.
	rel, deferred, deferDelay, relErr := b.fetchReleaseWithActive503Policy(ctx, targetReleaseMBID, nil)
	flagsJSON, _ := json.Marshal(stepFlags)
	hitsJSON, _ := json.Marshal(hits)
	if relErr != nil {
		if deferred {
			retryAt := time.Now().UTC().Add(deferDelay)
			_ = b.st.Uploads().UpdateAlbumGroupMatchState(ctx, sessionID, groupKey, "match_deferred", relErr.Error(), true, true, &retryAt, flagsJSON, hitsJSON, targetReleaseMBID)
			return nil
		}
		_ = b.st.Uploads().UpdateAlbumGroupMatchState(ctx, sessionID, groupKey, "match_failed", relErr.Error(), true, true, nil, flagsJSON, hitsJSON, targetReleaseMBID)
		return relErr
	}

	stepFlags["release_hydrated"] = true
	flagsJSON, _ = json.Marshal(stepFlags)
	_ = b.st.Uploads().UpdateAlbumGroupMatchState(ctx, sessionID, groupKey, "matched", "", false, false, nil, flagsJSON, hitsJSON, domain.NormalizeMBID(rel.MBID))
	for _, tr := range tracks {
		_ = b.st.Uploads().UpdateTrackMatchState(ctx, sessionID, tr.RelPath, "", false, false, true, tr.AcoustIDScore, tr.RecordingMBID, domain.NormalizeMBID(rel.MBID), domain.NormalizeMBID(rel.ReleaseGroupMBID), tr.ReleaseTrackMBID)
	}
	return nil
}

func (b *StoreBackend) runStratifiedAcoustID(ctx context.Context, sessionID string, sample []UploadTrackPreview) []UploadAcoustIDCandidate {
	if len(sample) == 0 {
		return nil
	}
	type fpRes struct {
		tr    UploadTrackPreview
		hits  []UploadAcoustIDCandidate
		valid bool
	}
	results := make([]fpRes, len(sample))
	var wg sync.WaitGroup
	var rateMu sync.Mutex
	var lastCall time.Time

	for i, tr := range sample {
		if tr.FullPath == "" {
			continue
		}
		wg.Add(1)
		go func(idx int, item UploadTrackPreview) {
			defer wg.Done()
			tCtx, cancel := context.WithTimeout(ctx, uploadFPCalcTrackTimeout)
			defer cancel()

			rateMu.Lock()
			if wait := uploadAcoustIDSpacing - time.Since(lastCall); wait > 0 {
				time.Sleep(wait)
			}
			lastCall = time.Now()
			rateMu.Unlock()

			matches, err := b.LookupAcoustIDFile(tCtx, item.FullPath)
			if err != nil || len(matches) == 0 {
				return
			}
			best := matches[0]
			cand := UploadAcoustIDCandidate{
				RelPath:       item.RelPath,
				RecordingMBID: domain.NormalizeMBID(best.RecordingMBID),
				ReleaseMBID:   domain.NormalizeMBID(best.ReleaseMBID),
				Score:         best.Score,
			}
			results[idx] = fpRes{tr: item, hits: []UploadAcoustIDCandidate{cand}, valid: true}
			if b.st != nil && b.st.HasDB() {
				_ = b.st.Uploads().UpdateTrackMatchState(ctx, sessionID, item.RelPath, "", true, true, false, best.Score, cand.RecordingMBID, cand.ReleaseMBID, "", "")
			}
		}(i, tr)
	}
	wg.Wait()

	var out []UploadAcoustIDCandidate
	for _, r := range results {
		if !r.valid {
			continue
		}
		out = append(out, r.hits...)
		if _, ok := pickWinningReleaseFromHits(out); ok {
			return out
		}
	}
	return out
}
