package web

import "strings"

// ThemeTokenKeys defines the canonical CSS custom property schema supported by
// built-in presets, custom JSON theme imports, and per-user DB preference sync.
var ThemeTokenKeys = []string{
	"--bg",
	"--fg",
	"--muted",
	"--card",
	"--sidebar",
	"--border",
	"--accent",
	"--danger",
	"--ok",
	"--warn",
}

// ThemePreset describes a curated built-in theme preset.
type ThemePreset struct {
	Key    string            `json:"key"`
	Label  string            `json:"label"`
	Mode   string            `json:"mode"` // "any", "dark", or "light"
	Tokens map[string]string `json:"tokens,omitempty"`
}

var builtinThemePresets = []ThemePreset{
	{
		Key:   "default",
		Label: "Default",
		Mode:  "any",
	},
	{
		Key:   "nord",
		Label: "Nord (Dark)",
		Mode:  "dark",
		Tokens: map[string]string{
			"--bg":      "#2e3440",
			"--fg":      "#eceff4",
			"--muted":   "#d8dee9",
			"--card":    "#3b4252",
			"--sidebar": "#272c36",
			"--border":  "#4c566a",
			"--accent":  "#88c0d0",
			"--danger":  "#bf616a",
			"--ok":      "#a3be8c",
			"--warn":    "#ebcb8b",
		},
	},
	{
		Key:   "catppuccin-mocha",
		Label: "Catppuccin Mocha",
		Mode:  "dark",
		Tokens: map[string]string{
			"--bg":      "#1e1e2e",
			"--fg":      "#cdd6f4",
			"--muted":   "#a6adc8",
			"--card":    "#262637",
			"--sidebar": "#181825",
			"--border":  "#45475a",
			"--accent":  "#cba6f7",
			"--danger":  "#f38ba8",
			"--ok":      "#a6e3a1",
			"--warn":    "#f9e2af",
		},
	},
	{
		Key:   "catppuccin-latte",
		Label: "Catppuccin Latte",
		Mode:  "light",
		Tokens: map[string]string{
			"--bg":      "#eff1f5",
			"--fg":      "#4c4f69",
			"--muted":   "#6c6f85",
			"--card":    "#ffffff",
			"--sidebar": "#e6e9ef",
			"--border":  "#bcc0cc",
			"--accent":  "#1e66f5",
			"--danger":  "#d20f39",
			"--ok":      "#40a02b",
			"--warn":    "#df8e1d",
		},
	},
	{
		Key:   "solarized-dark",
		Label: "Solarized Dark",
		Mode:  "dark",
		Tokens: map[string]string{
			"--bg":      "#002b36",
			"--fg":      "#93a1a1",
			"--muted":   "#657b83",
			"--card":    "#073642",
			"--sidebar": "#00212b",
			"--border":  "#1f4d59",
			"--accent":  "#268bd2",
			"--danger":  "#dc322f",
			"--ok":      "#859900",
			"--warn":    "#b58900",
		},
	},
	{
		Key:   "solarized-light",
		Label: "Solarized Light",
		Mode:  "light",
		Tokens: map[string]string{
			"--bg":      "#fdf6e3",
			"--fg":      "#586e75",
			"--muted":   "#657b83",
			"--card":    "#ffffff",
			"--sidebar": "#eee8d5",
			"--border":  "#d6ceb8",
			"--accent":  "#268bd2",
			"--danger":  "#dc322f",
			"--ok":      "#859900",
			"--warn":    "#b58900",
		},
	},
	{
		Key:   "high-contrast-dark",
		Label: "High Contrast Dark",
		Mode:  "dark",
		Tokens: map[string]string{
			"--bg":      "#000000",
			"--fg":      "#ffffff",
			"--muted":   "#d4d4d8",
			"--card":    "#0a0a0a",
			"--sidebar": "#050505",
			"--border":  "#ffffff",
			"--accent":  "#38bdf8",
			"--danger":  "#ff5c5c",
			"--ok":      "#4ade80",
			"--warn":    "#facc15",
		},
	},
	{
		Key:   "high-contrast-light",
		Label: "High Contrast Light",
		Mode:  "light",
		Tokens: map[string]string{
			"--bg":      "#ffffff",
			"--fg":      "#000000",
			"--muted":   "#27272a",
			"--card":    "#ffffff",
			"--sidebar": "#f4f4f5",
			"--border":  "#000000",
			"--accent":  "#0044cc",
			"--danger":  "#b91c1c",
			"--ok":      "#15803d",
			"--warn":    "#a16207",
		},
	},
}

// BuiltinThemePresets returns a copy of all curated built-in theme presets.
func BuiltinThemePresets() []ThemePreset {
	out := make([]ThemePreset, len(builtinThemePresets))
	copy(out, builtinThemePresets)
	return out
}

// LookupThemePreset returns the built-in preset for key, if found.
func LookupThemePreset(key string) (ThemePreset, bool) {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, p := range builtinThemePresets {
		if p.Key == k {
			return p, true
		}
	}
	return ThemePreset{}, false
}

// IsValidThemePreset reports whether key is a known built-in preset or "custom".
func IsValidThemePreset(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "custom" {
		return true
	}
	_, ok := LookupThemePreset(k)
	return ok
}
