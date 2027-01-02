package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func buildTrackTagPatch(upd TrackTagUpdate) tagger.TagPatch {
	patch := tagger.TagPatch{}
	if upd.TrackNumber > 0 {
		patch.TrackNumber = &upd.TrackNumber
	}
	if upd.DiscNumber > 0 {
		patch.DiscNumber = &upd.DiscNumber
	}
	if upd.Title != "" {
		patch.Title = &upd.Title
	}
	if upd.ArtistCredit != "" {
		patch.Artist = &upd.ArtistCredit
	}
	empty := ""
	if upd.ClearISRC {
		patch.ISRC = &empty
	} else if upd.ISRC != "" {
		patch.ISRC = &upd.ISRC
	}
	if upd.ClearLyrics {
		patch.Lyrics = &empty
	} else if upd.Lyrics != "" && upd.LyricsMode != "sidecar" && upd.LyricsMode != "both" {
		patch.Lyrics = &upd.Lyrics
	}
	if domain.IsValidMBID(upd.ReleaseTrackMBID) {
		patch.ReleaseTrackMBID = &upd.ReleaseTrackMBID
	}
	if upd.ClearRecordingMBID {
		patch.RecordingMBID = &empty
	} else if domain.IsValidMBID(upd.RecordingMBID) {
		patch.RecordingMBID = &upd.RecordingMBID
	}
	if upd.ClearReleaseMBID {
		patch.ReleaseMBID = &empty
	} else if domain.IsValidMBID(upd.ReleaseMBID) {
		patch.ReleaseMBID = &upd.ReleaseMBID
	}
	return patch
}

