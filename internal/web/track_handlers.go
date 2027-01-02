package web

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

func (s *Server) handleUpdateTrackTags(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	trk, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("track_number")))
	dsc, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("disc_number")))
	upd := TrackTagUpdate{
		TrackNumber:        trk,
		DiscNumber:         dsc,
		Title:              strings.TrimSpace(r.FormValue("title")),
		ArtistCredit:       strings.TrimSpace(r.FormValue("artist_credit")),
		ISRC:               strings.TrimSpace(r.FormValue("isrc")),
		Lyrics:             strings.TrimSpace(r.FormValue("lyrics")),
		LyricsMode:         strings.TrimSpace(r.FormValue("lyrics_mode")),
		ReleaseTrackMBID:   domain.NormalizeMBID(r.FormValue("release_track_mbid")),
		RecordingMBID:      domain.NormalizeMBID(r.FormValue("recording_mbid")),
		ReleaseMBID:        domain.NormalizeMBID(r.FormValue("release_mbid")),
		ClearISRC:          isFormChecked(r.FormValue("clear_isrc")),
		ClearRecordingMBID: isFormChecked(r.FormValue("clear_recording_mbid")),
		ClearReleaseMBID:   isFormChecked(r.FormValue("clear_release_mbid")),
		ClearLyrics:        isFormChecked(r.FormValue("clear_lyrics")),
	}
	if err := s.backend.UpdateTrackTags(r.Context(), id, upd); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/"), "Track tags updated")
}

