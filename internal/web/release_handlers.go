package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func (s *Server) handleGetAlbumMeta(w http.ResponseWriter, r *http.Request) {
	mbid := domain.NormalizeMBID(r.URL.Query().Get("mbid"))
	tid, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("track_id")), 10, 64)
	var detail ReleaseDetailView
	var err error
	switch {
	case domain.IsValidMBID(mbid):
		detail, err = s.backend.GetReleaseDetail(r.Context(), mbid)
	case tid > 0:
		detail, err = s.backend.GetLocalAlbumDetail(r.Context(), s.resolveAlbumRef(r.Context(), tid))
	default:
		writeJSONError(w, http.StatusBadRequest, "mbid or track_id required")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusNotFound, FormatUserError(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"title":          detail.Release.Title,
		"album_artist":   detail.Release.ArtistCredit,
		"date":           detail.Release.ReleaseDate,
		"original_date":  detail.OriginalDate,
		"label":          detail.Release.Label,
		"catalog_number": detail.Release.CatalogNumber,
		"barcode":        detail.Barcode,
		"release_type":   detail.ReleaseType,
		"total_discs":    detail.TotalDiscs,
	})
}

func (s *Server) handleUpdateAlbumTags(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	totalDiscs, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("total_discs")))
	upd := AlbumTagUpdate{
		Title:         strings.TrimSpace(r.FormValue("title")),
		AlbumArtist:   strings.TrimSpace(r.FormValue("album_artist")),
		Date:          strings.TrimSpace(r.FormValue("date")),
		OriginalDate:  strings.TrimSpace(r.FormValue("original_date")),
		Label:         strings.TrimSpace(r.FormValue("label")),
		CatalogNumber: strings.TrimSpace(r.FormValue("catalog_number")),
		Barcode:       strings.TrimSpace(r.FormValue("barcode")),
		ReleaseType:   strings.TrimSpace(r.FormValue("release_type")),
		TotalDiscs:    totalDiscs,
		ClearLabel:    isFormChecked(r.FormValue("clear_label")),
		ClearBarcode:  isFormChecked(r.FormValue("clear_barcode")),
	}
	if err := s.backend.UpdateAlbumTags(r.Context(), domain.NewReleaseAlbumRef(mbid), upd); err != nil {
		if errors.Is(err, tagger.ErrReadOnlyPath) || errors.Is(err, tagger.ErrOutsideWritableRoot) {
			handlePathGuardError(w, err, false)
			return
		}
		redirectWithError(w, r, redirectTarget(r, "/releases/mbz/"+mbid), FormatUserError(err))
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+mbid), "Album tags updated")
}

func (s *Server) handleUpdateAlbumCover(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	data, ext, embed, err := s.readCoverSubmissionForTarget(r, mbid, 0)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.backend.UpdateAlbumCover(r.Context(), domain.NewReleaseAlbumRef(mbid), data, ext, embed); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+mbid), "Cover updated")
}

func (s *Server) handleMatchAlbum(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	targetMBID, ok := parseMBIDParam(w, r.FormValue("target_release_mbid"))
	if !ok {
		return
	}
	if async, ok := s.backend.(interface {
		MatchAlbumAsync(context.Context, string, string) error
	}); ok {
		if err := async.MatchAlbumAsync(r.Context(), mbid, targetMBID); err != nil {
			handlePathGuardError(w, err, false)
			return
		}
		redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+targetMBID), "Album match started in background")
		return
	}
	if err := s.backend.MatchAlbum(r.Context(), mbid, targetMBID); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+targetMBID), "Album matched")
}

func (s *Server) handleSeedRelease(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	seed, err := s.backend.GenerateReleaseSeed(r.Context(), mbid)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	detail, err := s.backend.GetReleaseDetail(r.Context(), mbid)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	detail.TracklistSeed = &seed
	s.renderPage(w, r, "release_detail", map[string]any{
		"Title":   detail.Release.Title,
		"Nav":     "library",
		"Detail":  detail,
		"Message": "Generated MusicBrainz tracklist seed",
	})
}

