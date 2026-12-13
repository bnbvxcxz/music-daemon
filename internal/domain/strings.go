package domain

import "strings"

// FirstNonEmpty returns the first value in vals with non-empty trimmed content,
// or an empty string if all values are blank.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// ContainsFold reports whether list contains target under trimmed case-insensitive comparison.
func ContainsFold(list []string, target string) bool {
	trimmedTarget := strings.TrimSpace(target)
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), trimmedTarget) {
			return true
		}
	}
	return false
}
