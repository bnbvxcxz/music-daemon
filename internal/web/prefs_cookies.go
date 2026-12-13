package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
)

const (
	cookieLibraryPrefs         = "md_library_prefs"
	cookieLogsPrefs            = "md_logs_prefs"
	cookieArtistsPrefs         = "md_artists_prefs"
	cookieSearchScope          = "md_search_scope"
	cookieSlskdThrottleDismiss = "md_slskd_throttle_dismissed"
	cookieTimezone             = "md_tz"
	prefsCookieMaxAge          = 86400 * 30
)

type libraryPrefs struct {
	Tab        string `json:"tab,omitempty"`
	Sort       string `json:"sort,omitempty"`
	Dir        string `json:"dir,omitempty"`
	Genre      string `json:"genre,omitempty"`
	Density    string `json:"density,omitempty"`
	AlbumView  string `json:"album_view,omitempty"`
	GroupByRG  *bool  `json:"group_rg,omitempty"`
	ArtistMode string `json:"artist_mode,omitempty"`
}

type logsPrefs struct {
	Level  string `json:"level,omitempty"`
	Query  string `json:"q,omitempty"`
	Paused bool   `json:"paused,omitempty"`
}

type artistsPrefs struct {
	View    string `json:"view,omitempty"`
	CalType string `json:"cal_type,omitempty"`
	Filter  string `json:"filter,omitempty"`
}

func readJSONCookie(r *http.Request, name string, dst any) bool {
	if r == nil {
		return false
	}
	c, err := r.Cookie(name)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return false
	}
	raw, err := url.QueryUnescape(c.Value)
	if err != nil {
		raw = c.Value
	}
	return json.Unmarshal([]byte(raw), dst) == nil
}

func setJSONCookie(w http.ResponseWriter, name string, val any, maxAge int) {
	if w == nil {
		return
	}
	b, err := json.Marshal(val)
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    url.QueryEscape(string(b)),
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
	})
}

func hasCookieFlag(r *http.Request, name string) bool {
	if r == nil {
		return false
	}
	c, err := r.Cookie(name)
	return err == nil && strings.TrimSpace(c.Value) == "1"
}

func resolveSearchScopeFromRequest(r *http.Request) string {
	if r != nil {
		if q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope"))); q == "local" || q == "remote" {
			return q
		}
		if c, err := r.Cookie(cookieSearchScope); err == nil {
			if v := strings.ToLower(strings.TrimSpace(c.Value)); v == "local" || v == "remote" {
				return v
			}
		}
	}
	return "local"
}

func resolveRequestLocation(r *http.Request) *time.Location {
	if r == nil {
		return time.UTC
	}
	c, err := r.Cookie(cookieTimezone)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return time.UTC
	}
	tz, err := url.QueryUnescape(c.Value)
	if err != nil {
		tz = c.Value
	}
	tz = strings.TrimSpace(tz)
	if tz == "" || len(tz) > 64 {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		return time.UTC
	}
	return loc
}

func withRequestLocation(ctx context.Context, loc *time.Location) context.Context {
	return app.WithRequestLocation(ctx, loc)
}

func locationFromContext(ctx context.Context) *time.Location {
	return app.LocationFromContext(ctx)
}

func formatTimeInCtx(ctx context.Context, t time.Time, layout string) string {
	return app.FormatTimeInCtx(ctx, t, layout)
}

func setHXToastHeader(w http.ResponseWriter, msg string, isErr bool, extra map[string]any) {
	if w == nil {
		return
	}
	payload := map[string]any{
		"showToast": map[string]any{
			"message": msg,
			"error":   isErr,
		},
	}
	for k, v := range extra {
		payload[k] = v
	}
	if b, err := json.Marshal(payload); err == nil {
		w.Header().Set("HX-Trigger", string(b))
	}
}