func (s *Server) handleSwitchEdition(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	rawTarget := strings.TrimSpace(r.FormValue("target_release_mbid"))
	if rawTarget == "" {
		rawTarget = strings.TrimSpace(r.FormValue("edition_mbid"))
	}
	targetMBID, ok := parseMBIDParam(w, rawTarget)
	if !ok {
		return
	}
	if err := s.backend.SwitchReleaseEdition(r.Context(), mbid, targetMBID); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+targetMBID), "Switched edition")
}

func (s *Server) handleDeleteRelease(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	_ = r.ParseForm()
	unmonitor := r.FormValue("unmonitor") == "1"
	artistMBID := domain.NormalizeMBID(r.FormValue("artist_mbid"))
	n, err := s.backend.DeleteRelease(r.Context(), mbid)
	if err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	msg := fmt.Sprintf("Deleted %d release file(s)", n)
	if unmonitor && domain.IsValidMBID(artistMBID) {
		if uErr := s.backend.UpdateArtistRuleAssignment(r.Context(), artistMBID, domain.ArtistRuleAssignment{
			Mode: domain.RuleModeCustom,
			Rule: domain.MonitoringRule{Scope: "none"},
		}); uErr == nil {
			msg += " and unmonitored artist"
		}
	}
	target := redirectTarget(r, "/library?tab=albums")
	if strings.HasPrefix(target, "/releases/"+mbid) || strings.HasPrefix(target, "/releases/mbz/"+mbid) {
		target = "/library?tab=albums"
	}
	redirectWithFlash(w, r, target, msg)
}

func (s *Server) handleBackfillReleaseLyrics(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := s.backend.BackfillReleaseLyrics(r.Context(), mbid); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+mbid), "Lyrics backfill queued")
}

func (s *Server) handleUpdateLocalAlbumTags(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	totalDiscs, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("total_discs")))
	upd := AlbumTagUpdate{
		Title:         strings.TrimSpace(r.FormValue("title")),
		AlbumArtist:   strings.TrimSpace(r.FormValue("album_artist")),
		Date:          strings.TrimSpace(r.FormValue("date")),
		OriginalDate:  strings.TrimSpace(r.FormValue("original_date")),
		Label:         strings.TrimSpace(r.FormValue("label")),
		CatalogNumber: strings.TrimSpace(r.FormValue("catalog_number")),
		Barcode:       strings.TrimSpace(r.FormValue("barcode")),
		ReleaseType:   strings.TrimSpace(r.FormValue("release_type")),
		TotalDiscs:    totalDiscs,
		ClearLabel:    isFormChecked(r.FormValue("clear_label")),
		ClearBarcode:  isFormChecked(r.FormValue("clear_barcode")),
	}
	ref := s.resolveAlbumRef(r.Context(), id)
	fallback := canonicalReleaseURL(ref.ReleaseMBID, id)
	if err := s.backend.UpdateAlbumTags(r.Context(), ref, upd); err != nil {
		if errors.Is(err, tagger.ErrReadOnlyPath) || errors.Is(err, tagger.ErrOutsideWritableRoot) {
			handlePathGuardError(w, err, false)
			return
		}
		redirectWithError(w, r, redirectTarget(r, fallback), FormatUserError(err))
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, fallback), "Album tags updated")
}

func (s *Server) resolveAlbumRef(ctx context.Context, trackID int64) domain.AlbumRef {
	if ref, err := s.backend.ResolveAlbumRef(ctx, trackID); err == nil && !ref.IsEmpty() {
		return ref
	}
	return domain.NewTrackAlbumRef(trackID)
}

func (s *Server) resolveAlbumRefs(ctx context.Context, trackIDs []int64) []domain.AlbumRef {
	refs := make([]domain.AlbumRef, 0, len(trackIDs))
	for _, id := range trackIDs {
		if id > 0 {
			refs = append(refs, s.resolveAlbumRef(ctx, id))
		}
	}
	return refs
}

