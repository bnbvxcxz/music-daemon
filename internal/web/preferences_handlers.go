package web

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

var themeColorRe = regexp.MustCompile(`^(?:#(?:[0-9a-fA-F]{3,4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})|(?:rgb|hsl)a?\(\s*[0-9.%\s,/+-]+\))$`)

func sanitizeThemeCustom(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(ThemeTokenKeys))
	for _, k := range ThemeTokenKeys {
		allowed[k] = true
	}
	out := make(map[string]string)
	for k, v := range in {
		if !allowed[k] {
			continue
		}
		trimmed := strings.TrimSpace(v)
		if trimmed != "" && themeColorRe.MatchString(trimmed) {
			out[k] = trimmed
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeUserPreferences(in UserPreferences) UserPreferences {
	out := UserPreferences{}
	switch strings.ToLower(strings.TrimSpace(in.ThemeMode)) {
	case "system", "dark", "light":
		out.ThemeMode = strings.ToLower(strings.TrimSpace(in.ThemeMode))
	}
	if preset := strings.ToLower(strings.TrimSpace(in.ThemePreset)); preset != "" && IsValidThemePreset(preset) {
		out.ThemePreset = preset
	}
	out.ThemeCustom = sanitizeThemeCustom(in.ThemeCustom)
	switch strings.ToLower(strings.TrimSpace(in.Density)) {
	case "compact", "comfortable":
		out.Density = strings.ToLower(strings.TrimSpace(in.Density))
	}
	switch strings.ToLower(strings.TrimSpace(in.LibraryView)) {
	case "grid", "list":
		out.LibraryView = strings.ToLower(strings.TrimSpace(in.LibraryView))
	}
	switch strings.ToLower(strings.TrimSpace(in.LibraryDir)) {
	case "asc", "desc":
		out.LibraryDir = strings.ToLower(strings.TrimSpace(in.LibraryDir))
	}
	if tab := strings.ToLower(strings.TrimSpace(in.LibraryTab)); tab != "" && len(tab) <= 32 {
		out.LibraryTab = tab
	}
	if sortKey := strings.ToLower(strings.TrimSpace(in.LibrarySort)); sortKey != "" && len(sortKey) <= 32 {
		out.LibrarySort = sortKey
	}
	switch strings.ToLower(strings.TrimSpace(in.SearchScope)) {
	case "local", "mbz":
		out.SearchScope = strings.ToLower(strings.TrimSpace(in.SearchScope))
	}
	return out
}

func mergeUserPreferences(base, patch UserPreferences) UserPreferences {
	out := base
	if patch.ThemeMode != "" {
		out.ThemeMode = patch.ThemeMode
	}
	if patch.ThemePreset != "" {
		out.ThemePreset = patch.ThemePreset
	}
	if len(patch.ThemeCustom) > 0 {
		out.ThemeCustom = patch.ThemeCustom
	}
	if patch.Density != "" {
		out.Density = patch.Density
	}
	if patch.LibraryView != "" {
		out.LibraryView = patch.LibraryView
	}
	if patch.LibraryDir != "" {
		out.LibraryDir = patch.LibraryDir
	}
	if patch.LibraryTab != "" {
		out.LibraryTab = patch.LibraryTab
	}
	if patch.LibrarySort != "" {
		out.LibrarySort = patch.LibrarySort
	}
	if patch.SearchScope != "" {
		out.SearchScope = patch.SearchScope
	}
	return out
}

func (s *Server) activeAuthUsername(_ *http.Request) string {
	return ""
}

func (s *Server) hydrateUserPreferences(_ *http.Request, _ map[string]any) {
}

func (s *Server) handleGetUserPreferences(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
		"preferences":   UserPreferences{},
	})
}

func (s *Server) handleSaveUserPreferences(w http.ResponseWriter, r *http.Request) {
	var raw UserPreferences
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&raw); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid preferences payload")
		return
	}
	_ = sanitizeUserPreferences(raw)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
		"saved":         false,
	})
}
