package ytdlp

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

var (
	ytMusicVideoRe  = regexp.MustCompile(`(?i)\b(?:official\s+music\s+video|music\s+video|official\s+video|video\s+clip|clip\s+officiel|mv)\b`)
	ytLyricOrVisRe  = regexp.MustCompile(`(?i)\b(?:lyric\s+video|lyrics|visualizer|visualiser|official\s+audio|audio)\b`)
	ytUnlistedRe    = regexp.MustCompile(`(?i)\b(?:concept|reworked|rework|fan\s*edit|unofficial|bootleg|mashup|8d|slowed|sped\s+up|nightcore)\b`)
	ytCornerTitleRe = regexp.MustCompile(`^\s*(.+?)\s*「([^」]+)」`)
	ytChanSuffixRe  = regexp.MustCompile(`(?i)\s*(?:-\s*topic|\s*vevo|\s+official(?:\s+channel)?|\s+music)\s*$`)
)

// IsStructuredSongResult reports whether r carries structured YouTube Music song metadata.
func IsStructuredSongResult(r SearchResult) bool {
	if strings.TrimSpace(r.Track) == "" {
		return false
	}
	if strings.TrimSpace(r.Artist) != "" || strings.TrimSpace(r.Album) != "" {
		return true
	}
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(r.EffectiveArtist())), " - topic")
}

// NormalizeChannelArtist strips standard YouTube artist channel suffixes
// ("- Topic", "VEVO", "Official", "Official Channel", "Music").
func NormalizeChannelArtist(channel string) string {
	s := strings.TrimSpace(channel)
	for {
		next := strings.TrimSpace(ytChanSuffixRe.ReplaceAllString(s, ""))
		if next == s || next == "" {
			break
		}
		s = next
	}
	return s
}

// ParseYouTubeTitle parses common YouTube upload title formats:
// "Artist - Title", "Artist「Title」", and optional trailing " | Album".
func ParseYouTubeTitle(raw string) (artist, title, album string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", ""
	}
	if idx := strings.LastIndex(s, " | "); idx > 0 {
		tail := strings.TrimSpace(s[idx+3:])
		s = strings.TrimSpace(s[:idx])
		if tail != "" && !ytLyricOrVisRe.MatchString(tail) && !ytMusicVideoRe.MatchString(tail) {
			album = tail
		}
	}
	if m := ytCornerTitleRe.FindStringSubmatch(s); len(m) == 3 {
		return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), album
	}
	for _, sep := range []string{" - ", " – ", " — "} {
		if idx := strings.Index(s, sep); idx > 0 {
			left := strings.TrimSpace(s[:idx])
			right := strings.TrimSpace(s[idx+len(sep):])
			if left != "" && right != "" {
				return left, right, album
			}
		}
	}
	return "", s, album
}

// VerifyIdentity verifies a downloaded yt-dlp SearchResult against the requested track,
// distinguishing YouTube Music song results from regular video uploads.
func VerifyIdentity(r SearchResult, req matcher.TrackRequest) error {
	reqTitle := strings.TrimSpace(req.Title)
	if reqTitle == "" || (strings.TrimSpace(r.Title) == "" && strings.TrimSpace(r.Track) == "") {
		return nil
	}
	if matcher.IsYouTubeNoiseTitle(r.Title, reqTitle) {
		return fmt.Errorf("youtube upload title %q matches non-song noise filter", r.Title)
	}

	artists := make([]string, 0, len(req.Artists)+len(req.ArtistAliases))
	artists = append(artists, req.Artists...)
	artists = append(artists, req.ArtistAliases...)

	if IsStructuredSongResult(r) {
		if !ytTitleExactOrCoreMatch(r.Track, reqTitle) {
			return fmt.Errorf("youtube music track %q does not match requested %q", r.Track, reqTitle)
		}
		songArtist := strings.TrimSpace(r.Artist)
		if songArtist == "" {
			songArtist = NormalizeChannelArtist(r.EffectiveArtist())
		}
		if len(artists) > 0 && songArtist != "" && !ytAnyArtistMatches(songArtist, artists) {
			return fmt.Errorf("youtube music artist %q does not match requested %v", songArtist, req.Artists)
		}
		return nil
	}

	// Regular video upload: reject music videos unless it's a lyric video or visualizer.
	rawTitle := strings.TrimSpace(r.Title)
	if ytMusicVideoRe.MatchString(rawTitle) && !ytMusicVideoRe.MatchString(reqTitle) && !ytLyricOrVisRe.MatchString(rawTitle) {
		return fmt.Errorf("rejected music video upload %q", rawTitle)
	}
	// Block unlisted edits (e.g. "Concept", "Reworked") unless requested.
	if ytUnlistedRe.MatchString(rawTitle) && !ytUnlistedRe.MatchString(reqTitle) {
		return fmt.Errorf("rejected unlisted edit upload %q", rawTitle)
	}

	parsedA, parsedT, _ := ParseYouTubeTitle(rawTitle)
	chanArtist := NormalizeChannelArtist(r.EffectiveArtist())

	// Support both "Artist - Title" and "Title - Artist" when artist matches.
	matchedTitle := ""
	matchedArtist := ""
	if parsedA != "" && parsedT != "" {
		switch {
		case ytAnyArtistMatches(parsedA, artists) && ytTitleExactOrCoreMatch(parsedT, reqTitle):
			matchedArtist = parsedA
			matchedTitle = parsedT
		case ytAnyArtistMatches(parsedT, artists) && ytTitleExactOrCoreMatch(parsedA, reqTitle):
			matchedArtist = parsedT
			matchedTitle = parsedA
		case ytTitleExactOrCoreMatch(parsedT, reqTitle):
			matchedTitle = parsedT
		}
	} else if ytTitleExactOrCoreMatch(rawTitle, reqTitle) {
		matchedTitle = rawTitle
	}

	if matchedTitle == "" {
		return fmt.Errorf("youtube upload title %q does not exactly match requested %q", rawTitle, reqTitle)
	}
	if !matcher.SameVersion(reqTitle, matchedTitle) {
		return fmt.Errorf("youtube upload version mismatch: got %q for %q", matchedTitle, reqTitle)
	}
	if len(artists) > 0 && matchedArtist == "" && !ytAnyArtistMatches(chanArtist, artists) {
		return fmt.Errorf("youtube channel/title artist (%q / %q) does not match requested %v", chanArtist, parsedA, req.Artists)
	}
	return nil
}

func ytTitleExactOrCoreMatch(cand, req string) bool {
	if strings.EqualFold(strings.TrimSpace(cand), strings.TrimSpace(req)) {
		return true
	}
	nc := matcher.NormalizeText(cand)
	nr := matcher.NormalizeText(req)
	if nc != "" && nc == nr {
		return true
	}
	kc := matcher.TitleKey(cand)
	kr := matcher.TitleKey(req)
	return kc != "" && kc == kr
}

func hasWordBoundaryToken(haystack, needle string) bool {
	if haystack == "" || needle == "" {
		return false
	}
	if haystack == needle {
		return true
	}
	// matcher.NormalizeText separates tokens with single spaces.
	return strings.Contains(" "+haystack+" ", " "+needle+" ")
}

func ytAnyArtistMatches(cand string, targets []string) bool {
	nc := matcher.NormalizeText(cand)
	if nc == "" {
		return false
	}
	for _, t := range targets {
		nt := matcher.NormalizeText(t)
		if nt == "" {
			continue
		}
		if nc == nt || hasWordBoundaryToken(nc, nt) || hasWordBoundaryToken(nt, nc) || matcher.MatchEquivalent(cand, t) {
			return true
		}
	}
	return false
}