func (s *Server) handleUpdateLocalAlbumCover(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	data, ext, embed, err := s.readCoverSubmissionForTarget(r, "", id)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	ref := s.resolveAlbumRef(r.Context(), id)
	if err := s.backend.UpdateAlbumCover(r.Context(), ref, data, ext, embed); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, canonicalReleaseURL(ref.ReleaseMBID, id)), "Cover updated")
}

func (s *Server) handleCoverCandidates(w http.ResponseWriter, r *http.Request) {
	mbid := domain.NormalizeMBID(r.URL.Query().Get("mbid"))
	trackID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("track_id")), 10, 64)
	cands := s.backend.ProposeAlbumCovers(r.Context(), mbid, trackID)
	writeJSON(w, http.StatusOK, cands)
}

func (s *Server) handleLocalCoverFiles(w http.ResponseWriter, r *http.Request) {
	mbid := domain.NormalizeMBID(r.URL.Query().Get("mbid"))
	trackID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("track_id")), 10, 64)
	files := s.backend.ListLocalDirectoryImages(r.Context(), mbid, trackID)
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

func (s *Server) handleServeLocalCoverFile(w http.ResponseWriter, r *http.Request) {
	mbid := domain.NormalizeMBID(r.URL.Query().Get("mbid"))
	trackID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("track_id")), 10, 64)
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	p, err := s.backend.ResolveLocalDirectoryImage(r.Context(), mbid, trackID, name)
	if err != nil || p == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, p)
}

