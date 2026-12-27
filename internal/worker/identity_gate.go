// Package worker provides post-download embedded-tag identity verification before promotion.
package worker

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// IdentityVerdict represents IdentityVerdict data.
type IdentityVerdict string

// IdentityVerdict constants for staged audio verification.
const (
	// IdentityVerified defines the IdentityVerified constant.
	IdentityVerified   IdentityVerdict = "VERIFIED"
	IdentityConflicted IdentityVerdict = "CONFLICTED"
	IdentityAmbiguous  IdentityVerdict = "AMBIGUOUS"
)

// ErrIdentityConflict holds the ErrIdentityConflict value.
var ErrIdentityConflict = errors.New("embedded tag identity gate rejected track")

// NormalizeISRC normalizes an ISRC string for comparison (uppercase, no hyphens or spaces).
func NormalizeISRC(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	if len(s) != 12 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return ""
		}
	}
	return s
}

// ResolveISRCInRelease resolves an embedded ISRC to a unique track in rel.
// Returns false if the ISRC is invalid, off-release, or repeated/double-claimed across multiple tracks.
func ResolveISRCInRelease(rel domain.Release, rawISRC string) (domain.TrackManifest, bool) {
	want := NormalizeISRC(rawISRC)
	if want == "" {
		return domain.TrackManifest{}, false
	}
	var matched domain.TrackManifest
	count := 0
	for _, tr := range rel.Tracks {
		for _, cand := range tr.ISRCs {
			if NormalizeISRC(cand) == want {
				matched = tr
				count++
				break
			}
		}
		if count > 1 {
			return domain.TrackManifest{}, false
		}
	}
	return matched, count == 1
}

// VerifyStagedIdentity checks embedded audio tags against the target MusicBrainz release/track.
func VerifyStagedIdentity(rel domain.Release, track domain.TrackManifest, tags tagger.AudioTags) (IdentityVerdict, string) {
	if trackRT := domain.NormalizeMBID(track.ReleaseTrackMBID); trackRT != "" {
		if tagRT := domain.NormalizeMBID(tags.ReleaseTrackMBID); tagRT != "" && tagRT != trackRT {
			return IdentityConflicted, fmt.Sprintf("embedded release-track MBID %s conflicts with target %s", tagRT, trackRT)
		}
	}
	if relMBID := domain.NormalizeMBID(rel.MBID); relMBID != "" {
		if tagRelMBID := domain.NormalizeMBID(tags.ReleaseMBID); tagRelMBID != "" && tagRelMBID != relMBID {
			// Allow same release-group only if release-group matches; otherwise hard conflict.
			relRG := domain.NormalizeMBID(rel.ReleaseGroupMBID)
			tagRG := domain.NormalizeMBID(tags.ReleaseGroupMBID)
			if relRG == "" || tagRG == "" || tagRG != relRG {
				return IdentityConflicted, fmt.Sprintf("embedded release MBID %s conflicts with target %s", tagRelMBID, relMBID)
			}
		}
	}
	if v, reason, handled := verifyStagedISRC(rel, track, tags); handled {
		return v, reason
	}
	if tags.TrackNumber > 0 && track.Position > 0 && hasCollidingSiblingTitle(rel.Tracks, track) {
		if matcher.ComparePosition(track.DiscNumber, track.Position, tags.DiscNumber, tags.TrackNumber, 0) == matcher.PosDifferent {
			return IdentityConflicted, fmt.Sprintf("track position %d.%d conflicts with expected colliding-title slot %d.%d", tags.DiscNumber, tags.TrackNumber, track.DiscNumber, track.Position)
		}
	}

	tagArtist := domain.FirstNonEmpty(tags.AlbumArtist, tags.Artist)
	tagAlbum := strings.TrimSpace(tags.Album)
	tagTitle := strings.TrimSpace(tags.Title)

	if tagArtist == "" && tagAlbum == "" && tagTitle == "" {
		return IdentityVerified, "untagged audio; verified via manifest match"
	}

	targetArtist := domain.FirstNonEmpty(rel.ArtistCredit, track.ArtistCredit)
	artistMatch := strings.TrimSpace(tagArtist) == "" || strings.TrimSpace(targetArtist) == "" ||
		matcher.IsVariousArtists(targetArtist) || matcher.IsVariousArtists(tagArtist) ||
		namesCompatible(tagArtist, targetArtist) ||
		(strings.TrimSpace(track.ArtistCredit) != "" && namesCompatible(tags.Artist, track.ArtistCredit))
	albumMatch := strings.TrimSpace(tagAlbum) == "" || strings.TrimSpace(rel.Title) == "" ||
		namesCompatible(tagAlbum, rel.Title)

	if tagArtist != "" && tagAlbum != "" && !artistMatch && !albumMatch {
		return IdentityConflicted, fmt.Sprintf("embedded tags (%s — %s) conflict with target (%s — %s)", tagArtist, tagAlbum, targetArtist, rel.Title)
	}

	titleMatch := strings.TrimSpace(tagTitle) == "" || strings.TrimSpace(track.Title) == "" ||
		titleCompatible(tagTitle, track)
	if !titleMatch && (!albumMatch || tagAlbum == "") {
		return IdentityAmbiguous, fmt.Sprintf("embedded title %q does not match expected track %q", tagTitle, track.Title)
	}
	if tagAlbum != "" && !albumMatch && !titleMatch {
		return IdentityConflicted, fmt.Sprintf("embedded album %q and title %q conflict with %q / %q", tagAlbum, tagTitle, rel.Title, track.Title)
	}

	return IdentityVerified, "embedded tags verified"
}

