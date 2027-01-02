package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func hasActiveUploadSessions(sessions []UploadSession) bool {
	for _, sess := range sessions {
		switch sess.Status {
		case "uploading", "extracting", "importing":
			return true
		}
	}
	return false
}

func (s *Server) handleImportPage(w http.ResponseWriter, r *http.Request) {
	sessions := s.backend.ListUploadSessions(r.Context())
	settings, _ := s.backend.GetSettings(r.Context())
	defaults := s.backend.GetImportDefaults(r.Context())
	ws := buildImportWorkspaceView(sessions)
	s.renderPage(w, r, "import", map[string]any{
		"Title":             "Import",
		"Nav":               "import",
		"SessionID":         strings.TrimSpace(r.URL.Query().Get("session")),
		"Sessions":          sessions,
		"Workspace":         ws,
		"Settings":          settings,
		"ImportDefaults":    defaults,
		"HasActiveSessions": hasActiveUploadSessions(sessions),
		"PrefillArtist":     strings.TrimSpace(r.URL.Query().Get("artist")),
	})
}

func (s *Server) handleSaveImportDefaults(w http.ResponseWriter, r *http.Request) {
	var d app.ImportDefaults
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.Contains(ct, "application/json") {
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&d); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	} else {
		if err := r.ParseForm(); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid form body")
			return
		}
		autoRaw := strings.ToLower(strings.TrimSpace(r.FormValue("auto_import")))
		d.AutoImport = autoRaw == "1" || autoRaw == "true" || autoRaw == "on"
		d.Duplicates = r.FormValue("duplicates")
		d.CoverArt = r.FormValue("cover_art")
		d.TargetRoot = r.FormValue("target_root")
	}
	norm := app.NormalizeImportDefaults(d)
	if err := s.backend.SaveImportDefaults(r.Context(), norm); err != nil {
		writeJSONError(w, http.StatusInternalServerError, FormatUserError(err))
		return
	}
	writeJSON(w, http.StatusOK, norm)
}

func (s *Server) handleImportSessionsPartial(w http.ResponseWriter, r *http.Request) {
	sessions := s.backend.ListUploadSessions(r.Context())
	settings, _ := s.backend.GetSettings(r.Context())
	ws := buildImportWorkspaceView(sessions)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.importSessionsTmpl.Execute(w, map[string]any{
		"Sessions":          sessions,
		"Workspace":         ws,
		"Settings":          settings,
		"HasActiveSessions": hasActiveUploadSessions(sessions),
	})
}

func (s *Server) handleImportSessionPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !IsValidUploadSessionID(id) {
		http.NotFound(w, r)
		return
	}
	unlock := LockUploadSession(id)
	sess, err := s.backend.LoadUploadSession(r.Context(), id)
	unlock()
	if err != nil {
		if wantsJSON(r) {
			writeJSONError(w, http.StatusNotFound, "session not found")
			return
		}
		redirectWithFlash(w, r, "/import", "Upload session not found or expired")
		return
	}
	settings, _ := s.backend.GetSettings(r.Context())
	s.renderPage(w, r, "import_session", map[string]any{
		"Title":     "Review Upload Session",
		"Nav":       "import",
		"Session":   sess,
		"SessionID": sess.ID,
		"Settings":  settings,
	})
}

func (s *Server) handleListUploadSessions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.backend.ListUploadSessions(r.Context()))
}