func (s *Server) handleServeArtistCover(w http.ResponseWriter, r *http.Request) {
	mbid := domain.NormalizeMBID(r.URL.Query().Get("mbid"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	localPath, raw, _ := s.backend.ResolveArtistCover(r.Context(), mbid, name)
	if localPath != "" {
		s.serveCoverFile(w, r, localPath)
		return
	}
	if len(raw) > 0 {
		s.serveRawCover(w, r, raw)
		return
	}
	http.NotFound(w, r)
}

func parseAlbumIDsForm(values []string) []int64 {
	seen := make(map[int64]bool, len(values))
	var ids []int64
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (s *Server) handleMergeAlbums(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	ids := parseAlbumIDsForm(r.Form["album_ids"])
	if len(ids) == 0 {
		if wantsJSON(r) {
			writeJSONError(w, http.StatusBadRequest, "select at least one album to merge")
			return
		}
		redirectWithError(w, r, redirectTarget(r, "/library?tab=albums"), "Select at least one album to merge")
		return
	}
	targetTitle := strings.TrimSpace(r.FormValue("target_title"))
	targetMBID := strings.TrimSpace(r.FormValue("target_release_mbid"))
	if targetTitle == "" && targetMBID == "" {
		if wantsJSON(r) {
			writeJSONError(w, http.StatusBadRequest, "target album title or Release MBID is required")
			return
		}
		redirectWithError(w, r, redirectTarget(r, "/library?tab=albums"), "Merge failed: target album title or Release MBID is required")
		return
	}
	if targetMBID != "" && !domain.IsValidMBID(targetMBID) {
		if wantsJSON(r) {
			writeJSONError(w, http.StatusBadRequest, "invalid target Release MBID")
			return
		}
		redirectWithError(w, r, redirectTarget(r, "/library?tab=albums"), "Merge failed: invalid target Release MBID")
		return
	}
	refs := s.resolveAlbumRefs(r.Context(), ids)
	n, err := s.backend.MergeAlbums(r.Context(), refs, targetTitle, r.FormValue("target_album_artist"), targetMBID, r.FormValue("auto_discs") == "1")
	if err != nil {
		if wantsJSON(r) {
			writeJSONError(w, http.StatusBadRequest, FormatUserError(err))
			return
		}
		redirectWithError(w, r, redirectTarget(r, "/library?tab=albums"), "Merge failed: "+FormatUserError(err))
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/library?tab=albums"), fmt.Sprintf("Merged %d track(s)", n))
}

func (s *Server) handleBatchAlbums(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	action := strings.TrimSpace(r.FormValue("action"))
	switch action {
	case "sync", "lyrics", "backfill_lyrics":
	case "organize", "delete":
		if !s.requireWritableRoots(w, r) {
			return
		}
	default:
		if wantsJSON(r) {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("unknown batch album action %q", action))
			return
		}
		redirectWithFlash(w, r, redirectTarget(r, "/library?tab=albums"), fmt.Sprintf("Unknown batch action %q", action))
		return
	}
	ids := parseAlbumIDsForm(r.Form["album_ids"])
	if len(ids) == 0 {
		if wantsJSON(r) {
			writeJSONError(w, http.StatusBadRequest, "select at least one album")
			return
		}
		redirectWithFlash(w, r, redirectTarget(r, "/library?tab=albums"), "Select at least one album first")
		return
	}
	n, err := s.backend.BatchAlbumAction(r.Context(), s.resolveAlbumRefs(r.Context(), ids), action)
	if err != nil {
		if wantsJSON(r) {
			writeJSONError(w, http.StatusBadRequest, FormatUserError(err))
			return
		}
		redirectWithFlash(w, r, redirectTarget(r, "/library?tab=albums"), "Batch action failed: "+FormatUserError(err))
		return
	}
	msg := fmt.Sprintf("Batch %s completed (%d updated)", action, n)
	redirectWithFlash(w, r, redirectTarget(r, "/library?tab=albums"), msg)
}

func (s *Server) handleMergePreview(w http.ResponseWriter, r *http.Request) {
	var ids []int64
	for _, part := range strings.Split(r.URL.Query().Get("album_ids"), ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	prev, err := s.backend.MergePreview(r.Context(), ids, r.URL.Query().Get("compare_mbid"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, FormatUserError(err))
		return
	}
	writeJSON(w, http.StatusOK, prev)
}

func (s *Server) handleUnmatchAlbum(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	n, err := s.backend.UnmatchAlbum(r.Context(), mbid)
	if err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/library?tab=albums"), fmt.Sprintf("Unmatched %d tracks", n))
}

func (s *Server) handleGrabMissingReleaseTracks(w http.ResponseWriter, r *http.Request) {
	mbid := domain.NormalizeMBID(r.PathValue("mbid"))
	if !domain.IsValidMBID(mbid) {
		http.Error(w, "invalid release mbid", http.StatusBadRequest)
		return
	}
	n, err := s.backend.GrabMissingReleaseTracks(r.Context(), mbid)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	msg := fmt.Sprintf("Queued %d missing track(s)", n)
	redirectWithFlash(w, r, redirectTarget(r, "/activity?tab=queue"), msg)
}

func (s *Server) handleReassignReleaseTracks(w http.ResponseWriter, r *http.Request) {
	mbid := domain.NormalizeMBID(r.PathValue("mbid"))
	if !domain.IsValidMBID(mbid) {
		http.Error(w, "invalid release mbid", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	assignments := parseReassignFormAssignments(r)
	if len(assignments) == 0 {
		redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+mbid), "No track assignments selected")
		return
	}
	if _, err := s.backend.ReassignReleaseTracks(r.Context(), mbid, assignments); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+mbid), "Updated track assignments")
}

func parseReassignFormAssignments(r *http.Request) []TrackAssignment {
	var assignments []TrackAssignment
	for _, rawID := range r.Form["track_id"] {
		tid, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
		if err != nil || tid <= 0 {
			continue
		}
		discNo, _ := strconv.Atoi(strings.TrimSpace(r.FormValue(fmt.Sprintf("disc_%d", tid))))
		trackNo, _ := strconv.Atoi(strings.TrimSpace(r.FormValue(fmt.Sprintf("track_%d", tid))))
		slotVal := strings.TrimSpace(r.FormValue(fmt.Sprintf("slot_%d", tid)))
		sd, st, recMBID, rtMBID, title := parseReassignSlot(slotVal)
		if sd > 0 {
			discNo = sd
		}
		if st > 0 {
			trackNo = st
		}
		if trackNo <= 0 {
			continue
		}
		assignments = append(assignments, TrackAssignment{
			TrackID:          tid,
			DiscNumber:       discNo,
			TrackNumber:      trackNo,
			RecordingMBID:    recMBID,
			ReleaseTrackMBID: rtMBID,
			Title:            title,
		})
	}
	for i, dp := range r.Form["disk_path"] {
		dp = strings.TrimSpace(dp)
		slotVal := strings.TrimSpace(r.FormValue(fmt.Sprintf("disk_slot_%d", i)))
		if dp == "" || slotVal == "" {
			continue
		}
		discNo, trackNo, recMBID, rtMBID, title := parseReassignSlot(slotVal)
		if trackNo <= 0 {
			continue
		}
		assignments = append(assignments, TrackAssignment{
			Path:             dp,
			DiscNumber:       discNo,
			TrackNumber:      trackNo,
			RecordingMBID:    recMBID,
			ReleaseTrackMBID: rtMBID,
			Title:            title,
		})
	}
	return assignments
}

func parseReassignSlot(slotVal string) (discNo, trackNo int, recMBID, rtMBID, title string) {
	if slotVal == "" {
		return 0, 0, "", "", ""
	}
	parts := strings.SplitN(slotVal, "|", 5)
	if len(parts) >= 2 {
		discNo, _ = strconv.Atoi(parts[0])
		trackNo, _ = strconv.Atoi(parts[1])
	}
	if len(parts) >= 3 {
		recMBID = strings.TrimSpace(parts[2])
	}
	if len(parts) >= 4 {
		rtMBID = strings.TrimSpace(parts[3])
	}
	if len(parts) >= 5 {
		title = strings.TrimSpace(parts[4])
	}
	return discNo, trackNo, recMBID, rtMBID, title
}

func (s *Server) handleMatchLocalAlbum(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	targetMBID, ok := parseMBIDParam(w, r.FormValue("target_release_mbid"))
	if !ok {
		return
	}
	ref := s.resolveAlbumRef(r.Context(), id)
	if async, ok := s.backend.(interface {
		MatchLocalAlbumAsync(context.Context, domain.AlbumRef, string) error
	}); ok {
		if err := async.MatchLocalAlbumAsync(r.Context(), ref, targetMBID); err != nil {
			handlePathGuardError(w, err, false)
			return
		}
		redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+targetMBID), "Album match started in background")
		return
	}
	if err := s.backend.MatchLocalAlbum(r.Context(), ref, targetMBID); err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/releases/mbz/"+targetMBID), "Album matched")
}

