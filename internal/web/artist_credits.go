package web

import (
	"regexp"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

// artistCreditJoinRe matches collaborative join phrases while preserving exact spacing/casing.
var artistCreditJoinRe = regexp.MustCompile(`(?i)(\s+(?:feat\.?|ft\.?|featuring|with|and)\s+|\s*[&×;/•]\s*|\s+x\s+|,\s*)`)

// splitArtistCreditParts returns structured artist-credit parts for rendering individual
// clickable artist links with plain unlinked join phrases. When structured MusicBrainz
// parts are unavailable, it falls back to splitting raw credit strings on common separators.
// Arguments accept any so Go templates omitting optional dict keys (passing nil) never error.
func splitArtistCreditParts(name string, primaryMBID any, parts any) []domain.ArtistCreditPart {
	if structured, ok := parts.([]domain.ArtistCreditPart); ok && len(structured) > 0 {
		out := make([]domain.ArtistCreditPart, 0, len(structured))
		for _, p := range structured {
			n := strings.TrimSpace(p.Name)
			m := domain.NormalizeMBID(p.ArtistMBID)
			if n == "" && m == "" {
				continue
			}
			out = append(out, domain.ArtistCreditPart{
				ArtistMBID: m,
				Name:       n,
				JoinPhrase: p.JoinPhrase,
			})
		}
		if len(out) > 0 {
			return out
		}
	}
	trimmed := strings.TrimSpace(name)
	var mbidStr string
	if s, ok := primaryMBID.(string); ok {
		mbidStr = s
	}
	normMBID := domain.NormalizeMBID(mbidStr)
	if trimmed == "" {
		if normMBID != "" {
			return []domain.ArtistCreditPart{{ArtistMBID: normMBID}}
		}
		return nil
	}
	locs := artistCreditJoinRe.FindAllStringIndex(trimmed, -1)
	if len(locs) == 0 {
		return []domain.ArtistCreditPart{{ArtistMBID: normMBID, Name: trimmed}}
	}
	out := make([]domain.ArtistCreditPart, 0, len(locs)+1)
	pos := 0
	for _, loc := range locs {
		seg := strings.TrimSpace(trimmed[pos:loc[0]])
		join := trimmed[loc[0]:loc[1]]
		if seg != "" {
			out = append(out, domain.ArtistCreditPart{Name: seg, JoinPhrase: join})
		} else if len(out) > 0 {
			out[len(out)-1].JoinPhrase += join
		}
		pos = loc[1]
	}
	if tail := strings.TrimSpace(trimmed[pos:]); tail != "" {
		out = append(out, domain.ArtistCreditPart{Name: tail})
	} else if len(out) > 0 {
		out[len(out)-1].JoinPhrase = ""
	}
	if len(out) == 0 {
		return []domain.ArtistCreditPart{{ArtistMBID: normMBID, Name: trimmed}}
	}
	if normMBID != "" {
		out[0].ArtistMBID = normMBID
	}
	return out
}

// firstArtistCreditPart returns the first credited artist for back-navigation links.
func firstArtistCreditPart(name, primaryMBID string, parts []domain.ArtistCreditPart) domain.ArtistCreditPart {
	list := splitArtistCreditParts(name, primaryMBID, parts)
	if len(list) == 0 {
		return domain.ArtistCreditPart{}
	}
	return list[0]
}