func (s *Server) handleCreateUploadSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Source     string `json:"source"`
		SourcePath string `json:"source_path"`
		Files      []struct {
			RelPath string `json:"relpath"`
			Size    int64  `json:"size"`
		} `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Files) == 0 {
		writeJSONError(w, http.StatusBadRequest, "no files specified")
		return
	}
	source := strings.ToLower(strings.TrimSpace(req.Source))
	if source != "inbox" {
		source = "browser"
	}
	sess := &UploadSession{
		ID:         NewUploadSessionID(),
		Status:     "uploading",
		Source:     source,
		SourcePath: strings.TrimSpace(req.SourcePath),
		Message:    "Upload session created",
		CreatedAt:  app.UploadNowFn(),
	}
	const (
		maxUploadFileBytes    = 4 << 30  // 4 GiB per file
		maxUploadSessionBytes = 16 << 30 // 16 GiB per session
	)
	for _, f := range req.Files {
		clean, err := SanitizeUploadRelPath(f.RelPath)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		sz := max(int64(0), f.Size)
		if sz > maxUploadFileBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "file exceeds maximum allowed size")
			return
		}
		sess.Files = append(sess.Files, UploadFileEntry{RelPath: clean, Size: sz})
		sess.TotalBytes += sz
		if sess.TotalBytes > maxUploadSessionBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "upload session exceeds maximum allowed size")
			return
		}
	}
	s.backend.CleanupExpiredUploadSessions(r.Context())
	if sb, ok := s.backend.(*app.StoreBackend); ok {
		if err := sb.EnforceUploadDiskCap(r.Context(), sess.TotalBytes); err != nil {
			writeJSONError(w, http.StatusInsufficientStorage, FormatUserError(err))
			return
		}
	}
	needSpace := uint64(64 << 20)
	if sess.TotalBytes > 0 {
		needSpace += uint64(sess.TotalBytes)
	}
	if err := CheckFreeDiskSpace(s.backend.UploadRoot(r.Context()), needSpace); err != nil {
		writeJSONError(w, http.StatusInsufficientStorage, FormatUserError(err))
		return
	}
	unlock := LockUploadSession(sess.ID)
	err := s.backend.SaveUploadSession(r.Context(), sess)
	unlock()
	if err != nil {
		log.Printf("ERROR upload[%s] save session: %v", sess.ID, err)
		writeJSONError(w, http.StatusInternalServerError, FormatUserError(err))
		return
	}
	log.Printf("upload[%s] stage=created files=%d bytes=%d", sess.ID, len(sess.Files), sess.TotalBytes)
	writeJSON(w, http.StatusOK, sess)
}

func (s *Server) handleGetUploadSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !IsValidUploadSessionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid upload session id")
		return
	}
	unlock := LockUploadSession(id)
	sess, err := s.backend.LoadUploadSession(r.Context(), id)
	unlock()
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	writeJSON(w, http.StatusOK, sess)
}

const (
	maxUploadChunkBytes   = 32 << 20
	maxUploadFileBytes    = 4 << 30
	maxUploadSessionBytes = 16 << 30
)

func findUploadSessionFile(sess *UploadSession, rel string) (UploadFileEntry, bool) {
	if sess == nil {
		return UploadFileEntry{}, false
	}
	for _, f := range sess.Files {
		if f.RelPath == rel {
			return f, true
		}
	}
	return UploadFileEntry{}, false
}

func parseUploadChunkRequest(w http.ResponseWriter, r *http.Request) (id, rel string, offset, total int64, ok bool) {
	id = r.PathValue("id")
	if !IsValidUploadSessionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid upload session id")
		return "", "", 0, 0, false
	}
	var err error
	rel, err = SanitizeUploadRelPath(r.URL.Query().Get("relpath"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return "", "", 0, 0, false
	}
	offset, offErr := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("offset")), 10, 64)
	if offErr != nil || offset < 0 || offset > maxUploadFileBytes {
		writeJSONError(w, http.StatusBadRequest, "invalid chunk offset")
		return "", "", 0, 0, false
	}
	if rawTotal := strings.TrimSpace(r.URL.Query().Get("total")); rawTotal != "" {
		var totErr error
		total, totErr = strconv.ParseInt(rawTotal, 10, 64)
		if totErr != nil || total < 0 || total > maxUploadFileBytes {
			writeJSONError(w, http.StatusBadRequest, "invalid chunk total")
			return "", "", 0, 0, false
		}
	}
	if total > 0 && offset > total {
		writeJSONError(w, http.StatusBadRequest, "invalid chunk offset")
		return "", "", 0, 0, false
	}
	if r.ContentLength > maxUploadChunkBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "chunk exceeds 32 MiB limit")
		return "", "", 0, 0, false
	}
	return id, rel, offset, total, true
}

func writeChunkAt(f *os.File, r io.Reader, offset, maxBytes int64) (int64, error) {
	buf := make([]byte, 256<<10)
	var written int64
	for {
		nr, rErr := r.Read(buf)
		if nr > 0 {
			if written+int64(nr) > maxBytes {
				return written + int64(nr), nil
			}
			nw, wErr := f.WriteAt(buf[:nr], offset+written)
			written += int64(nw)
			if wErr != nil {
				return written, fmt.Errorf("write chunk at offset %d: %w", offset+written, wErr)
			}
			if nw != nr {
				return written, io.ErrShortWrite
			}
		}
		if rErr == io.EOF {
			return written, nil
		}
		if rErr != nil {
			return written, fmt.Errorf("read chunk body: %w", rErr)
		}
	}
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	extendUploadDeadlines(w)
	id, rel, offset, total, ok := parseUploadChunkRequest(w, r)
	if !ok {
		return
	}

	unlock := LockUploadSession(id)
	sess, sessErr := s.backend.LoadUploadSession(r.Context(), id)
	unlock()
	if sessErr != nil || sess == nil {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	if sess.Status != "uploading" && sess.Status != "ready" {
		writeJSONError(w, http.StatusConflict, "upload session is not accepting chunks")
		return
	}
	sess, fileEntry, statusCode, msg := s.resolveOrAddUploadSessionFile(r.Context(), id, sess, rel, total)
	if statusCode != 0 {
		writeJSONError(w, statusCode, msg)
		return
	}
	if fileEntry.Size > 0 && offset > fileEntry.Size {
		writeJSONError(w, http.StatusBadRequest, "chunk offset exceeds file size")
		return
	}
	if total > 0 && fileEntry.Size == 0 {
		if sess.TotalBytes+total > maxUploadSessionBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "upload session exceeds maximum allowed size")
			return
		}
		needSpace := uint64(64<<20) + uint64(sess.TotalBytes+total)
		if err := CheckFreeDiskSpace(s.backend.UploadRoot(r.Context()), needSpace); err != nil {
			writeJSONError(w, http.StatusInsufficientStorage, FormatUserError(err))
			return
		}
	}

	rawRoot := filepath.Join(s.backend.UploadRoot(r.Context()), id, "raw")
	dst := filepath.Join(rawRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		log.Printf("ERROR upload[%s] mkdir %s: %v", id, filepath.Dir(dst), err)
		writeJSONError(w, http.StatusInternalServerError, FormatUserError(err))
		return
	}

	limited := io.LimitReader(r.Body, maxUploadChunkBytes+1)
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("ERROR upload[%s] open %s: %v", id, dst, err)
		writeJSONError(w, http.StatusInternalServerError, FormatUserError(err))
		return
	}
	n, writeErr := writeChunkAt(f, limited, offset, maxUploadChunkBytes)
	closeErr := f.Close()
	if n > maxUploadChunkBytes || offset+n > maxUploadFileBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "chunk exceeds size limit")
		return
	}
	if writeErr != nil || closeErr != nil {
		errAll := errors.Join(writeErr, closeErr)
		log.Printf("ERROR upload[%s] write chunk %s: %v", id, dst, errAll)
		writeJSONError(w, http.StatusInternalServerError, FormatUserError(errAll))
		return
	}

	sumRecv, status, errMsg := s.recordUploadChunkProgress(r.Context(), id, rel, offset, offset+n, total)
	if errMsg != "" {
		if status == http.StatusNotFound {
			delUnlock := LockUploadSession(id)
			_ = os.RemoveAll(filepath.Join(s.backend.UploadRoot(r.Context()), id))
			delUnlock()
		}
		writeJSONError(w, status, errMsg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"received_bytes": offset + n, "session_received": sumRecv})
}

func (s *Server) recordUploadChunkProgress(ctx context.Context, id, rel string, offset, newEnd, total int64) (int64, int, string) {
	if sb, ok := s.backend.(*app.StoreBackend); ok {
		return sb.RecordUploadChunkProgress(ctx, id, rel, offset, newEnd, total, maxUploadSessionBytes)
	}
	unlock := LockUploadSession(id)
	defer unlock()
	sess, err := s.backend.LoadUploadSession(ctx, id)
	if err != nil || sess == nil {
		return 0, http.StatusNotFound, "session not found"
	}
	if sess.Status != "uploading" {
		return 0, http.StatusConflict, "upload session is not accepting chunks"
	}
	var sumRecv int64
	found := false
	for i := range sess.Files {
		if sess.Files[i].RelPath == rel {
			found = true
			if total > 0 && sess.Files[i].Size == 0 {
				if sess.TotalBytes+total > maxUploadSessionBytes {
					return 0, http.StatusRequestEntityTooLarge, "upload session exceeds maximum allowed size"
				}
				needSpace := uint64(64<<20) + uint64(sess.TotalBytes+total)
				if spaceErr := CheckFreeDiskSpace(s.backend.UploadRoot(ctx), needSpace); spaceErr != nil {
					return 0, http.StatusInsufficientStorage, FormatUserError(spaceErr)
				}
				sess.Files[i].Size = total
				sess.TotalBytes += total
			}
			merged, covered := MergeUploadByteRange(sess.Files[i].Ranges, offset, newEnd)
			sess.Files[i].Ranges = merged
			sess.Files[i].ReceivedBytes = covered
			sess.Files[i].Done = sess.Files[i].Size == 0 ||
				(len(merged) == 1 && merged[0].Start == 0 && merged[0].End >= sess.Files[i].Size)
		}
		sumRecv += sess.Files[i].ReceivedBytes
	}
	if !found {
		return 0, http.StatusBadRequest, "file is not part of this upload session"
	}
	sess.ReceivedBytes = sumRecv
	if err := s.backend.SaveUploadSession(ctx, sess); err != nil {
		log.Printf("ERROR upload[%s] save chunk progress: %v", id, err)
		return 0, http.StatusInternalServerError, FormatUserError(err)
	}
	return sumRecv, 0, ""
}

func (s *Server) resolveOrAddUploadSessionFile(ctx context.Context, id string, sess *UploadSession, rel string, total int64) (*UploadSession, UploadFileEntry, int, string) {
	if fileEntry, ok := findUploadSessionFile(sess, rel); ok {
		if sess.Status == "ready" {
			unlock := LockUploadSession(id)
			if sess2, err2 := s.backend.LoadUploadSession(ctx, id); err2 == nil && sess2 != nil {
				sess2.Status = "uploading"
				_ = s.backend.SaveUploadSession(ctx, sess2)
				sess = sess2
			}
			unlock()
		}
		return sess, fileEntry, 0, ""
	}
	if sess.Status != "ready" {
		return sess, UploadFileEntry{}, http.StatusBadRequest, "file is not part of this upload session"
	}
	if total > 0 && sess.TotalBytes+total > maxUploadSessionBytes {
		return sess, UploadFileEntry{}, http.StatusRequestEntityTooLarge, "upload session exceeds maximum allowed size"
	}
	needSpace := uint64(64<<20) + uint64(sess.TotalBytes+total)
	if err := CheckFreeDiskSpace(s.backend.UploadRoot(ctx), needSpace); err != nil {
		return sess, UploadFileEntry{}, http.StatusInsufficientStorage, FormatUserError(err)
	}
	unlock := LockUploadSession(id)
	if sess2, err2 := s.backend.LoadUploadSession(ctx, id); err2 == nil && sess2 != nil {
		if _, exists := findUploadSessionFile(sess2, rel); !exists {
			sess2.Status = "uploading"
			sess2.Files = append(sess2.Files, UploadFileEntry{RelPath: rel, Size: total})
			sess2.TotalBytes += total
			_ = s.backend.SaveUploadSession(ctx, sess2)
		}
		sess = sess2
	}
	unlock()
	fileEntry, ok := findUploadSessionFile(sess, rel)
	if !ok {
		return sess, UploadFileEntry{}, http.StatusBadRequest, "file is not part of this upload session"
	}
	return sess, fileEntry, 0, ""
}

func (s *Server) handleExtractUploadSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !IsValidUploadSessionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid upload session id")
		return
	}
	unlock := LockUploadSession(id)
	sess, err := s.backend.LoadUploadSession(r.Context(), id)
	alreadyDone := err == nil && sess.Status == "done"
	if err == nil && !alreadyDone {
		sess.Status = "extracting"
		sess.Message = "Extracting archives and reading audio metadata..."
		sess.Error = ""
		_ = s.backend.SaveUploadSession(r.Context(), sess)
	}
	unlock()
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	status := http.StatusOK
	if !alreadyDone {
		s.backend.StartUploadExtract(id)
		status = http.StatusAccepted
	}

	writeJSON(w, status, sess)
}

func (s *Server) handleFingerprintUploadSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !IsValidUploadSessionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid upload session id")
		return
	}
	targetRel := strings.TrimSpace(r.URL.Query().Get("relpath"))
	unlock := LockUploadSession(id)
	sess, err := s.backend.LoadUploadSession(r.Context(), id)
	unlock()
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	sessDir := filepath.Join(s.backend.UploadRoot(r.Context()), id)
	identified := 0
	var lastErr string
	updates := make(map[string]UploadTrackPreview)
	var fpTracks []UploadTrackPreview
	for i := range sess.Tracks {
		tr := sess.Tracks[i]
		if targetRel != "" && tr.RelPath != targetRel {
			continue
		}
		fpTracks = append(fpTracks, tr)
	}
	for idx, tr := range fpTracks {
		if sb, ok := s.backend.(*StoreBackend); ok {
			sb.UpdateUploadSessionProgress(r.Context(), id, "", fmt.Sprintf("AcoustID fingerprinting (%d/%d)...", idx+1, len(fpTracks)), -1, len(sess.Tracks))
		}
		updated, ok, fErr := s.fingerprintUploadTrack(r.Context(), sessDir, tr)
		if fErr != "" {
			lastErr = fErr
			continue
		}
		if ok {
			identified++
			updates[tr.RelPath] = updated
		}
	}
	if identified > 0 {
		sess = s.applyFingerprintSessionUpdates(r.Context(), id, updates, sess)
	}
	status := http.StatusOK
	if identified == 0 && lastErr != "" {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, map[string]any{
		"identified":   identified,
		"tracks":       sess.Tracks,
		"album_groups": sess.AlbumGroups,
		"error":        lastErr,
	})
}

func (s *Server) fingerprintUploadTrack(ctx context.Context, sessDir string, tr UploadTrackPreview) (UploadTrackPreview, bool, string) {
	if domain.IsValidMBID(tr.RecordingMBID) && domain.IsValidMBID(tr.ReleaseMBID) {
		return tr, true, ""
	}
	fullPath := tr.FullPath
	if fullPath == "" {
		fullPath = s.backend.ResolveUploadTrackPath(sessDir, tr.RelPath)
	}
	if fullPath == "" {
		return tr, false, ""
	}
	matches, lErr := s.backend.LookupAcoustIDFile(ctx, fullPath)
	if lErr != nil {
		return tr, false, lErr.Error()
	}
	if len(matches) == 0 || matches[0].Score < 0.60 {
		return tr, false, ""
	}
	best := matches[0]
	if tr.RecordingMBID == "" && tr.ReleaseMBID == "" && best.RecordingMBID != "" {
		tr.RecordingMBID = best.RecordingMBID
	}
	if tr.ReleaseGroupMBID == "" && best.ReleaseGroupMBID != "" {
		tr.ReleaseGroupMBID = best.ReleaseGroupMBID
	}
	tr.AcoustIDScore = best.Score
	stem := strings.TrimSuffix(filepath.Base(tr.RelPath), filepath.Ext(tr.RelPath))
	if best.Title != "" && (tr.Title == "" || tr.Title == stem) {
		tr.Title = best.Title
	}
	if best.Artist != "" && (tr.Artist == "" || strings.EqualFold(tr.Artist, "Unknown Artist")) {
		tr.Artist = best.Artist
	}
	if best.Artist != "" && (tr.AlbumArtist == "" || strings.EqualFold(tr.AlbumArtist, "Unknown Artist")) {
		tr.AlbumArtist = best.Artist
	}
	if best.Album != "" && (tr.Album == "" || strings.EqualFold(tr.Album, "Uploaded Album") || strings.EqualFold(tr.Album, "Unknown Album")) {
		tr.Album = best.Album
	}
	return tr, true, ""
}

func (s *Server) applyFingerprintSessionUpdates(ctx context.Context, id string, updates map[string]UploadTrackPreview, fallback *UploadSession) *UploadSession {
	unlock := LockUploadSession(id)
	defer unlock()
	latest, err := s.backend.LoadUploadSession(ctx, id)
	if err != nil {
		return fallback
	}
	for i := range latest.Tracks {
		upd, ok := updates[latest.Tracks[i].RelPath]
		if !ok {
			continue
		}
		cur := &latest.Tracks[i]
		// Skip tracks whose ReleaseMBID was assigned or changed while fingerprinting ran.
		if cur.ReleaseMBID != "" && cur.ReleaseMBID != upd.ReleaseMBID {
			continue
		}
		if cur.RecordingMBID == "" && upd.RecordingMBID != "" {
			cur.RecordingMBID = upd.RecordingMBID
		}
		if cur.ReleaseGroupMBID == "" && upd.ReleaseGroupMBID != "" {
			cur.ReleaseGroupMBID = upd.ReleaseGroupMBID
		}
		if upd.AcoustIDScore > 0 {
			cur.AcoustIDScore = upd.AcoustIDScore
		}
		stem := strings.TrimSuffix(filepath.Base(cur.RelPath), filepath.Ext(cur.RelPath))
		if upd.Title != "" && (cur.Title == "" || cur.Title == stem) {
			cur.Title = upd.Title
		}
		if upd.Artist != "" && (cur.Artist == "" || strings.EqualFold(cur.Artist, "Unknown Artist")) {
			cur.Artist = upd.Artist
		}
		if upd.AlbumArtist != "" && (cur.AlbumArtist == "" || strings.EqualFold(cur.AlbumArtist, "Unknown Artist")) {
			cur.AlbumArtist = upd.AlbumArtist
		}
		if upd.Album != "" && (cur.Album == "" || strings.EqualFold(cur.Album, "Uploaded Album") || strings.EqualFold(cur.Album, "Unknown Album")) {
			cur.Album = upd.Album
		}
	}
	latest.AlbumGroups = GroupUploadTracksByAlbum(latest.Tracks)
	_ = s.backend.SaveUploadSession(ctx, latest)
	return latest
}

func (s *Server) handleImportUploadSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !IsValidUploadSessionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid upload session id")
		return
	}
	var req UploadImportRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	unlock := LockUploadSession(id)
	sess, err := s.backend.LoadUploadSession(r.Context(), id)
	if err != nil {
		unlock()
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	if sess.Status == "importing" || sess.Status == "extracting" || sess.Status == "uploading" {
		unlock()
		writeJSONError(w, http.StatusConflict, "upload session is currently "+sess.Status)
		return
	}
	alreadyDone := sess.Status == "done"
	if !alreadyDone {
		sess.Status = "importing"
		sess.Message = "Validating, tagging, and importing tracks..."
		sess.Error = ""
		_ = s.backend.SaveUploadSession(r.Context(), sess)
	}
	unlock()

	status := http.StatusOK
	if !alreadyDone {
		if req.Actor == "" {
			req.Actor = domain.ActorFromContext(r.Context())
		}
		log.Printf("upload[%s] stage=import_queued mode=%q albums=%d", id, req.Mode, len(req.Albums))
		s.backend.StartUploadImport(id, req)
		status = http.StatusAccepted
	}

	writeJSON(w, status, sess)
}

func (s *Server) handleDeleteUploadSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !IsValidUploadSessionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid upload session id")
		return
	}
	sessDir := filepath.Join(s.backend.UploadRoot(r.Context()), id)
	s.backend.CancelUploadSession(id)
	unlock := LockUploadSession(id)
	err := os.RemoveAll(sessDir)
	if sb, ok := s.backend.(*app.StoreBackend); ok {
		sb.EvictUploadSessionCache(id)
	}
	unlock()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if wantsJSON(r) || r.Method == http.MethodDelete {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	redirectWithFlash(w, r, "/import", "Session discarded")
}

func (s *Server) handleRemoveUploadAlbum(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !IsValidUploadSessionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid upload session id")
		return
	}
	var req struct {
		Key      string   `json:"key"`
		RelPaths []string `json:"relpaths"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	discarded, remaining, err := s.removeUploadAlbum(r.Context(), id, req.Key, req.RelPaths)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"discarded":        discarded,
		"remaining_albums": remaining,
		"redirect":         "/import",
	})
}