func (s *Server) handleSaveTrackLyrics(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	lyrics := r.FormValue("lyrics")
	mode := strings.TrimSpace(r.FormValue("lyrics_mode"))
	if err := s.backend.SaveTrackLyrics(r.Context(), id, lyrics, mode); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	if strings.EqualFold(r.Header.Get("HX-Request"), "true") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<span class="badge badge-ok">Lyrics saved</span>`)
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode})
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/"), "Lyrics saved")
}

func (s *Server) handleUpdateTrackCover(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	data, ext, _, err := readCoverSubmission(r)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.backend.UpdateTrackCover(r.Context(), id, data, ext); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/"), "Track cover updated")
}

func (s *Server) handleMatchTrack(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	recMBID := domain.NormalizeMBID(r.FormValue("recording_mbid"))
	relMBID := domain.NormalizeMBID(r.FormValue("release_mbid"))
	rtMBID := domain.NormalizeMBID(r.FormValue("release_track_mbid"))
	if !domain.IsValidMBID(recMBID) {
		http.Error(w, "valid recording_mbid required", http.StatusBadRequest)
		return
	}
	if err := s.backend.MatchTrack(r.Context(), id, recMBID, relMBID, rtMBID); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/"), "Track matched to MusicBrainz")
}

func (s *Server) handleMatchSearch(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	artist := strings.TrimSpace(r.URL.Query().Get("artist"))
	album := strings.TrimSpace(r.URL.Query().Get("album"))
	trackCnt, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("tracks")))
	if kind == "release" && (artist != "" || album != "") {
		if fielded := app.BuildMBReleaseSearchQuery(artist, album); fielded != "" {
			q = fielded
		}
	}
	searchCtx, cancel := context.WithTimeout(app.WithMBMaxBusyRetries(httpclient.WithInteractivePriority(r.Context()), 1), 6*time.Second)
	defer cancel()
	if kind == "local_artist" {
		s.handleMatchLocalArtistSearch(r.Context(), w, q)
		return
	}
	if kind == "artist" {
		s.handleMatchArtistSearch(searchCtx, w, q, r.URL.Query().Get("albums"))
		return
	}
	rels, recs, err := s.backend.SearchMatchCandidates(searchCtx, kind, q)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`<span class="badge badge-err">MusicBrainz search unavailable: ` + html.EscapeString(FormatUserError(err)) + `</span>`))
		return
	}
	if kind == "release" && (artist != "" || album != "" || trackCnt > 0) {
		rels = app.RankMBReleaseMatches(rels, artist, album, trackCnt)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(`<ul class="match-list" style="list-style:none;padding:0;margin:0;display:flex;flex-direction:column;gap:0.35rem;max-height:240px;overflow:auto;">`)
	if kind == "release" {
		writeReleaseMatchListHTML(&b, rels)
	} else {
		writeRecordingMatchListHTML(&b, recs)
	}
	b.WriteString(`</ul>`)
	_, _ = w.Write([]byte(b.String()))
}

type localArtistMergeCandidate struct {
	Name   string `json:"name"`
	MBID   string `json:"mbid,omitempty"`
	Albums int    `json:"albums"`
	Tracks int    `json:"tracks"`
}

func (s *Server) handleMatchLocalArtistSearch(ctx context.Context, w http.ResponseWriter, q string) {
	q = strings.TrimSpace(q)
	if q == "" {
		writeJSON(w, http.StatusOK, map[string]any{"artists": []localArtistMergeCandidate{}})
		return
	}
	view, err := s.backend.GetSearch(ctx, q)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]localArtistMergeCandidate, 0, min(len(view.LocalArtists), 20))
	for _, a := range view.LocalArtists {
		if len(out) >= 20 {
			break
		}
		name := strings.TrimSpace(a.Name)
		if name == "" {
			continue
		}
		out = append(out, localArtistMergeCandidate{
			Name:   name,
			MBID:   strings.TrimSpace(a.MBID),
			Albums: a.AlbumCount,
			Tracks: a.TrackCount,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"artists": out})
}

type artistMatchCandidate struct {
	MBID              string   `json:"mbid"`
	Name              string   `json:"name"`
	Type              string   `json:"type,omitempty"`
	Disambiguation    string   `json:"disambiguation,omitempty"`
	Country           string   `json:"country,omitempty"`
	PhotoURL          string   `json:"photo_url,omitempty"`
	ReleaseGroupCount int      `json:"release_group_count,omitempty"`
	Aliases           []string `json:"aliases,omitempty"`
	MatchedAlbums     int      `json:"matched_albums,omitempty"`
	Score             int      `json:"score"`
}

type artistCandidateSearcher interface {
	SearchArtistCandidates(ctx context.Context, query string, limit int) ([]app.MBArtistSearchHit, error)
}

func (s *Server) handleMatchArtistSearch(ctx context.Context, w http.ResponseWriter, q, albumsParam string) {
	if q == "" {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "artists": []artistMatchCandidate{}, "unambiguous": false})
		return
	}
	albumSet := make(map[string]struct{})
	for _, raw := range strings.Split(albumsParam, "|") {
		if norm := domain.FoldSearchText(raw); norm != "" {
			albumSet[norm] = struct{}{}
		}
	}
	view, err := s.backend.GetSearch(ctx, q)
	if err == nil && view.Status == "idle" {
		if as, ok := s.backend.(artistCandidateSearcher); ok {
			hits, sErr := as.SearchArtistCandidates(ctx, q, 8)
			if sErr != nil {
				writeJSONError(w, http.StatusServiceUnavailable, "MusicBrainz search unavailable: "+FormatUserError(sErr))
				return
			}
			s.writeArtistMatchResponse(ctx, w, q, app.MBCatalogSearchResult{Query: q, Artists: hits}, albumSet)
			return
		}
		_ = s.backend.RefreshSearch(ctx, q)
		view, err = s.backend.GetSearch(ctx, q)
	}
	if err == nil && (view.Status == "loading" || view.Status == "idle") {
		deadline := time.Now().Add(4500 * time.Millisecond)
		for (view.Status == "loading" || view.Status == "idle") && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(150 * time.Millisecond):
			}
			view, err = s.backend.GetSearch(ctx, q)
			if err != nil {
				break
			}
		}
	}
	if ctx.Err() != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "MusicBrainz search timed out. Please retry.")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "MusicBrainz search unavailable: "+FormatUserError(err))
		return
	}
	if view.Status == "error" {
		errMsg := domain.FirstNonEmpty(view.Error, "upstream error")
		writeJSONError(w, http.StatusServiceUnavailable, "MusicBrainz search failed: "+errMsg)
		return
	}
	if view.Status == "loading" || view.Status == "idle" {
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "loading", "artists": []artistMatchCandidate{}, "unambiguous": false})
		return
	}
	s.writeArtistMatchResponse(ctx, w, q, view.Result, albumSet)
}

type artistMatchGroup struct {
	Term    string                 `json:"term"`
	Artists []artistMatchCandidate `json:"artists"`
	Error   string                 `json:"error,omitempty"`
}

func (s *Server) writeArtistMatchResponse(ctx context.Context, w http.ResponseWriter, q string, res app.MBCatalogSearchResult, albumSet map[string]struct{}) {
	candidates, unambiguous := scoreArtistMatchCandidates(q, res, albumSet)
	var splitTerms []string
	var groups []artistMatchGroup
	if !unambiguous && (len(candidates) == 0 || candidates[0].Score < 100) {
		var allFailed bool
		var firstErr string
		candidates, unambiguous, splitTerms, groups, allFailed, firstErr = s.mergeSplitArtistFallback(ctx, q, albumSet, candidates, unambiguous)
		if allFailed && len(candidates) == 0 && firstErr != "" {
			writeJSONError(w, http.StatusServiceUnavailable, "MusicBrainz search unavailable: "+firstErr)
			return
		}
	}
	resp := map[string]any{
		"status":      "ready",
		"artists":     candidates,
		"unambiguous": unambiguous,
	}
	if len(splitTerms) > 1 {
		resp["split_terms"] = splitTerms
	}
	if len(groups) > 0 {
		resp["groups"] = groups
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) mergeSplitArtistFallback(ctx context.Context, q string, albumSet map[string]struct{}, candidates []artistMatchCandidate, unambiguous bool) ([]artistMatchCandidate, bool, []string, []artistMatchGroup, bool, string) {
	parts := matcher.SplitCollabArtistTerms(q)
	if len(parts) <= 1 || strings.EqualFold(parts[0], q) {
		return candidates, unambiguous, nil, nil, false, ""
	}
	const maxSplitTerms = 4
	limit := len(parts)
	if limit > maxSplitTerms {
		limit = maxSplitTerms
	}
	seen := make(map[string]bool, len(candidates))
	for _, c := range candidates {
		seen[c.MBID] = true
	}
	groups := make([]artistMatchGroup, 0, limit)
	failCount := 0
	var firstErr string
	anyNew := false
	for i := 0; i < limit; i++ {
		term := parts[i]
		var pRes app.MBCatalogSearchResult
		pView, pErr := s.backend.GetSearch(ctx, term)
		if pErr == nil && len(pView.Result.Artists) > 0 {
			pRes = pView.Result
		} else if as, ok := s.backend.(artistCandidateSearcher); ok {
			hits, sErr := as.SearchArtistCandidates(ctx, term, 6)
			if sErr != nil {
				failCount++
				msg := FormatUserError(sErr)
				if firstErr == "" {
					firstErr = msg
				}
				groups = append(groups, artistMatchGroup{Term: term, Error: msg})
				continue
			}
			pRes = app.MBCatalogSearchResult{Query: term, Artists: hits}
		} else {
			continue
		}
		pCands, pUnamb := scoreArtistMatchCandidates(term, pRes, albumSet)
		if len(pCands) > 4 {
			pCands = pCands[:4]
		}
		if len(pCands) > 0 {
			groups = append(groups, artistMatchGroup{Term: term, Artists: pCands})
		}
		for _, c := range pCands {
			if !seen[c.MBID] {
				seen[c.MBID] = true
				candidates = append(candidates, c)
				anyNew = true
			}
		}
		if i == 0 && pUnamb && len(pCands) > 0 && pCands[0].Score >= 100 && len(candidates) == len(pCands) {
			unambiguous = true
		}
	}
	if anyNew {
		sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].Score > candidates[j].Score })
	}
	allFailed := failCount == limit && limit > 0
	return candidates, unambiguous, parts, groups, allFailed, firstErr
}

func scoreArtistMatchCandidates(q string, res app.MBCatalogSearchResult, albumSet map[string]struct{}) ([]artistMatchCandidate, bool) {
	rgByArtist := make(map[string]map[string]struct{})
	addRGs := func(hits []app.MBReleaseGroupHit) {
		for _, rg := range hits {
			if rg.ArtistMBID == "" {
				continue
			}
			if norm := domain.FoldSearchText(rg.Title); norm != "" {
				if rgByArtist[rg.ArtistMBID] == nil {
					rgByArtist[rg.ArtistMBID] = make(map[string]struct{})
				}
				rgByArtist[rg.ArtistMBID][norm] = struct{}{}
			}
		}
	}
	addRGs(res.Albums)
	addRGs(res.SinglesEPs)

	normQ := domain.FoldSearchText(q)
	candidates := make([]artistMatchCandidate, 0, len(res.Artists))
	exactCount := 0
	for _, a := range res.Artists {
		if a.MBID == "" {
			continue
		}
		score := a.Score
		normName := domain.FoldSearchText(a.Name)
		if normName == normQ {
			score += 100
			exactCount++
		} else if strings.Contains(normName, normQ) || strings.Contains(normQ, normName) {
			score += 30
		}
		matchedAlbums := 0
		for title := range rgByArtist[a.MBID] {
			if _, ok := albumSet[title]; ok {
				matchedAlbums++
			}
		}
		score += matchedAlbums * 80
		candidates = append(candidates, artistMatchCandidate{
			MBID:              a.MBID,
			Name:              a.Name,
			Type:              a.Type,
			Disambiguation:    a.Disambiguation,
			Country:           a.Country,
			PhotoURL:          "/covers/artist?mbid=" + url.QueryEscape(a.MBID) + "&name=" + url.QueryEscape(a.Name),
			ReleaseGroupCount: len(rgByArtist[a.MBID]),
			MatchedAlbums:     matchedAlbums,
			Score:             score,
		})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].Score > candidates[j].Score
	})
	unambiguous := false
	if len(candidates) == 1 {
		if candidates[0].Score >= 100 && (len(albumSet) == 0 || candidates[0].MatchedAlbums > 0) {
			unambiguous = true
		}
	} else if len(candidates) > 1 {
		unambiguous = candidates[0].MatchedAlbums > 0 && candidates[1].MatchedAlbums == 0 && (candidates[0].MatchedAlbums >= 2 || exactCount <= 1)
	}
	return candidates, unambiguous
}

func writeRecordingMatchListHTML(b *strings.Builder, recs []app.MBRecordingSearchHit) {
	if len(recs) == 0 {
		b.WriteString(`<li class="muted">No matching recordings found.</li>`)
		return
	}
	for _, rec := range recs {
		var meta []string
		if rec.ArtistName != "" {
			meta = append(meta, rec.ArtistName)
		}
		if rec.ReleaseTitle != "" {
			meta = append(meta, rec.ReleaseTitle)
		}
		if rec.DurationMS > 0 {
			sec := rec.DurationMS / 1000
			meta = append(meta, fmt.Sprintf("%d:%02d", sec/60, sec%60))
		}
		if rec.Score > 0 {
			meta = append(meta, fmt.Sprintf("%d%%", rec.Score))
		}
		metaLine := strings.Join(meta, " · ")
		b.WriteString(`<li class="mb-release-card" data-mbid="` + html.EscapeString(rec.MBID) + `" data-title="` + html.EscapeString(rec.Title) + `" data-artist="` + html.EscapeString(rec.ArtistName) + `" style="border:1px solid var(--border);border-radius:var(--radius-sm);padding:0.4rem 0.55rem;background:#13161d;display:flex;justify-content:space-between;align-items:center;gap:0.5rem;">`)
		b.WriteString(`<div style="min-width:0;"><strong><a href="https://musicbrainz.org/recording/` + html.EscapeString(rec.MBID) + `" target="_blank" rel="noopener noreferrer">` + html.EscapeString(rec.Title) + `</a></strong>`)
		if metaLine != "" {
			b.WriteString(`<div class="muted" style="font-size:0.75rem;">` + html.EscapeString(metaLine) + `</div>`)
		}
		b.WriteString(`<code>` + html.EscapeString(rec.MBID) + `</code> <a href="https://musicbrainz.org/recording/` + html.EscapeString(rec.MBID) + `" target="_blank" rel="noopener noreferrer" class="muted">MB ↗</a></div>`)
		b.WriteString(`<button type="button" class="mb-select-btn" style="min-height:0;padding:0.2rem 0.5rem;white-space:nowrap;">Use MBID</button>`)
		b.WriteString(`</li>`)
	}
}

func (s *Server) handleFingerprintTrack(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	matches, err := s.backend.FingerprintTrack(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "matches": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"matches": matches})
}

func (s *Server) handleFingerprintAlbum(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid form")
		return
	}
	var ids []int64
	for _, raw := range r.Form["track_ids"] {
		if id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	matches, err := s.backend.FingerprintAlbumTracks(r.Context(), ids)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "matches": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"matches": matches})
}

func (s *Server) handleBatchTracks(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	var ids []int64
	for _, raw := range r.Form["track_ids"] {
		if id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		http.Error(w, "select at least one track", http.StatusBadRequest)
		return
	}
	action := strings.TrimSpace(r.FormValue("action"))
	switch action {
	case "organize", "delete", "edit_tags", "backfill_lyrics":
		if !s.requireWritableRoots(w, r) {
			return
		}
	}
	yr, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("year")))
	patch := BatchTrackPatch{
		Title:             strings.TrimSpace(r.FormValue("title")),
		Artist:            strings.TrimSpace(r.FormValue("artist_credit")),
		Album:             strings.TrimSpace(r.FormValue("album_title")),
		AlbumArtist:       strings.TrimSpace(r.FormValue("album_artist")),
		Genre:             strings.TrimSpace(r.FormValue("genre")),
		Year:              yr,
		ReleaseMBID:       strings.TrimSpace(r.FormValue("release_mbid")),
		IncludeReadOnlyDB: isFormChecked(r.FormValue("include_readonly_db")),
	}
	n, err := s.backend.BatchTrackAction(r.Context(), ids, action, patch)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	msg := fmt.Sprintf("Batch %s completed (%d tracks)", action, n)
	redirectWithFlash(w, r, redirectTarget(r, "/library?tab=tracks"), msg)
}

func (s *Server) handleDeleteTrack(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := s.backend.DeleteTrack(r.Context(), id); err != nil {
		if isIdempotentNotFoundErr(err) {
			redirectWithFlash(w, r, redirectTarget(r, "/library?tab=tracks"), "Track already deleted")
			return
		}
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/library?tab=tracks"), "Track deleted")
}

func (s *Server) handleInspectTrack(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	info, err := s.backend.InspectTrack(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, FormatUserError(err))
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleSplitTracks(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	var ids []int64
	for _, raw := range r.Form["track_ids"] {
		if id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	n, err := s.backend.SplitTracksToAlbum(r.Context(), ids, r.FormValue("new_title"), r.FormValue("new_artist"))
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/library?tab=albums"), fmt.Sprintf("Split %d tracks into new album", n))
}

func (s *Server) handlePushNavidromePlaylist(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	parseCSV := func(raw string) []int64 {
		var out []int64
		for _, p := range strings.Split(raw, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil && id > 0 {
				out = append(out, id)
			}
		}
		return out
	}
	trackIDs := parseCSV(r.FormValue("track_ids"))
	albumIDs := parseCSV(r.FormValue("album_ids"))
	name := strings.TrimSpace(r.FormValue("name"))
	n, err := s.backend.PushPlaylistToNavidrome(r.Context(), name, trackIDs, albumIDs)
	redir := redirectTarget(r, "/library")
	if err != nil {
		redirectWithFlash(w, r, redir, "Navidrome playlist error: "+FormatUserError(err))
		return
	}
	redirectWithFlash(w, r, redir, fmt.Sprintf("Pushed %d track(s) to Navidrome playlist", n))
}

func writeReleaseMatchListHTML(b *strings.Builder, rels []domain.Release) {
	for _, rel := range rels {
		meta := make([]string, 0, 4)
		if rel.ReleaseDate != "" {
			meta = append(meta, rel.ReleaseDate)
		}
		if rel.Country != "" {
			meta = append(meta, rel.Country)
		}
		if rel.Format != "" {
			meta = append(meta, rel.Format)
		}
		if rel.TrackCount > 0 {
			meta = append(meta, fmt.Sprintf("%d tracks", rel.TrackCount))
		}
		metaSuffix := ""
		if len(meta) > 0 {
			metaSuffix = " · " + html.EscapeString(strings.Join(meta, " · "))
		}
		b.WriteString(`<li class="mb-release-card" data-mbid="` + html.EscapeString(rel.MBID) + `" style="border:1px solid var(--border);border-radius:var(--radius);padding:0.45rem 0.6rem;background:var(--bg-elevated,var(--bg-card));display:flex;justify-content:space-between;align-items:center;gap:0.5rem;">`)
		b.WriteString(`<div><strong><a href="https://musicbrainz.org/release/` + html.EscapeString(rel.MBID) + `" target="_blank" rel="noopener noreferrer">` + html.EscapeString(rel.Title) + `</a></strong> <span class="muted">— ` + html.EscapeString(rel.ArtistCredit) + `</span><div class="muted" style="font-size:0.76rem;"><code>` + html.EscapeString(rel.MBID) + `</code> <a href="https://musicbrainz.org/release/` + html.EscapeString(rel.MBID) + `" target="_blank" rel="noopener noreferrer" class="muted">MB ↗</a> · <a href="/releases/mbz/` + html.EscapeString(rel.MBID) + `" target="_blank" rel="noopener noreferrer" class="muted">Preview ↗</a>` + metaSuffix + `</div></div>`)
		b.WriteString(`<button type="button" class="mb-select-btn" style="min-height:0;padding:0.2rem 0.5rem;white-space:nowrap;">Select &amp; Map Tracks</button>`)
		b.WriteString(`</li>`)
	}
}

func parseReplaceTrackInput(r *http.Request) (TrackReplaceInput, func(), int, error) {
	var in TrackReplaceInput
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if !strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseForm(); err != nil {
			return in, nil, http.StatusBadRequest, fmt.Errorf("invalid form")
		}
		in.Mode = strings.TrimSpace(r.FormValue("mode"))
		in.PreferYtdlp = isFormChecked(r.FormValue("prefer_ytdlp"))
		in.Peer = strings.TrimSpace(r.FormValue("peer"))
		in.Filename = strings.TrimSpace(r.FormValue("filename"))
		return in, nil, 0, nil
	}
	r.Body = http.MaxBytesReader(nil, r.Body, 512<<20)
	if err := r.ParseMultipartForm(256 << 20); err != nil {
		return in, nil, http.StatusBadRequest, fmt.Errorf("invalid multipart form")
	}
	in.Mode = strings.TrimSpace(r.FormValue("mode"))
	in.PreferYtdlp = isFormChecked(r.FormValue("prefer_ytdlp"))
	file, hdr, err := r.FormFile("file")
	if err != nil || hdr == nil || hdr.Size <= 0 {
		return in, nil, 0, nil
	}
	defer file.Close()
	tmpDir, err := os.MkdirTemp("", "md-replace-*")
	if err != nil {
		return in, nil, http.StatusInternalServerError, fmt.Errorf("create temp upload dir: %w", err)
	}
	tmpPath := filepath.Join(tmpDir, "upload"+filepath.Ext(hdr.Filename))
	out, err := os.Create(tmpPath)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return in, nil, http.StatusInternalServerError, fmt.Errorf("create temp upload file: %w", err)
	}
	_, copyErr := io.Copy(out, file)
	_ = out.Close()
	if copyErr != nil {
		_ = os.RemoveAll(tmpDir)
		return in, nil, http.StatusInternalServerError, fmt.Errorf("copy temp upload file: %w", copyErr)
	}
	in.UploadPath = tmpPath
	in.Filename = hdr.Filename
	in.Mode = "upload"
	return in, func() { _ = os.RemoveAll(tmpDir) }, 0, nil
}

func (s *Server) handleReplaceTrack(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}

	in, cleanupUpload, statusCode, err := parseReplaceTrackInput(r)
	if err != nil {
		writeUserError(w, statusCode, err)
		return
	}
	if cleanupUpload != nil {
		defer cleanupUpload()
	}

	msg, err := s.backend.ReplaceTrack(r.Context(), id, in)
	if err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity?tab=queue"), msg)
}

func (s *Server) handleToggleTrackCutoffLock(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	locked, err := s.backend.ToggleTrackCutoffLock(r.Context(), id)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	msg := "Cutoff upgrades re-enabled"
	if locked {
		msg = "Track locked (cutoff upgrades ignored)"
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity?tab=cutoff"), msg)
}

func (s *Server) handleToggleTrackIgnoreMBMatching(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	ignored, err := s.backend.ToggleTrackIgnoreMBMatching(r.Context(), id)
	if err != nil {
		if isIdempotentNotFoundErr(err) {
			redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health"), "Track not found")
			return
		}
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	msg := "MusicBrainz matching re-enabled for track"
	if ignored {
		msg = "Track marked local-only (MusicBrainz matching ignored)"
	}
	redirectWithFlash(w, r, redirectTarget(r, "/maintenance/health"), msg)
}

func (s *Server) handleToggleLocalAlbumIgnoreMBMatching(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	ref := s.resolveAlbumRef(r.Context(), id)
	fallback := canonicalReleaseURL(ref.ReleaseMBID, id)
	ignored, err := s.backend.ToggleLocalAlbumIgnoreMBMatching(r.Context(), ref)
	if err != nil {
		if isIdempotentNotFoundErr(err) {
			redirectWithFlash(w, r, redirectTarget(r, fallback), "Album not found")
			return
		}
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	msg := "MusicBrainz matching re-enabled for album"
	if ignored {
		msg = "Album marked local-only (MusicBrainz matching ignored)"
	}
	redirectWithFlash(w, r, redirectTarget(r, fallback), msg)
}

func (s *Server) handleReplaceTrackCandidates(w http.ResponseWriter, r *http.Request) {
	tid, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	redir := strings.TrimSpace(r.URL.Query().Get("redirect"))
	if !isSafeRedirect(redir) {
		redir = "/activity?tab=queue"
	}
	cands, err := s.backend.SearchReplaceCandidates(r.Context(), tid)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil && len(cands) == 0 {
		_, _ = fmt.Fprintf(w, `<div class="badge badge-err">Search failed: %s</div>`, html.EscapeString(FormatUserError(err)))
		return
	}
	if len(cands) == 0 {
		_, _ = w.Write([]byte(`<div class="muted">No candidates found.</div>`))
		return
	}
	var sb strings.Builder
	if err != nil {
		_, _ = fmt.Fprintf(&sb, `<div class="badge badge-warn" style="margin-bottom:0.4rem;">slskd unavailable: %s</div>`, html.EscapeString(FormatUserError(err)))
	}
	sb.WriteString(`<div class="table-wrap" style="max-height:220px;overflow:auto;margin-top:0.5rem;"><table><thead><tr><th>Source</th><th>Peer / File</th><th>Bitrate</th><th class="col-actions">Action</th></tr></thead><tbody>`)
	for _, c := range cands {
		preferYt := ""
		if c.Source == "ytdlp" {
			preferYt = `<input type="hidden" name="prefer_ytdlp" value="1">`
		}
		bps := "-"
		if c.BitrateKbps > 0 {
			bps = fmt.Sprintf("%d kbps", c.BitrateKbps)
		} else if c.Ext != "" {
			bps = c.Ext
		}
		_, _ = fmt.Fprintf(&sb,
			`<tr><td><span class="badge">%s</span></td><td><strong>%s</strong><div class="muted" style="font-size:0.75rem;word-break:break-all;">%s</div></td><td>%s</td><td class="col-actions"><form method="post" action="/tracks/%d/replace" class="inline"><input type="hidden" name="mode" value="reacquire"><input type="hidden" name="peer" value="%s"><input type="hidden" name="filename" value="%s"><input type="hidden" name="redirect" value="%s">%s<button type="submit">Use Candidate</button></form></td></tr>`,
			html.EscapeString(c.Source),
			html.EscapeString(c.Peer),
			html.EscapeString(c.Filename),
			html.EscapeString(bps),
			tid,
			html.EscapeString(c.Peer),
			html.EscapeString(c.Filename),
			html.EscapeString(redir),
			preferYt,
		)
	}
	sb.WriteString(`</tbody></table></div>`)
	_, _ = w.Write([]byte(sb.String()))
}
