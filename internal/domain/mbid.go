// Package domain defines pure music-acquisition types and MusicBrainz identity rules
// with zero database, HTTP, or filesystem dependencies.
package domain

import (
	"errors"
	"regexp"
	"strings"
)

// VariousArtistsMBID is the canonical MusicBrainz UUID for compilation "Various Artists".
const VariousArtistsMBID = "89ad4ac3-39f7-470e-963a-56509c546377"

// ErrInvalidMBID indicates a string is not a valid 36-character MusicBrainz UUID.
var ErrInvalidMBID = errors.New("invalid MusicBrainz UUID")

var mbidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// NormalizeMBID trims whitespace and lowercases a MusicBrainz UUID for canonical comparisons.
func NormalizeMBID(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// IsValidMBID reports whether raw matches the canonical 8-4-4-4-12 hex UUID format.
func IsValidMBID(raw string) bool {
	return mbidPattern.MatchString(strings.TrimSpace(raw))
}

// ValidateMBID normalizes raw and returns an error if it is not a valid MusicBrainz UUID.
func ValidateMBID(raw string) (string, error) {
	norm := NormalizeMBID(raw)
	if !mbidPattern.MatchString(norm) {
		return "", ErrInvalidMBID
	}
	return norm, nil
}

// MBIDKind identifies the MusicBrainz entity role of a UUID.
type MBIDKind string

// Supported MusicBrainz entity kinds.
const (
	MBIDKindArtist       MBIDKind = "artist"
	MBIDKindReleaseGroup MBIDKind = "release_group"
	MBIDKindRelease      MBIDKind = "release"
	MBIDKindRecording    MBIDKind = "recording"
	MBIDKindReleaseTrack MBIDKind = "release_track"
)

// TypedMBID pairs a MusicBrainz entity kind with a validated lowercase UUID.
type TypedMBID struct {
	Kind MBIDKind
	MBID string
}

// Valid reports whether t has a known kind and a valid UUID.
func (t TypedMBID) Valid() bool {
	if !IsValidMBID(t.MBID) {
		return false
	}
	switch t.Kind {
	case MBIDKindArtist, MBIDKindReleaseGroup, MBIDKindRelease, MBIDKindRecording, MBIDKindReleaseTrack:
		return true
	default:
		return false
	}
}

// URLPath returns the canonical UI route path for artist, release-group, and release entities.
func (t TypedMBID) URLPath() string {
	norm := NormalizeMBID(t.MBID)
	if !IsValidMBID(norm) {
		return ""
	}
	switch t.Kind {
	case MBIDKindArtist:
		return "/artists/mbz/" + norm
	case MBIDKindReleaseGroup:
		return "/release-groups/mbz/" + norm
	case MBIDKindRelease:
		return "/releases/mbz/" + norm
	default:
		return ""
	}
}

// ParseTypedMBID parses MusicBrainz URLs or "kind:uuid" prefixed strings into a TypedMBID.
func ParseTypedMBID(raw string) (TypedMBID, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return TypedMBID{}, false
	}
	lower := strings.ToLower(s)
	// Strip query/fragment if a full MusicBrainz URL was pasted.
	if idx := strings.IndexAny(lower, "?#"); idx >= 0 {
		s = s[:idx]
		lower = lower[:idx]
	}
	if strings.Contains(lower, "musicbrainz.org/") {
		parts := strings.Split(strings.Trim(s, "/"), "/")
		for i := len(parts) - 1; i >= 1; i-- {
			if IsValidMBID(parts[i]) {
				if kind, ok := parseMBIDKindToken(parts[i-1]); ok {
					return TypedMBID{Kind: kind, MBID: NormalizeMBID(parts[i])}, true
				}
			}
		}
		return TypedMBID{}, false
	}
	if colon := strings.IndexByte(s, ':'); colon > 0 {
		prefix := s[:colon]
		rest := strings.TrimSpace(s[colon+1:])
		if kind, ok := parseMBIDKindToken(prefix); ok && IsValidMBID(rest) {
			return TypedMBID{Kind: kind, MBID: NormalizeMBID(rest)}, true
		}
	}
	return TypedMBID{}, false
}

func parseMBIDKindToken(raw string) (MBIDKind, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "artist", "artists", "ar":
		return MBIDKindArtist, true
	case "release-group", "release_group", "releasegroup", "rg":
		return MBIDKindReleaseGroup, true
	case "release", "releases", "rel":
		return MBIDKindRelease, true
	case "recording", "recordings", "rec":
		return MBIDKindRecording, true
	case "track", "release-track", "release_track":
		return MBIDKindReleaseTrack, true
	default:
		return "", false
	}
}