func verifyStagedISRC(rel domain.Release, track domain.TrackManifest, tags tagger.AudioTags) (IdentityVerdict, string, bool) {
	normISRC := NormalizeISRC(tags.ISRC)
	if normISRC == "" || domain.NormalizeMBID(tags.RecordingMBID) != "" {
		return "", "", false
	}
	if resolved, ok := ResolveISRCInRelease(rel, normISRC); ok {
		if max(resolved.DiscNumber, 1) != max(track.DiscNumber, 1) || resolved.Position != track.Position {
			return IdentityConflicted, fmt.Sprintf("embedded ISRC %s belongs to track %d.%d, not %d.%d", normISRC, max(resolved.DiscNumber, 1), resolved.Position, max(track.DiscNumber, 1), track.Position), true
		}
		return IdentityVerified, "ISRC resolved to target recording on release", true
	}
	if len(track.ISRCs) > 0 {
		for _, cand := range track.ISRCs {
			if NormalizeISRC(cand) == normISRC {
				// ISRC matches this track (e.g., repeated recording on the same release); fall back to disc+track check.
				return "", "", false
			}
		}
		return IdentityConflicted, fmt.Sprintf("embedded ISRC %s does not match target track ISRCs", normISRC), true
	}
	return "", "", false
}

func namesCompatible(a, b string) bool {
	na := matcher.NormalizeText(a)
	nb := matcher.NormalizeText(b)
	if na == "" || nb == "" {
		return true
	}
	if na == nb || strings.Contains(na, nb) || strings.Contains(nb, na) {
		return true
	}
	return matcher.MatchEquivalent(a, b) || matcher.KeySimilarity(na, nb) >= 0.60
}

func titleCompatible(tagTitle string, track domain.TrackManifest) bool {
	if namesCompatible(tagTitle, track.Title) {
		return true
	}
	for _, alias := range track.Aliases {
		if namesCompatible(tagTitle, alias) {
			return true
		}
	}
	return false
}

func hasCollidingSiblingTitle(tracks []domain.TrackManifest, target domain.TrackManifest) bool {
	tgtNorm := matcher.TitleMatchText(target.Title)
	tgtRaw := strings.TrimSpace(target.Title)
	tgtDisc := max(target.DiscNumber, 1)
	for _, sibling := range tracks {
		sibDisc := max(sibling.DiscNumber, 1)
		if sibDisc == tgtDisc && sibling.Position == target.Position {
			continue
		}
		if tgtNorm != "" && matcher.TitleMatchText(sibling.Title) == tgtNorm {
			return true
		}
		if tgtNorm == "" && tgtRaw != "" && matcher.TitleMatchText(sibling.Title) == "" {
			return true
		}
	}
	return false
}