func (s *Server) handleReplaceAlbumCandidates(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	redir := strings.TrimSpace(r.URL.Query().Get("redirect"))
	if !isSafeRedirect(redir) {
		redir = "/releases/mbz/" + mbid
	}
	s.serveAlbumReplaceCandidates(w, r, domain.NewReleaseAlbumRef(mbid), q, "/releases/mbz/"+mbid+"/replace", redir)
}

func (s *Server) handleReplaceLocalAlbumCandidates(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	ref := s.resolveAlbumRef(r.Context(), id)
	redir := strings.TrimSpace(r.URL.Query().Get("redirect"))
	if !isSafeRedirect(redir) {
		redir = canonicalReleaseURL(ref.ReleaseMBID, id)
	}
	s.serveAlbumReplaceCandidates(w, r, ref, q, fmt.Sprintf("/albums/local/%d/replace", id), redir)
}

func (s *Server) serveAlbumReplaceCandidates(w http.ResponseWriter, r *http.Request, ref domain.AlbumRef, q, postAction, redir string) {
	cands, err := s.backend.SearchAlbumReplaceCandidates(r.Context(), ref, q)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err != nil {
		_, _ = fmt.Fprintf(w, `<div class="badge badge-err">Search failed: %s</div>`, html.EscapeString(err.Error()))
		return
	}
	if len(cands) == 0 {
		_, _ = w.Write([]byte(`<div class="muted">No Soulseek album folder candidates found.</div>`))
		return
	}
	var sb strings.Builder
	sb.WriteString(`<div class="table-wrap" style="max-height:240px;overflow:auto;margin-top:0.5rem;"><table><thead><tr><th>Peer / Folder</th><th>Files</th><th>Bitrate / Format</th><th>Slot / Speed</th><th class="col-actions">Action</th></tr></thead><tbody>`)
	for _, c := range cands {
		bps := "-"
		if c.AvgBitrateKbps > 0 {
			bps = fmt.Sprintf("%d kbps %s", c.AvgBitrateKbps, strings.TrimPrefix(c.Ext, "."))
		} else if c.Ext != "" {
			bps = strings.TrimPrefix(c.Ext, ".")
		}
		samples := ""
		if len(c.SampleFiles) > 0 {
			samples = `<div class="muted" style="font-size:0.74rem;">` + html.EscapeString(strings.Join(c.SampleFiles, " · ")) + `</div>`
		}
		slotInfo := fmt.Sprintf("Q:%d", c.QueueLength)
		if c.HasFreeUploadSlot {
			slotInfo = "Free · " + slotInfo
		}
		if c.UploadSpeed > 0 {
			slotInfo += fmt.Sprintf(" · %.1f KB/s", float64(c.UploadSpeed)/1024)
		}
		_, _ = fmt.Fprintf(&sb,
			`<tr><td><strong>%s</strong><div class="track-path">%s</div>%s</td><td>%d</td><td>%s</td><td class="muted" style="white-space:nowrap;">%s</td><td class="col-actions"><form method="post" action="%s" class="inline"><input type="hidden" name="mode" value="manual"><input type="hidden" name="peer" value="%s"><input type="hidden" name="dir" value="%s"><input type="hidden" name="query" value="%s"><input type="hidden" name="redirect" value="%s"><button type="submit">Use Folder</button></form></td></tr>`,
			html.EscapeString(c.Peer),
			html.EscapeString(c.Dir),
			samples,
			c.FileCount,
			html.EscapeString(bps),
			html.EscapeString(slotInfo),
			html.EscapeString(postAction),
			html.EscapeString(c.Peer),
			html.EscapeString(c.Dir),
			html.EscapeString(q),
			html.EscapeString(redir),
		)
	}
	sb.WriteString(`</tbody></table></div>`)
	_ = url.QueryEscape
	_, _ = w.Write([]byte(sb.String()))
}

