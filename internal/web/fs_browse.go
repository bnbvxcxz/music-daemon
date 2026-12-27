// Package web provides filesystem browsing and directory writeability validation for /settings and /setup.
package web

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"golang.org/x/sys/unix"
)

// ErrInvalidDirectoryConfig holds the ErrInvalidDirectoryConfig value.
var ErrInvalidDirectoryConfig = app.ErrInvalidDirectoryConfig

type fsBrowseEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

type fsQuickJump struct {
	Label    string `json:"label"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
}

type fsBrowseResponse struct {
	Path       string          `json:"path"`
	Parent     string          `json:"parent"`
	Writable   bool            `json:"writable"`
	Entries    []fsBrowseEntry `json:"entries"`
	QuickJumps []fsQuickJump   `json:"quick_jumps"`
}

func validateDirectoryConfig(cfg DirectoryConfig) error { return app.ValidateDirectoryConfig(cfg) }

func isDirWritable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	return unix.Access(path, unix.W_OK) == nil
}

func detectMountQuickJumps(extraRoots []string) []fsQuickJump {
	seen := make(map[string]bool)
	var out []fsQuickJump
	add := func(label, path string) {
		clean := filepath.Clean(strings.TrimSpace(path))
		if clean == "" || clean == "." || seen[clean] {
			return
		}
		info, err := os.Stat(clean)
		if err != nil || !info.IsDir() {
			return
		}
		seen[clean] = true
		if label == "" {
			label = clean
		}
		out = append(out, fsQuickJump{
			Label:    label,
			Path:     clean,
			Writable: isDirWritable(clean),
		})
	}

	for _, r := range extraRoots {
		add(r, r)
	}
	for _, c := range []string{"/music", "/staging", "/downloads", "/mnt", "/media"} {
		add(c, c)
	}
	return out
}

func (s *Server) allowedBrowseRoots() ([]string, []string) {
	var rawRoots []string
	if s.guard != nil {
		wRoots, rRoots := s.guard.Roots()
		rawRoots = append(rawRoots, wRoots...)
		rawRoots = append(rawRoots, rRoots...)
	}
	var allowed []string
	seen := make(map[string]bool)
	addRoot := func(p string) {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." || clean == "/" {
			return
		}
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			clean = resolved
		}
		if !seen[clean] {
			seen[clean] = true
			allowed = append(allowed, clean)
		}
	}
	for _, r := range rawRoots {
		addRoot(r)
	}
	for _, c := range []string{"/music", "/staging", "/downloads", "/mnt", "/media"} {
		addRoot(c)
	}
	return allowed, rawRoots
}

func isWithinAllowedBrowseRoots(realPath string, allowedRoots []string) bool {
	for _, root := range allowedRoots {
		if realPath == root {
			return true
		}
		rel, err := filepath.Rel(root, realPath)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func hasDotDotSegment(raw string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(raw), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func (s *Server) handleFSBrowse(w http.ResponseWriter, r *http.Request) {
	allowedRoots, extraRoots := s.allowedBrowseRoots()
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		for _, r := range allowedRoots {
			if info, err := os.Stat(r); err == nil && info.IsDir() {
				raw = r
				break
			}
		}
		if raw == "" {
			http.Error(w, "no configured browse roots available", http.StatusForbidden)
			return
		}
	}
	if hasDotDotSegment(raw) {
		http.Error(w, "invalid path traversal", http.StatusBadRequest)
		return
	}
	clean := filepath.Clean(raw)
	if !filepath.IsAbs(clean) {
		http.Error(w, "path must be absolute", http.StatusBadRequest)
		return
	}
	realClean, err := filepath.EvalSymlinks(clean)
	if err != nil {
		writeUserError(w, http.StatusNotFound, err)
		return
	}
	if !isWithinAllowedBrowseRoots(realClean, allowedRoots) {
		http.Error(w, "path is outside allowed browse roots", http.StatusForbidden)
		return
	}
	info, err := os.Stat(realClean)
	if err != nil {
		writeUserError(w, http.StatusNotFound, err)
		return
	}
	if !info.IsDir() {
		http.Error(w, "path is not a directory", http.StatusBadRequest)
		return
	}

	dirEntries, err := os.ReadDir(realClean)
	if err != nil {
		writeUserError(w, http.StatusForbidden, err)
		return
	}

	const maxBrowseEntries = 500
	entries := make([]fsBrowseEntry, 0, min(len(dirEntries), maxBrowseEntries))
	seenReal := map[string]bool{realClean: true}
	for _, de := range dirEntries {
		if len(entries) >= maxBrowseEntries {
			break
		}
		full := filepath.Join(realClean, de.Name())
		realFull, rErr := filepath.EvalSymlinks(full)
		if rErr != nil {
			continue
		}
		if !isWithinAllowedBrowseRoots(realFull, allowedRoots) {
			continue
		}
		st, sErr := os.Stat(realFull)
		if sErr != nil || !st.IsDir() {
			continue
		}
		if seenReal[realFull] {
			continue
		}
		seenReal[realFull] = true
		entries = append(entries, fsBrowseEntry{
			Name:     de.Name(),
			Path:     full,
			Writable: isDirWritable(realFull),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	parent := filepath.Dir(realClean)
	if realClean == "/" || !isWithinAllowedBrowseRoots(parent, allowedRoots) {
		parent = realClean
	}

	writeJSON(w, http.StatusOK, fsBrowseResponse{
		Path:       realClean,
		Parent:     parent,
		Writable:   isDirWritable(realClean),
		Entries:    entries,
		QuickJumps: detectMountQuickJumps(extraRoots),
	})
}
