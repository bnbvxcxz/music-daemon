package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func (s *Server) handleExportBackup(w http.ResponseWriter, r *http.Request) {
	snap, err := s.backend.ExportBackup(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="music-daemon-backup.json"`)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleImportBackup(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 20<<20)
	var body []byte
	var err error
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			http.Error(w, "invalid multipart backup", http.StatusBadRequest)
			return
		}
		f, _, err := r.FormFile("backup_file")
		if err != nil {
			http.Error(w, "backup_file is required", http.StatusBadRequest)
			return
		}
		defer f.Close()
		body, err = io.ReadAll(io.LimitReader(f, 16<<20))
		if err != nil {
			http.Error(w, "failed reading backup file", http.StatusBadRequest)
			return
		}
	} else {
		body, err = io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if err != nil {
			http.Error(w, "failed reading backup payload", http.StatusBadRequest)
			return
		}
	}
	if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
		gz, gErr := gzip.NewReader(bytes.NewReader(body))
		if gErr != nil {
			http.Error(w, "invalid gzip backup: "+gErr.Error(), http.StatusBadRequest)
			return
		}
		decompressed, rErr := io.ReadAll(io.LimitReader(gz, 16<<20))
		_ = gz.Close()
		if rErr != nil {
			http.Error(w, "failed reading gzip backup: "+rErr.Error(), http.StatusBadRequest)
			return
		}
		body = decompressed
	}
	var snap BackupSnapshot
	if err := json.Unmarshal(body, &snap); err != nil {
		http.Error(w, "invalid JSON backup: "+err.Error(), http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("dry_run") == "1" || r.FormValue("dry_run") == "1" {
		prev := &BackupPreview{
			Artists: len(snap.Artists),
			Wanted:  len(snap.Wanted),
			HasSettings: snap.PathRules.StandardTemplate != "" ||
				snap.DefaultRule.Scope != "" ||
				snap.SleepConfig != nil ||
				snap.HygieneConfig != nil ||
				snap.ReleasePrefs != nil ||
				snap.UpgradePolicy != nil ||
				snap.LyricsConfig != nil ||
				snap.CoverArt != nil ||
				snap.DailyBackup != nil ||
				len(snap.Presets) > 0 ||
				len(snap.ImportLists) > 0,
			HasDirs:    snap.Directories != nil && (strings.TrimSpace(snap.Directories.MusicRoot) != "" || strings.TrimSpace(snap.Directories.StagingRoot) != ""),
			ExportedAt: snap.ExportedAt,
		}
		if wantsJSON(r) {
			writeJSON(w, http.StatusOK, prev)
			return
		}
		view, err := s.backend.GetSettings(r.Context())
		if err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
		view.RestorePreview = prev
		view.Message = "Backup restore dry-run preview (no changes applied)"
		s.renderSettingsPage(w, r, "backup", view)
		return
	}
	if err := s.backend.ImportBackup(r.Context(), snap); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "restored", "artists": len(snap.Artists)})
		return
	}
	redirectWithFlash(w, r, "/settings?tab=backup", "Backup restored")
}

func (s *Server) handleExportM3U(w http.ResponseWriter, r *http.Request) {
	smart := strings.TrimSpace(r.URL.Query().Get("smart"))
	if smart == "" {
		smart = strings.TrimSpace(r.URL.Query().Get("view"))
	}
	if r.URL.Query().Get("track_ids") != "" || r.URL.Query().Get("album_ids") != "" {
		parseCSV := func(raw string) []int64 {
			var out []int64
			for _, part := range strings.Split(raw, ",") {
				if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && id > 0 {
					out = append(out, id)
				}
			}
			return out
		}
		m3u, err := s.backend.ExportMultiM3U(r.Context(), parseCSV(r.URL.Query().Get("track_ids")), domain.NewTrackAlbumRefs(parseCSV(r.URL.Query().Get("album_ids"))))
		if err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="selection.m3u"`)
		_, _ = w.Write([]byte(m3u))
		return
	}
	if rel := strings.TrimSpace(r.URL.Query().Get("release_mbid")); rel != "" {
		smart = "release:" + rel
	} else if tid := strings.TrimSpace(r.URL.Query().Get("track_id")); tid != "" {
		smart = "local:" + tid
	}
	if streamer, ok := s.backend.(interface {
		StreamPlaylistM3U(context.Context, string, io.Writer) error
	}); ok {
		w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="library.m3u"`)
		_ = streamer.StreamPlaylistM3U(r.Context(), smart, w)
		return
	}
	m3u, err := s.backend.ExportPlaylistM3U(r.Context(), smart)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="library.m3u"`)
	_, _ = w.Write([]byte(m3u))
}

func (s *Server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	if streamer, ok := s.backend.(interface {
		StreamInventoryCSV(context.Context, io.Writer) error
	}); ok {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="library.csv"`)
		_ = streamer.StreamInventoryCSV(r.Context(), w)
		return
	}
	csvData, err := s.backend.ExportInventoryCSV(r.Context())
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="library.csv"`)
	_, _ = w.Write([]byte(csvData))
}

func (s *Server) handleSaveDailyBackup(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeUserError(w, http.StatusBadRequest, err)
		return
	}
	retain, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("retain_count")))
	if retain <= 0 {
		retain = 7
	}
	cfg := worker.DailyBackupConfig{
		Enabled:     r.FormValue("daily_backup_enabled") == "1",
		RetainCount: min(retain, 90),
	}
	if saver, ok := s.backend.(interface {
		SaveDailyBackupConfig(context.Context, worker.DailyBackupConfig) error
	}); ok {
		if err := saver.SaveDailyBackupConfig(r.Context(), cfg); err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
	}
	redirectWithFlash(w, r, "/settings?tab=backup", "Daily backup settings saved")
}