func (s *Server) handleReplaceAlbum(w http.ResponseWriter, r *http.Request) {
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	in := AlbumReplaceInput{
		Mode:        strings.TrimSpace(r.FormValue("mode")),
		Query:       strings.TrimSpace(r.FormValue("query")),
		Peer:        strings.TrimSpace(r.FormValue("peer")),
		Dir:         strings.TrimSpace(r.FormValue("dir")),
		PreferYtdlp: isFormChecked(r.FormValue("prefer_ytdlp")),
	}
	msg, err := s.backend.ReplaceAlbum(r.Context(), domain.NewReleaseAlbumRef(mbid), in)
	if err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity?tab=queue"), msg)
}

func (s *Server) handleReplaceLocalAlbum(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	in := AlbumReplaceInput{
		Mode:        strings.TrimSpace(r.FormValue("mode")),
		Query:       strings.TrimSpace(r.FormValue("query")),
		Peer:        strings.TrimSpace(r.FormValue("peer")),
		Dir:         strings.TrimSpace(r.FormValue("dir")),
		PreferYtdlp: isFormChecked(r.FormValue("prefer_ytdlp")),
	}
	msg, err := s.backend.ReplaceAlbum(r.Context(), s.resolveAlbumRef(r.Context(), id), in)
	if err != nil {
		handlePathGuardError(w, err, false)
		return
	}
	redirectWithFlash(w, r, redirectTarget(r, "/activity?tab=queue"), msg)
}