func (s *Server) removeUploadAlbum(ctx context.Context, id, key string, relpaths []string) (bool, int, error) {
	unlock := LockUploadSession(id)
	defer unlock()
	sess, err := s.backend.LoadUploadSession(ctx, id)
	if err != nil {
		return false, 0, fmt.Errorf("session not found")
	}
	removeSet := make(map[string]bool, len(relpaths))
	for _, rp := range relpaths {
		if clean := filepath.ToSlash(strings.TrimSpace(rp)); clean != "" {
			removeSet[clean] = true
		}
	}
	if len(removeSet) == 0 && key != "" {
		for _, grp := range sess.AlbumGroups {
			if grp.Key == key {
				for _, tr := range grp.Tracks {
					removeSet[filepath.ToSlash(tr.RelPath)] = true
				}
			}
		}
	}
	sessDir := filepath.Join(s.backend.UploadRoot(ctx), id)
	for rp := range removeSet {
		if full := s.backend.ResolveUploadTrackPath(sessDir, rp); full != "" {
			if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
				domain.Debugf("upload[%s] remove album track %s: %v", id, full, err)
			}
		}
	}
	var kept []UploadTrackPreview
	for _, tr := range sess.Tracks {
		if !removeSet[filepath.ToSlash(tr.RelPath)] {
			kept = append(kept, tr)
		}
	}
	sess.Tracks = kept
	sess.TotalTracks = len(kept)
	sess.AlbumGroups = GroupUploadTracksByAlbum(kept)
	if len(sess.AlbumGroups) == 0 {
		if err := os.RemoveAll(sessDir); err != nil && !os.IsNotExist(err) {
			domain.Debugf("upload[%s] remove discarded session dir %s: %v", id, sessDir, err)
		}
		if sb, ok := s.backend.(*app.StoreBackend); ok {
			sb.EvictUploadSessionCache(id)
		}
		log.Printf("upload[%s] stage=discarded: 0 albums remaining", id)
		return true, 0, nil
	}
	sess.Status = "ready"
	sess.Error = ""
	sess.Message = fmt.Sprintf("Uploaded — ready for review (%d track(s) across %d album(s))", len(sess.Tracks), len(sess.AlbumGroups))
	if err := s.backend.SaveUploadSession(ctx, sess); err != nil {
		return false, len(sess.AlbumGroups), err
	}
	log.Printf("upload[%s] stage=album_removed remaining_albums=%d", id, len(sess.AlbumGroups))
	return false, len(sess.AlbumGroups), nil
}