// UpdateTrackTags implements UpdateTrackTags.
func (b *StoreBackend) UpdateTrackTags(ctx context.Context, trackID int64, upd TrackTagUpdate) error {
	path, err := b.trackPathByID(ctx, trackID)
	if err != nil {
		return err
	}
	patch := buildTrackTagPatch(upd)

	if b.tagBackend == nil {
		return fmt.Errorf("tagger backend is nil")
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	prev, _ := b.tagBackend.ReadTags(ctx, path)
	diff, err := tgr.ApplyTags(ctx, path, patch, tagger.ApplyOptions{})
	if err != nil {
		return err
	}
	if domain.IsValidMBID(upd.ReleaseMBID) {
		b.ensureReleaseRow(ctx, upd.ReleaseMBID, "", upd.AlbumTitle, upd.ArtistCredit)
	}
	if err := b.st.InTx(ctx, "update_track_tags tx", func(txSt *store.Store) error {
		if !diff.IsEmpty() {
			b.recordTagAudit(ctx, txSt, "tag_write", path, "track tag update", prev)
		}
		if txSt != nil && txSt.HasDB() {
			if err := txSt.Tracks().UpdateTrackPartialTags(ctx, trackID, upd.Title, upd.ArtistCredit, upd.RecordingMBID, upd.TrackNumber, upd.DiscNumber); err != nil {
				return err
			}
			if domain.IsValidMBID(upd.ReleaseMBID) || domain.IsValidMBID(upd.RecordingMBID) {
				if err := txSt.Tracks().MatchTrackMBIDs(ctx, trackID, upd.RecordingMBID, upd.ReleaseMBID); err != nil {
					return err
				}
			}
			return txSt.Tracks().RefreshLibrarySummaries(ctx)
		}
		return nil
	}); err != nil {
		return err
	}
	if upd.Lyrics != "" && (upd.LyricsMode == "sidecar" || upd.LyricsMode == "both") {
		if lErr := b.SaveTrackLyrics(ctx, trackID, upd.Lyrics, upd.LyricsMode); lErr != nil {
			log.Printf("WARN UpdateTrackTags partial commit (lyrics save failed for track=%d): %v", trackID, lErr)
			return fmt.Errorf("tags saved to file and database, but lyrics save failed: %w", lErr)
		}
	}
	b.triggerSubsonicScan(ctx)
	return nil
}

// MatchTrack implements MatchTrack.
func (b *StoreBackend) MatchTrack(ctx context.Context, trackID int64, recordingMBID, releaseMBID, releaseTrackMBID string) error {
	path, err := b.trackPathByID(ctx, trackID)
	if err != nil {
		return err
	}
	ro, err := b.guard.IsReadOnlyPath(path)
	if err != nil {
		return err
	}
	if !ro && b.tagBackend != nil {
		patch := tagger.TagPatch{RecordingMBID: &recordingMBID}
		if domain.IsValidMBID(releaseMBID) {
			patch.ReleaseMBID = &releaseMBID
		}
		if domain.IsValidMBID(releaseTrackMBID) {
			patch.ReleaseTrackMBID = &releaseTrackMBID
		}
		tgr := tagger.New(b.guard, b.tagBackend)
		if _, err := tgr.ApplyTags(ctx, path, patch, tagger.ApplyOptions{}); err != nil {
			return err
		}
	}
	if b.st != nil && b.st.HasDB() {
		if domain.IsValidMBID(releaseMBID) {
			b.ensureReleaseRow(ctx, releaseMBID, "", "", "")
		}
		err = b.st.Tracks().MatchTrackMBIDs(ctx, trackID, recordingMBID, releaseMBID)
		if err == nil {
			b.triggerSubsonicScan(ctx)
		}
		return err
	}
	b.triggerSubsonicScan(ctx)
	return nil
}

const matchSearchLimit = 25

var (
	mbFieldQuotedRe       = regexp.MustCompile(`(?i)\b(artist|release|releasegroup|recording):"([^"]+)"`)
	mbEditionSuffixRe     = regexp.MustCompile(`(?i)\s*[\[(][^\])]*\b(?:deluxe|expanded|special|limited|collector'?s?|anniversary|super\s+deluxe|japanese|international|bonus\s+tracks?|reissue|edition|version|flac|mp3|aac|m4a|ogg|opus|wav|alac|web|cd|vinyl|lp|ep|24-?bit|16-?bit|hi-?res|remaster(?:ed)?)\b[^\])]*[\])]`)
	mbTrailingDashSpaceRe = regexp.MustCompile(`\s*[-–—]\s*$`)
)

func stripMatchEditionSuffixes(s string) string {
	cleaned := matcher.CoreTitle(s)
	cleaned = mbEditionSuffixRe.ReplaceAllString(cleaned, "")
	cleaned = mbTrailingDashSpaceRe.ReplaceAllString(cleaned, "")
	return strings.TrimSpace(cleaned)
}

func extractMBQueryFields(q string) (artist, title string) {
	for _, m := range mbFieldQuotedRe.FindAllStringSubmatch(q, -1) {
		field := strings.ToLower(m[1])
		val := strings.TrimSpace(m[2])
		switch field {
		case "artist":
			if artist == "" {
				artist = val
			}
		case "release", "releasegroup", "recording":
			if title == "" {
				title = val
			}
		}
	}
	return artist, title
}

func relaxMBFieldedQuery(q string) string {
	cleaned := stripMatchEditionSuffixes(q)
	var parts []string
	if m := mbFieldQuotedRe.FindAllStringSubmatch(q, -1); len(m) > 0 {
		for _, sub := range m {
			val := domain.FoldSearchText(stripMatchEditionSuffixes(sub[2]))
			if val != "" {
				parts = append(parts, val)
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	for _, tok := range strings.Fields(strings.ReplaceAll(cleaned, `"`, "")) {
		if strings.EqualFold(tok, "AND") || strings.EqualFold(tok, "OR") {
			continue
		}
		if idx := strings.IndexByte(tok, ':'); idx >= 0 {
			tok = tok[idx+1:]
		}
		if tok = domain.FoldSearchText(tok); tok != "" {
			parts = append(parts, tok)
		}
	}
	return strings.Join(parts, " ")
}

func scoreFieldMatch(query, candidate string, exactBonus, containsBonus, maxTokenBonus int) int {
	fq := domain.FoldSearchText(stripMatchEditionSuffixes(query))
	fc := domain.FoldSearchText(stripMatchEditionSuffixes(candidate))
	if fq == "" || fc == "" {
		return 0
	}
	if fq == fc {
		return exactBonus
	}
	if strings.Contains(fc, fq) || strings.Contains(fq, fc) {
		return containsBonus
	}
	qToks := strings.Fields(fq)
	cSet := make(map[string]bool)
	for _, t := range strings.Fields(fc) {
		cSet[t] = true
	}
	if len(qToks) == 0 || len(cSet) == 0 {
		return 0
	}
	common := 0
	for _, t := range qToks {
		if cSet[t] {
			common++
		}
	}
	if common == 0 {
		return 0
	}
	return (common * maxTokenBonus) / len(qToks)
}

func rankMatchReleases(query string, rels []domain.Release) []domain.Release {
	if len(rels) <= 1 {
		return rels
	}
	artistQ, titleQ := extractMBQueryFields(query)
	foldedFull := domain.FoldSearchText(stripMatchEditionSuffixes(query))
	out := make([]domain.Release, len(rels))
	copy(out, rels)

	scoreOf := func(r domain.Release) int {
		sc := 0
		if titleQ != "" || artistQ != "" {
			sc += scoreFieldMatch(titleQ, r.Title, 100, 40, 30)
			sc += scoreFieldMatch(artistQ, r.ArtistCredit, 80, 30, 25)
		} else {
			sc += scoreFieldMatch(foldedFull, r.Title, 100, 40, 30)
			sc += scoreFieldMatch(foldedFull, r.ArtistCredit+" "+r.Title, 80, 35, 25)
		}
		status := strings.ToLower(strings.TrimSpace(r.Status))
		switch status {
		case "official":
			sc += 20
		case "bootleg":
			sc -= 30
		case "promotion":
			sc -= 10
		}
		return sc
	}

	sort.SliceStable(out, func(i, j int) bool {
		return scoreOf(out[i]) > scoreOf(out[j])
	})
	return out
}

func rankMatchRecordings(query string, recs []mb.RecordingSearchHit) []mb.RecordingSearchHit {
	if len(recs) <= 1 {
		return recs
	}
	artistQ, titleQ := extractMBQueryFields(query)
	foldedFull := domain.FoldSearchText(stripMatchEditionSuffixes(query))
	out := make([]mb.RecordingSearchHit, len(recs))
	copy(out, recs)

	scoreOf := func(r mb.RecordingSearchHit) int {
		sc := 0
		if titleQ != "" || artistQ != "" {
			sc += scoreFieldMatch(titleQ, r.Title, 100, 40, 30)
			sc += scoreFieldMatch(artistQ, r.ArtistName, 80, 30, 25)
		} else {
			sc += scoreFieldMatch(foldedFull, r.Title, 100, 40, 30)
			sc += scoreFieldMatch(foldedFull, r.ArtistName+" "+r.Title, 80, 35, 25)
		}
		return sc
	}

	sort.SliceStable(out, func(i, j int) bool {
		return scoreOf(out[i]) > scoreOf(out[j])
	})
	return out
}

func shouldFailFastMatchErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, mb.ErrUpstreamPaused) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var se *httpclient.HTTPStatusError
	if errors.As(err, &se) && (se.StatusCode == http.StatusServiceUnavailable || se.IsForbidden() || se.IsRateLimited()) {
		return true
	}
	var mbErr *mb.APIError
	return errors.As(err, &mbErr) && (mbErr.StatusCode == http.StatusServiceUnavailable || mbErr.StatusCode == http.StatusTooManyRequests || mbErr.StatusCode == http.StatusForbidden)
}

func (b *StoreBackend) queryMatchCandidates(ctx context.Context, kind, primary, relaxed string) ([]domain.Release, []mb.RecordingSearchHit, error) {
	if kind == "release" {
		rels, err := b.catalog.SearchReleases(ctx, primary, matchSearchLimit)
		if shouldFailFastMatchErr(err) {
			return nil, nil, err
		}
		if (err != nil || len(rels) == 0) && relaxed != "" && relaxed != primary {
			if fb, fbErr := b.catalog.SearchReleases(ctx, relaxed, matchSearchLimit); fbErr == nil && len(fb) > 0 {
				return rankMatchReleases(primary, fb), nil, nil
			}
		}
		return rankMatchReleases(primary, rels), nil, err
	}
	recs, err := b.catalog.SearchRecordings(ctx, primary, matchSearchLimit)
	if shouldFailFastMatchErr(err) {
		return nil, nil, err
	}
	if (err != nil || len(recs) == 0) && relaxed != "" && relaxed != primary {
		if fb, fbErr := b.catalog.SearchRecordings(ctx, relaxed, matchSearchLimit); fbErr == nil && len(fb) > 0 {
			return nil, rankMatchRecordings(primary, fb), nil
		}
	}
	return nil, rankMatchRecordings(primary, recs), err
}

// SearchMatchCandidates implements SearchMatchCandidates.
func (b *StoreBackend) SearchMatchCandidates(ctx context.Context, kind, query string) ([]domain.Release, []mb.RecordingSearchHit, error) {
	q := strings.TrimSpace(query)
	if b.catalog == nil || q == "" {
		return nil, nil, nil
	}
	cacheKey := kind + "\x00" + strings.ToLower(q)
	now := time.Now()
	b.cat.mu.Lock()
	if b.cat.match != nil {
		if hit, ok := b.cat.match[cacheKey]; ok && now.Sub(hit.cachedAt) < 20*time.Minute {
			b.cat.mu.Unlock()
			return hit.releases, hit.recordings, nil
		}
	}
	b.cat.mu.Unlock()

	rels, recs, err := b.queryMatchCandidates(ctx, kind, q, relaxMBFieldedQuery(q))
	if err == nil {
		b.cat.mu.Lock()
		if b.cat.match == nil {
			b.cat.match = make(map[string]cachedMatchSearch)
		}
		if len(b.cat.match) >= 128 {
			b.cat.match = make(map[string]cachedMatchSearch)
		}
		b.cat.match[cacheKey] = cachedMatchSearch{releases: rels, recordings: recs, cachedAt: time.Now()}
		b.cat.mu.Unlock()
	}
	return rels, recs, err
}

func (b *StoreBackend) trackPathByID(ctx context.Context, trackID int64) (string, error) {
	if b.st == nil || !b.st.HasDB() {
		return "", fmt.Errorf("store is nil")
	}
	return b.st.Tracks().GetTrackPathByID(ctx, trackID)
}

// DeleteTrack implements DeleteTrack.
func (b *StoreBackend) DeleteTrack(ctx context.Context, trackID int64) error {
	if b.st == nil || !b.st.HasDB() {
		return fmt.Errorf("database unavailable")
	}
	path, err := b.st.Tracks().GetTrackPathByID(ctx, trackID)
	if err != nil {
		return err
	}
	if b.guard != nil {
		resolved, gErr := b.guard.AssertWritablePath(path)
		if gErr != nil {
			return gErr
		}
		path = resolved
	}
	if err := b.deleteTrackFileWithAudit(ctx, trackID, path, "delete_track", "deleted track file"); err != nil {
		return err
	}
	b.diag.invalidateDups()
	b.triggerSubsonicScan(ctx)
	return nil
}

// BatchTrackAction implements BatchTrackAction.
func (b *StoreBackend) BatchTrackAction(ctx context.Context, trackIDs []int64, action string, patch BatchTrackPatch) (int, error) {
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	switch action {
	case "organize":
		var paths []string
		for _, id := range trackIDs {
			if p, err := b.trackPathByID(ctx, id); err == nil && p != "" {
				paths = append(paths, p)
			}
		}
		n, err := b.OrganizePaths(ctx, paths)
		if n > 0 {
			b.InvalidateCatalogCaches()
		}
		return n, err
	case "delete":
		n, err := b.batchDeleteTracks(ctx, trackIDs)
		if n > 0 {
			b.InvalidateCatalogCaches()
		}
		return n, err
	case "ignore_cutoff", "unignore_cutoff":
		return b.batchSetCutoffLock(ctx, trackIDs, action == "ignore_cutoff")
	case "ignore_mb", "unignore_mb":
		if err := b.st.Tracks().SetTracksIgnoreMBMatching(ctx, trackIDs, action == "ignore_mb"); err != nil {
			return 0, err
		}
		b.InvalidateCatalogCaches()
		return len(trackIDs), nil
	case "lyrics":
		return b.batchBackfillLyrics(ctx, trackIDs)
	case "edit_tags":
		n, err := b.batchEditTrackTags(ctx, trackIDs, patch)
		if n > 0 {
			b.InvalidateCatalogCaches()
		}
		return n, err
	default:
		return 0, fmt.Errorf("unknown batch track action %q", action)
	}
}

func summarizeBatchFailure(action string, succeeded, failed int, firstErr error) error {
	if failed == 0 {
		return nil
	}
	if succeeded == 0 && firstErr != nil {
		return firstErr
	}
	if firstErr != nil {
		return fmt.Errorf("%s partial failure: %d succeeded, %d failed (%w)", action, succeeded, failed, firstErr)
	}
	return fmt.Errorf("%s partial failure: %d succeeded, %d failed", action, succeeded, failed)
}

func (b *StoreBackend) batchDeleteTracks(ctx context.Context, trackIDs []int64) (int, error) {
	count, failed := 0, 0
	var firstErr error
	for _, id := range trackIDs {
		if err := b.DeleteTrack(ctx, id); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		count++
	}
	return count, summarizeBatchFailure("delete", count, failed, firstErr)
}

func (b *StoreBackend) batchSetCutoffLock(ctx context.Context, trackIDs []int64, lockVal bool) (int, error) {
	count, failed := 0, 0
	var firstErr error
	for _, id := range trackIDs {
		if err := b.st.Tracks().SetTrackCutoffLock(ctx, id, lockVal); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		count++
	}
	return count, summarizeBatchFailure("cutoff_lock", count, failed, firstErr)
}

func (b *StoreBackend) batchBackfillLyrics(ctx context.Context, trackIDs []int64) (int, error) {
	count, failed := 0, 0
	var firstErr error
	seen := make(map[string]bool)
	for _, id := range trackIDs {
		tr, ok, err := b.st.Tracks().GetTrackByID(ctx, id)
		if err != nil || !ok {
			failed++
			if err != nil && firstErr == nil {
				firstErr = err
			}
			continue
		}
		if mbid := domain.NormalizeMBID(tr.ReleaseMBID); domain.IsValidMBID(mbid) && !seen[mbid] {
			seen[mbid] = true
			if err := b.BackfillReleaseLyrics(ctx, mbid); err != nil {
				failed++
				if firstErr == nil {
					firstErr = err
				}
			} else {
				count++
			}
		}
	}
	return count, summarizeBatchFailure("lyrics", count, failed, firstErr)
}

func (b *StoreBackend) editSingleTrackForBatch(ctx context.Context, tgr *tagger.Tagger, id int64, title, artist, album, albumArtist, genre, mbid string, year int, tp tagger.TagPatch, includeReadOnlyDB bool) (bool, error) {
	path, err := b.st.Tracks().GetTrackPathByID(ctx, id)
	if err != nil {
		return false, err
	}
	var prev tagger.AudioTags
	hasTagDiff := false
	ro, err := b.guard.IsReadOnlyPath(path)
	if err != nil {
		return false, err
	}
	if ro && !includeReadOnlyDB {
		return false, tagger.ErrReadOnlyPath
	}
	if !ro && b.tagBackend != nil {
		prev, _ = b.tagBackend.ReadTags(ctx, path)
		diff, tErr := tgr.ApplyTags(ctx, path, tp, tagger.ApplyOptions{})
		if tErr != nil {
			return false, tErr
		}
		hasTagDiff = !diff.IsEmpty()
	}
	if err := b.st.InTx(ctx, "batch_edit_track tx", func(txSt *store.Store) error {
		if err := txSt.Tracks().UpdateTrackBatchEdit(ctx, id, title, artist, album, mbid); err != nil {
			return err
		}
		if albumArtist != "" || genre != "" || year > 0 {
			if err := txSt.Tracks().UpsertTrackMetaBatchEdit(ctx, path, albumArtist, genre, year); err != nil {
				return err
			}
		}
		if hasTagDiff {
			b.recordTagAudit(ctx, txSt, "tag_write", path, "batch track tag update", prev)
		}
		return nil
	}); err != nil {
		return true, err
	}
	return false, nil
}

func (b *StoreBackend) batchEditTrackTags(ctx context.Context, trackIDs []int64, patch BatchTrackPatch) (int, error) {
	title := strings.TrimSpace(patch.Title)
	artist := strings.TrimSpace(patch.Artist)
	album := strings.TrimSpace(patch.Album)
	albumArtist := strings.TrimSpace(patch.AlbumArtist)
	genre := strings.TrimSpace(patch.Genre)
	mbid := domain.NormalizeMBID(patch.ReleaseMBID)
	if domain.IsValidMBID(mbid) {
		b.ensureReleaseRow(ctx, mbid, "", album, albumArtist)
	}
	tp := buildBatchTagPatch(title, artist, album, albumArtist, genre, mbid, patch.Year)
	tgr := tagger.New(b.guard, b.tagBackend)
	count, failed := 0, 0
	var firstErr error
	for _, id := range trackIDs {
		fatalDB, err := b.editSingleTrackForBatch(ctx, tgr, id, title, artist, album, albumArtist, genre, mbid, patch.Year, tp, patch.IncludeReadOnlyDB)
		if err != nil {
			if fatalDB {
				return count, err
			}
			failed++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		count++
	}
	if count > 0 {
		if err := b.st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
			return count, err
		}
	}
	b.recordAudit(ctx, "batch_edit_tracks", fmt.Sprintf("%d tracks", count), "batch updated track tags")
	if count > 0 {
		b.triggerSubsonicScan(ctx)
	}
	return count, summarizeBatchFailure("edit_tags", count, failed, firstErr)
}

func buildBatchTagPatch(title, artist, album, albumArtist, genre, mbid string, year int) tagger.TagPatch {
	tp := tagger.TagPatch{}
	if title != "" {
		tp.Title = &title
	}
	if artist != "" {
		tp.Artist = &artist
	}
	if album != "" {
		tp.Album = &album
	}
	if albumArtist != "" {
		tp.AlbumArtist = &albumArtist
	}
	if genre != "" {
		gs := []string{genre}
		tp.Genres = &gs
	}
	if year > 0 {
		d := strconv.Itoa(year)
		tp.Date = &d
	}
	if domain.IsValidMBID(mbid) {
		tp.ReleaseMBID = &mbid
	}
	return tp
}

// ExportMultiM3U implements ExportMultiM3U.
func (b *StoreBackend) ExportMultiM3U(ctx context.Context, trackIDs []int64, albums []domain.AlbumRef) (string, error) {
	if b.st == nil || !b.st.HasDB() {
		return "#EXTM3U\n", nil
	}
	seen := make(map[string]bool)
	var lines []string
	lines = append(lines, "#EXTM3U")
	addPath := func(p, artist, title string, durMS int) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		secs := durMS / 1000
		lines = append(lines, fmt.Sprintf("#EXTINF:%d,%s - %s", secs, artist, title), p)
	}
	for _, id := range trackIDs {
		if tr, ok, err := b.st.Tracks().GetTrackByID(ctx, id); err != nil {
			return "", fmt.Errorf("export m3u query track %d: %w", id, err)
		} else if ok {
			addPath(tr.Path, tr.ArtistCredit, tr.TrackTitle, tr.DurationMS)
		}
	}
	for _, ref := range albums {
		aps, _ := b.albumRefPaths(ctx, ref)
		for _, ap := range aps {
			if tr, ok, err := b.st.Tracks().GetTrackByPath(ctx, ap); err != nil {
				return "", fmt.Errorf("export m3u query path %s: %w", ap, err)
			} else if ok {
				addPath(ap, tr.ArtistCredit, tr.TrackTitle, tr.DurationMS)
			}
		}
	}
	return strings.Join(lines, "\n") + "\n", nil
}

// InspectTrack implements InspectTrack.
func (b *StoreBackend) InspectTrack(ctx context.Context, trackID int64) (FileInspectInfo, error) {
	if b.st == nil || !b.st.HasDB() {
		return FileInspectInfo{}, fmt.Errorf("database unavailable")
	}
	row, ok, err := b.st.Tracks().GetTrackByID(ctx, trackID)
	if err != nil {
		return FileInspectInfo{}, err
	}
	if !ok {
		return FileInspectInfo{}, store.ErrNotFound
	}
	albumURL := canonicalAlbumURL(row.ReleaseGroupMBID, row.ReleaseMBID, trackID)
	info := FileInspectInfo{
		TrackID:       trackID,
		Path:          row.Path,
		Title:         row.TrackTitle,
		Artist:        row.ArtistCredit,
		Album:         row.AlbumTitle,
		AlbumArtist:   row.AlbumArtist,
		Year:          row.Year,
		Genre:         row.Genres,
		BitDepth:      row.BitDepth,
		SampleRate:    row.SampleRate,
		BitrateKbps:   row.BitrateKbps,
		DurationMS:    row.DurationMS,
		ReleaseMBID:   row.ReleaseMBID,
		RecordingMBID: row.RecordingMBID,
		ReadOnly:      row.ReadOnly,
		TrackNumber:   row.TrackNumber,
		DiscNumber:    row.DiscNumber,
		AlbumURL:      albumURL,
	}
	if st, serr := os.Stat(info.Path); serr == nil {
		info.FileSizeBytes = st.Size()
		if gainDB, _, ok := b.st.Tracks().GetLoudnessCache(ctx, info.Path, st.Size(), st.ModTime().UnixNano()); ok && gainDB != "" {
			info.ReplayGainDB = gainDB
		}
	}
	info.QualityLabel = string(judge.ClassifyAdvertisedQuality(info.Path, info.BitrateKbps, info.BitDepth, info.SampleRate))
	info.Codec = strings.TrimPrefix(strings.ToLower(filepath.Ext(info.Path)), ".")
	info.CoverInfo = "None"
	populateInspectFFprobe(ctx, &info)
	if info.CoverInfo == "None" {
		if _, cov, _ := b.ResolveTrackCover(ctx, trackID); len(cov) > 0 {
			info.CoverInfo = "Sidecar / Local Cover"
		}
	}
	lrcPath := strings.TrimSuffix(info.Path, filepath.Ext(info.Path)) + ".lrc"
	if rawLRC, lerr := os.ReadFile(lrcPath); lerr == nil && strings.TrimSpace(string(rawLRC)) != "" {
		info.Lyrics = string(rawLRC)
		if info.LyricsSource == "embedded" {
			info.LyricsSource = "sidecar + embedded"
		} else {
			info.LyricsSource = "sidecar"
		}
	}
	if strings.TrimSpace(info.Lyrics) != "" {
		info.LyricsPlain = lyrics.FormatPlainLyrics(info.Lyrics)
	}
	return info, nil
}

func populateInspectFFprobe(ctx context.Context, info *FileInspectInfo) {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "quiet", "-print_format", "json", "-show_streams", "-show_format", "--", info.Path)
	out, perr := cmd.Output()
	if perr != nil {
		return
	}
	var probe struct {
		Streams []struct {
			CodecType     string            `json:"codec_type"`
			CodecName     string            `json:"codec_name"`
			SampleRate    string            `json:"sample_rate"`
			BitsPerSample int               `json:"bits_per_raw_sample"`
			Width         int               `json:"width"`
			Height        int               `json:"height"`
			Tags          map[string]string `json:"tags"`
		} `json:"streams"`
		Format struct {
			BitRate string            `json:"bit_rate"`
			Tags    map[string]string `json:"tags"`
		} `json:"format"`
	}
	if json.Unmarshal(out, &probe) != nil {
		return
	}
	mergedTags := make(map[string]string)
	for _, st := range probe.Streams {
		for k, v := range st.Tags {
			mergedTags[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
		if st.CodecType == "audio" {
			if st.CodecName != "" {
				info.Codec = st.CodecName
			}
			if st.BitsPerSample > 0 {
				info.BitDepth = st.BitsPerSample
			}
			if sr, serr := strconv.Atoi(st.SampleRate); serr == nil && sr > 0 {
				info.SampleRate = sr
			}
		} else if st.CodecType == "video" && st.Width > 0 && st.Height > 0 {
			info.CoverInfo = fmt.Sprintf("Embedded %s (%dx%d)", st.CodecName, st.Width, st.Height)
		}
	}
	for k, v := range probe.Format.Tags {
		mergedTags[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	info.ISRC = mergedTags["isrc"]
	if lyr := domain.FirstNonEmpty(mergedTags["lyrics"], mergedTags["unsyncedlyrics"]); lyr != "" {
		info.Lyrics = lyr
		info.LyricsSource = "embedded"
	}
	if info.ReplayGainDB == "" {
		info.ReplayGainDB = domain.FirstNonEmpty(mergedTags["replaygain_track_gain"], mergedTags["replaygain_album_gain"])
	}
	if br, berr := strconv.Atoi(probe.Format.BitRate); berr == nil && br > 0 {
		info.BitrateKbps = br / 1000
	}
}

// SaveTrackLyrics implements SaveTrackLyrics.
func (b *StoreBackend) SaveTrackLyrics(ctx context.Context, trackID int64, lyricsText, mode string) error {
	path, err := b.trackPathByID(ctx, trackID)
	if err != nil {
		return err
	}
	resolved, err := b.guard.AssertWritablePath(path)
	if err != nil {
		return err
	}
	b.mu.RLock()
	defaultMode := strings.ToLower(strings.TrimSpace(b.hygiene.LyricsMode))
	b.mu.RUnlock()
	effMode := strings.ToLower(strings.TrimSpace(mode))
	if effMode == "" {
		effMode = defaultMode
	}
	switch effMode {
	case "sidecar", "embed", "both":
	default:
		effMode = "both"
	}
	if effMode == "sidecar" || effMode == "both" {
		lrcPath := strings.TrimSuffix(resolved, filepath.Ext(resolved)) + ".lrc"
		if err := b.WriteLyricsSidecarWithAudit(ctx, lrcPath, lyricsText); err != nil {
			return err
		}
	}
	if (effMode == "embed" || effMode == "both") && b.tagBackend != nil {
		val := lyricsText
		tgr := tagger.New(b.guard, b.tagBackend)
		prev, _ := b.tagBackend.ReadTags(ctx, resolved)
		diff, err := tgr.ApplyTags(ctx, resolved, tagger.TagPatch{Lyrics: &val}, tagger.ApplyOptions{})
		if err != nil {
			return err
		}
		if !diff.IsEmpty() {
			b.recordTagAudit(ctx, b.st, "lyrics_update", resolved, "track lyrics update ("+effMode+")", prev)
		}
	}
	b.syncSavedTrackLyricsDB(ctx, resolved, lyricsText)
	b.triggerSubsonicScan(ctx)
	return nil
}

func (b *StoreBackend) syncSavedTrackLyricsDB(ctx context.Context, resolved, lyricsText string) {
	if b.st == nil || !b.st.HasDB() {
		return
	}
	trimmedLyrics := strings.TrimSpace(lyricsText)
	if trimmedLyrics == "" {
		now := time.Now().UTC()
		if uErr := b.st.Tracks().UpdateTrackLyrics(ctx, resolved, "", now); uErr != nil {
			log.Printf("WARN clear track lyric_status for %s: %v", resolved, uErr)
		}
		if mErr := b.st.Tracks().UpsertTrackLyricsMeta(ctx, resolved, "none", "", &now); mErr != nil {
			log.Printf("WARN clear track_lyrics_meta for %s: %v", resolved, mErr)
		}
	} else {
		tier := lyrics.ClassifyTier(trimmedLyrics)
		status := domain.LyricStatusPlain
		if tier == lyrics.TierSynced || tier == lyrics.TierEnhanced {
			status = domain.LyricStatusSynced
		}
		if rErr := lyrics.RecordStatus(ctx, b.st, lyrics.BackfillResult{
			Path:      resolved,
			Status:    status,
			Tier:      tier,
			CheckedAt: time.Now().UTC(),
		}); rErr != nil {
			log.Printf("WARN record track lyrics status for %s: %v", resolved, rErr)
		}
	}
	if info, sErr := os.Stat(resolved); sErr == nil && !info.IsDir() {
		if uErr := b.st.Tracks().UpdateTrackFileSnapshot(ctx, resolved, info.Size(), info.ModTime().UnixNano()); uErr != nil {
			log.Printf("WARN update track file snapshot for %s: %v", resolved, uErr)
		}
	}
}

// SplitTracksToAlbum implements SplitTracksToAlbum.
func (b *StoreBackend) SplitTracksToAlbum(ctx context.Context, trackIDs []int64, newTitle, newArtist string) (int, error) {
	newTitle = strings.TrimSpace(newTitle)
	if newTitle == "" {
		return 0, fmt.Errorf("new album title is required")
	}
	_, err := b.BatchTrackAction(ctx, trackIDs, "edit_tags", BatchTrackPatch{
		Album:       newTitle,
		AlbumArtist: strings.TrimSpace(newArtist),
	})
	if err != nil {
		return 0, err
	}
	tgr := tagger.New(b.guard, b.tagBackend)
	empty := ""
	var errs []error
	for _, id := range trackIDs {
		if p, pErr := b.trackPathByID(ctx, id); pErr == nil && b.tagBackend != nil {
			if ro, _ := b.guard.IsReadOnlyPath(p); !ro {
				if _, tErr := tgr.ApplyTags(ctx, p, tagger.TagPatch{ReleaseMBID: &empty}, tagger.ApplyOptions{}); tErr != nil {
					errs = append(errs, fmt.Errorf("clear release_mbid tag %s: %w", p, tErr))
				}
			}
		}
		if cErr := b.st.Tracks().ClearTrackReleaseMBID(ctx, id); cErr != nil {
			errs = append(errs, fmt.Errorf("clear release_mbid db track %d: %w", id, cErr))
		}
	}
	if len(trackIDs) > 0 {
		b.triggerSubsonicScan(ctx)
	}
	if len(errs) > 0 {
		return 0, errors.Join(errs...)
	}
	return len(trackIDs), nil
}

// PushPlaylistToNavidrome implements PushPlaylistToNavidrome.
func (b *StoreBackend) PushPlaylistToNavidrome(ctx context.Context, name string, trackIDs, albumFirstTrackIDs []int64) (int, error) {
	dc := b.loadDownloaderConfig(ctx)
	base := strings.TrimRight(strings.TrimSpace(dc.SubsonicURL), "/")
	if base == "" {
		return 0, fmt.Errorf("OpenSubsonic URL is not configured")
	}
	if b.st == nil || !b.st.HasDB() {
		return 0, fmt.Errorf("database unavailable")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "music-daemon " + time.Now().Format("2006-01-02")
	}
	queries := b.collectNavidromePlaylistQueries(ctx, trackIDs, albumFirstTrackIDs)
	if len(queries) == 0 {
		return 0, fmt.Errorf("no matching tracks found to push")
	}
	sc := subsonic.NewClient(base, dc.SubsonicUser, dc.SubsonicPass)
	songIDs := matchNavidromeSongIDs(ctx, sc, queries)
	if len(songIDs) == 0 {
		return 0, fmt.Errorf("none of the %d track(s) were indexed in Navidrome yet", len(queries))
	}
	if _, err := sc.CreatePlaylist(ctx, name, songIDs); err != nil {
		return 0, err
	}
	return len(songIDs), nil
}

type navidromeTrackQuery struct {
	artist string
	title  string
}

func (b *StoreBackend) collectNavidromePlaylistQueries(ctx context.Context, trackIDs, albumFirstTrackIDs []int64) []navidromeTrackQuery {
	var queries []navidromeTrackQuery
	seenPath := make(map[string]bool)
	addTrackRow := func(p, artist, title string) {
		if p == "" || seenPath[p] || strings.TrimSpace(title) == "" {
			return
		}
		seenPath[p] = true
		queries = append(queries, navidromeTrackQuery{artist: artist, title: title})
	}
	for _, id := range trackIDs {
		if tr, ok, err := b.st.Tracks().GetTrackByID(ctx, id); err == nil && ok {
			addTrackRow(tr.Path, tr.ArtistCredit, tr.TrackTitle)
		}
	}
	for _, aid := range albumFirstTrackIDs {
		aps, _ := b.albumRefPaths(ctx, domain.NewTrackAlbumRef(aid))
		for _, ap := range aps {
			if tr, ok, err := b.st.Tracks().GetTrackByPath(ctx, ap); err == nil && ok {
				addTrackRow(ap, tr.ArtistCredit, tr.TrackTitle)
			}
		}
	}
	return queries
}

func matchNavidromeSongIDs(ctx context.Context, sc *subsonic.Client, queries []navidromeTrackQuery) []string {
	var songIDs []string
	for _, q := range queries {
		res, err := sc.Search3(ctx, strings.TrimSpace(q.artist+" "+q.title), 5)
		if err != nil || len(res) == 0 {
			continue
		}
		if picked := pickBestSubsonicMatch(res, q); picked != "" {
			songIDs = append(songIDs, picked)
		}
	}
	return songIDs
}

func pickBestSubsonicMatch(res []subsonic.Search3Song, q navidromeTrackQuery) string {
	picked := res[0].ID
	for _, cand := range res {
		titleMatch := strings.EqualFold(strings.TrimSpace(cand.Title), strings.TrimSpace(q.title))
		artistMatch := strings.TrimSpace(q.artist) == "" || strings.EqualFold(strings.TrimSpace(cand.Artist), strings.TrimSpace(q.artist))
		if titleMatch && artistMatch {
			return cand.ID
		}
		if titleMatch {
			picked = cand.ID
		}
	}
	return picked
}

// ReplaceTrack implements ReplaceTrack.
func (b *StoreBackend) ReplaceTrack(ctx context.Context, trackID int64, in TrackReplaceInput) (string, error) {
	if b.st == nil || !b.st.HasDB() {
		return "", fmt.Errorf("database unavailable")
	}
	row, ok, err := b.st.Tracks().GetTrackByID(ctx, trackID)
	if err != nil {
		return "", fmt.Errorf("track %d not found: %w", trackID, err)
	}
	if !ok {
		return "", fmt.Errorf("track %d not found: %w", trackID, store.ErrNotFound)
	}
	if row.ReadOnly || (b.guard != nil && func() bool { ro, _ := b.guard.IsReadOnlyPath(row.Path); return ro }()) {
		return "", tagger.ErrReadOnlyPath
	}
	if b.guard != nil {
		if _, gErr := b.guard.AssertWritablePath(row.Path); gErr != nil {
			return "", gErr
		}
	}
	if strings.TrimSpace(in.UploadPath) == "" || strings.EqualFold(strings.TrimSpace(in.Mode), "reacquire") {
		return b.queueTrackReplacement(ctx, row, in)
	}
	return b.replaceTrackFromUpload(ctx, trackID, row, in)
}

func (b *StoreBackend) queueTrackReplacement(ctx context.Context, row store.LibraryTrackRow, in TrackReplaceInput) (string, error) {
	if b.queue == nil {
		return "", fmt.Errorf("job queue unavailable")
	}
	title := domain.FirstNonEmpty(row.TrackTitle, filepath.Base(row.Path))
	artist := domain.FirstNonEmpty(row.ArtistCredit, "Unknown Artist")
	wantedID, err := b.st.Wanted().InsertWanted(ctx, store.WantedInsert{
		Kind:          "recording",
		ReleaseMBID:   row.ReleaseMBID,
		RecordingMBID: row.RecordingMBID,
		ArtistName:    artist,
		Title:         title,
		Status:        string(domain.WantedStatusPending),
		RequestedBy:   domain.ActorFromContext(ctx),
	})
	if err != nil {
		return "", err
	}
	_, err = b.queue.Enqueue(ctx, worker.JobKindRecordingAcquire, worker.RecordingAcquirePayload{
		WantedID:          wantedID,
		RecordingMBID:     row.RecordingMBID,
		ArtistName:        artist,
		AlbumName:         row.AlbumTitle,
		Title:             title,
		DurationMS:        row.DurationMS,
		PreferYtdlp:       in.PreferYtdlp,
		ForceReplace:      true,
		PreferredPeer:     strings.TrimSpace(in.Peer),
		PreferredFilename: strings.TrimSpace(in.Filename),
		Origin:            "manual",
		Manual:            true,
	}, time.Now().UTC())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Queued replacement download for %s", title), nil
}

func (b *StoreBackend) replaceTrackFromUpload(ctx context.Context, trackID int64, row store.LibraryTrackRow, in TrackReplaceInput) (string, error) {
	if err := b.validateAndTagReplacementUpload(ctx, row, in.UploadPath); err != nil {
		return "", err
	}
	newExt := domain.FirstNonEmpty(filepath.Ext(in.UploadPath), filepath.Ext(in.Filename), filepath.Ext(row.Path))
	dstPath := strings.TrimSuffix(row.Path, filepath.Ext(row.Path)) + newExt
	if err := tagger.MoveFileOverwrite(ctx, in.UploadPath, dstPath, b.guard); err != nil {
		return "", err
	}
	if dstPath != row.Path {
		if err := migrateAndDeleteOldTrackFile(ctx, b.st.Tracks(), row.Path, dstPath); err != nil {
			return "", err
		}
	}
	var newDur, newBps, newDepth, newSR int
	if b.tagBackend != nil {
		if t, rErr := b.tagBackend.ReadTags(ctx, dstPath); rErr == nil {
			newDur, newBps, newDepth, newSR = t.DurationMS, t.BitrateKbps, t.BitDepth, t.SampleRate
		}
	}
	if err := b.st.Tracks().UpdateTrackReplaced(ctx, trackID, dstPath, newDur); err != nil {
		return "", fmt.Errorf("update replaced track: %w", err)
	}
	if err := b.st.Tracks().UpsertTrackMetaAudio(ctx, dstPath, newBps, newDepth, newSR); err != nil {
		return "", fmt.Errorf("update replaced track audio meta: %w", err)
	}
	b.triggerSubsonicScan(ctx)
	return fmt.Sprintf("Replaced %s with %s", filepath.Base(row.Path), filepath.Base(dstPath)), nil
}

func (b *StoreBackend) validateAndTagReplacementUpload(ctx context.Context, row store.LibraryTrackRow, uploadPath string) error {
	if b.tagBackend == nil {
		return nil
	}
	v := worker.NewQuarantineValidator()
	if _, vErr := v.ValidateWithContext(ctx, uploadPath, row.DurationMS, row.TrackTitle); vErr != nil {
		return fmt.Errorf("replacement validation failed: %w", vErr)
	}
	exTags, _ := b.tagBackend.ReadTags(ctx, row.Path)
	patch := tagger.TagPatch{
		Title:       strPtr(domain.FirstNonEmpty(exTags.Title, row.TrackTitle)),
		Artist:      strPtr(domain.FirstNonEmpty(exTags.Artist, row.ArtistCredit)),
		Album:       strPtr(domain.FirstNonEmpty(exTags.Album, row.AlbumTitle)),
		AlbumArtist: strPtr(domain.FirstNonEmpty(exTags.AlbumArtist, row.ArtistCredit)),
	}
	if row.DiscNumber > 0 {
		d := row.DiscNumber
		patch.DiscNumber = &d
	}
	if row.TrackNumber > 0 {
		t := row.TrackNumber
		patch.TrackNumber = &t
	}
	if domain.IsValidMBID(row.ReleaseMBID) {
		r := row.ReleaseMBID
		patch.ReleaseMBID = &r
	}
	if domain.IsValidMBID(row.RecordingMBID) {
		rec := row.RecordingMBID
		patch.RecordingMBID = &rec
	}
	if domain.IsValidMBID(exTags.ReleaseGroupMBID) {
		patch.ReleaseGroupMBID = &exTags.ReleaseGroupMBID
	}
	if domain.IsValidMBID(exTags.ReleaseTrackMBID) {
		patch.ReleaseTrackMBID = &exTags.ReleaseTrackMBID
	}
	return b.tagBackend.WriteTags(ctx, uploadPath, patch)
}

func migrateAndDeleteOldTrackFile(ctx context.Context, tracks store.TrackRepo, oldPath, dstPath string) error {
	oldLRC := strings.TrimSuffix(oldPath, filepath.Ext(oldPath)) + ".lrc"
	newLRC := strings.TrimSuffix(dstPath, filepath.Ext(dstPath)) + ".lrc"
	if data, rErr := readLRCToMigrate(oldLRC, newLRC); rErr == nil {
		if tagger.AtomicWriteFile(ctx, newLRC, data, 0o644, nil) == nil {
			_ = os.Remove(oldLRC)
		}
	}
	var errs []error
	if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
		log.Printf("WARN remove old track file %s: %v", oldPath, err)
		errs = append(errs, fmt.Errorf("remove old track file %s: %w", oldPath, err))
	}
	if err := tracks.DeleteTrackMetaByPaths(ctx, []string{oldPath}); err != nil {
		log.Printf("WARN delete old track meta %s: %v", oldPath, err)
		errs = append(errs, fmt.Errorf("delete old track meta %s: %w", oldPath, err))
	}
	return errors.Join(errs...)
}

func readLRCToMigrate(oldLRC, newLRC string) ([]byte, error) {
	if _, err := os.Stat(oldLRC); err != nil {
		return nil, fmt.Errorf("stat old sidecar %s: %w", oldLRC, err)
	}
	if _, dstErr := os.Stat(newLRC); !os.IsNotExist(dstErr) {
		return nil, os.ErrExist
	}
	data, err := os.ReadFile(oldLRC)
	if err != nil {
		return nil, fmt.Errorf("read old sidecar %s: %w", oldLRC, err)
	}
	return data, nil
}

// ToggleTrackCutoffLock implements ToggleTrackCutoffLock.
func (b *StoreBackend) ToggleTrackCutoffLock(ctx context.Context, trackID int64) (bool, error) {
	if b.st == nil || !b.st.HasDB() {
		return false, fmt.Errorf("database unavailable")
	}
	return b.st.Tracks().ToggleTrackCutoffLock(ctx, trackID)
}

// ToggleTrackIgnoreMBMatching toggles ignore_mb_matching on a single track.
func (b *StoreBackend) ToggleTrackIgnoreMBMatching(ctx context.Context, trackID int64) (bool, error) {
	if b.st == nil || !b.st.HasDB() {
		return false, fmt.Errorf("database unavailable")
	}
	return b.st.Tracks().ToggleTrackIgnoreMBMatching(ctx, trackID)
}

// ToggleLocalAlbumIgnoreMBMatching toggles ignore_mb_matching for all tracks in a local album.
func (b *StoreBackend) ToggleLocalAlbumIgnoreMBMatching(ctx context.Context, ref domain.AlbumRef) (bool, error) {
	if b.st == nil || !b.st.HasDB() {
		return false, fmt.Errorf("database unavailable")
	}
	detail, err := b.GetLocalAlbumDetail(ctx, ref)
	if err != nil {
		return false, err
	}
	if len(detail.Tracks) == 0 {
		return false, store.ErrNotFound
	}
	target := !detail.IgnoreMBMatching
	ids := make([]int64, 0, len(detail.Tracks))
	for _, tr := range detail.Tracks {
		ids = append(ids, tr.ID)
	}
	if err := b.st.Tracks().SetTracksIgnoreMBMatching(ctx, ids, target); err != nil {
		return false, err
	}
	return target, nil
}

// SearchReplaceCandidates implements SearchReplaceCandidates.
func (b *StoreBackend) SearchReplaceCandidates(ctx context.Context, trackID int64) ([]ReplaceCandidate, error) {
	if b.st == nil || !b.st.HasDB() {
		return nil, fmt.Errorf("database unavailable")
	}
	tr, ok, err := b.st.Tracks().GetTrackByID(ctx, trackID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, store.ErrNotFound
	}
	artist, title, durMS := tr.ArtistCredit, tr.TrackTitle, tr.DurationMS
	q := strings.TrimSpace(artist + " " + title)
	if q == "" {
		return nil, nil
	}
	var out []ReplaceCandidate
	dc := b.loadDownloaderConfig(ctx)
	slskdCands, slskdErr := searchSlskdTrackCandidates(ctx, dc, q)
	out = append(out, slskdCands...)
	out = append(out, ReplaceCandidate{
		Source:     "ytdlp",
		Peer:       "yt-dlp search",
		Filename:   q,
		DurationMS: durMS,
		Ext:        ".opus",
	})
	return out, slskdErr
}

func searchSlskdTrackCandidates(ctx context.Context, dc DownloaderConfig, q string) ([]ReplaceCandidate, error) {
	if strings.TrimSpace(dc.SlskdURL) == "" {
		return nil, fmt.Errorf("slskd is not configured")
	}
	sc := slskd.NewClient(dc.SlskdURL, slskd.WithAPIKey(dc.SlskdAPIKey))
	sCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	srch, err := sc.SearchAndPoll(sCtx, q, slskd.SearchOptions{})
	if err != nil {
		return nil, err
	}
	var out []ReplaceCandidate
	for _, resp := range srch.Responses {
		for _, f := range resp.Files {
			if f.IsLocked || !matcher.IsAudioFile(f.Filename) {
				continue
			}
			out = append(out, ReplaceCandidate{
				Source:      "slskd",
				Peer:        resp.Username,
				Filename:    f.Filename,
				BitrateKbps: f.BitRate,
				DurationMS:  f.Length * 1000,
				Ext:         strings.ToLower(filepath.Ext(f.Filename)),
			})
			if len(out) >= 15 {
				return out, nil
			}
		}
	}
	return out, nil
}

func strPtr(s string) *string { return &s }
