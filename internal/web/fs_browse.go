// Package web provides filesystem browsing and directory writeability validation for /settings and /setup.
package web

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/app"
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
	rs := ProbeRootStatus(path, "rw")
	return rs.Exists && rs.Writable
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
			Label: label,
			Path:  clean,
		})
	}

	add("/", "/")
	for _, r := range extraRoots {
		add(r, r)
	}
	for _, c := range []string{"/music", "/staging", "/downloads", "/mnt", "/media"} {
		add(c, c)
	}

	if f, err := os.Open("/proc/mounts"); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		skipFS := map[string]bool{
			"proc": true, "sysfs": true, "devpts": true, "devtmpfs": true,
			"cgroup": true, "cgroup2": true, "pstore": true, "bpf": true,
			"securityfs": true, "debugfs": true, "tracefs": true, "hugetlbfs": true,
			"mqueue": true, "fusectl": true, "configfs": true, "ramfs": true,
			"autofs": true, "rpc_pipefs": true, "nsfs": true,
		}
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 3 {
				continue
			}
			mp, fstype := fields[1], fields[2]
			if skipFS[fstype] || strings.HasPrefix(mp, "/proc") || strings.HasPrefix(mp, "/sys") || strings.HasPrefix(mp, "/dev") {
				continue
			}
			if fstype == "tmpfs" && !strings.HasPrefix(mp, "/tmp") && !strings.HasPrefix(mp, "/staging") && !strings.HasPrefix(mp, "/downloads") {
				continue
			}
			add(mp, mp)
		}
	}
	return out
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
	raw := strings.TrimSpace(r.URL.Query().Get("path"))
	if raw == "" {
		raw = "/"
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
	info, err := os.Stat(clean)
	if err != nil {
		writeUserError(w, http.StatusNotFound, err)
		return
	}
	if !info.IsDir() {
		http.Error(w, "path is not a directory", http.StatusBadRequest)
		return
	}

	dirEntries, err := os.ReadDir(clean)
	if err != nil {
		writeUserError(w, http.StatusForbidden, err)
		return
	}

	const maxBrowseEntries = 500
	entries := make([]fsBrowseEntry, 0, min(len(dirEntries), maxBrowseEntries))
	seenReal := make(map[string]bool)
	if realClean, rErr := filepath.EvalSymlinks(clean); rErr == nil {
		seenReal[realClean] = true
	}
	for _, de := range dirEntries {
		if len(entries) >= maxBrowseEntries {
			break
		}
		if de.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !de.IsDir() {
			continue
		}
		full := filepath.Join(clean, de.Name())
		if realFull, rErr := filepath.EvalSymlinks(full); rErr == nil {
			if seenReal[realFull] {
				continue
			}
			seenReal[realFull] = true
		}
		entries = append(entries, fsBrowseEntry{
			Name: de.Name(),
			Path: full,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	parent := filepath.Dir(clean)
	if clean == "/" {
		parent = "/"
	}

	var extraRoots []string
	if s.guard != nil {
		wRoots, rRoots := s.guard.Roots()
		extraRoots = append(extraRoots, wRoots...)
		extraRoots = append(extraRoots, rRoots...)
	}

	writeJSON(w, http.StatusOK, fsBrowseResponse{
		Path:       clean,
		Parent:     parent,
		Writable:   isDirWritable(clean),
		Entries:    entries,
		QuickJumps: detectMountQuickJumps(extraRoots),
	})
}
