package slskd

import (
	"path"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

var (
	parenRe             = regexp.MustCompile(`\(.*?\)|\[.*?\]`)
	trailingBracketRe   = regexp.MustCompile(`\s*(?:\([^)]*\)|\[[^\]]*\]|（[^）]*）|【[^】]*】|「[^」]*」|『[^』]*』)\s*$`)
	dashSepRe           = regexp.MustCompile(`\s+(?:-|–|—)\s+`)
	decorativeBracketRe = regexp.MustCompile(`「[^」]*」|『[^』]*』|~[^~]*~`)
	relSuffixRe         = regexp.MustCompile(`(?i)\s+(?:-|–|—)\s+(?:single|ep|album)\s*$|\s+[[(](?:single|ep|album)[)\]]\s*$|(?:[^\x00-\x7F])(?:ep|EP)$`)
	versionSufRe        = regexp.MustCompile(`(?i)\s+(?:-|–|—)\s+[^-–—]*\b(?:mix|edit|version|remaster(?:ed)?|radio|extended|instrumental|acoustic|live|demo|mono|stereo)\b[^-–—]*$`)
	featTokenRe         = regexp.MustCompile(`(?i)(?:\b(?:featuring|ft\.?)\b|\bfeat\.?(?:\b|\s|[^\x00-\x7F]))`)
	artistFeatTokenRe   = regexp.MustCompile(`(?i)(?:\b(?:featuring|ft\.?|with|pres\.?|presents|meets|loves)\b|\bw/|\bfeat\.(?:\b|\s|[^\x00-\x7F])|\bfeat\b)`)
	artistSplitRe       = regexp.MustCompile(`(?i)\s*(?:,|;|/|、|&|\+|＋|×|・|\band\b|\bvs\.?\b)\s*|\s+x\s+`)
	multiSpaceRe        = regexp.MustCompile(`\s+`)
	volumeRe            = regexp.MustCompile(`(?i)\b(vol(?:ume)?\.?)\s*(\d{1,2}|[ivx]{1,4})\b`)
	yearPrefixRe        = regexp.MustCompile(`\b(19\d{2}|20\d{2})\b`)
	romanNumerals       = []string{"i", "ii", "iii", "iv", "v", "vi", "vii", "viii", "ix", "x", "xi", "xii", "xiii", "xiv", "xv"}
)

// TrackSearchContext represents TrackSearchContext data.
type TrackSearchContext struct {
	ArtistName    string
	AlbumName     string
	TrackName     string
	ArtistAliases []string
	AlbumAliases  []string
	TitleAliases  []string
	Compilation   bool
	ReleaseYear   string
}

// SearchTier represents SearchTier data.
type SearchTier struct {
	Tier          int
	Name          string
	BroadFallback bool
	Queries       []string
}

// FolderCandidate represents FolderCandidate data.
type FolderCandidate struct {
	Key               string
	Username          string
	DirectoryPath     string
	Files             []SearchFile
	Listing           judge.Listing
	HasFreeUploadSlot bool
	UploadSpeed       int64
	QueueLength       int
}

// SoulseekQueryText replaces non-letter/non-digit characters with spaces because
// Soulseek tokenizes paths on punctuation.
func SoulseekQueryText(s string) string {
	s = norm.NFC.String(s)
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// BypassBannedArtistTerm replaces the first rune of words >= 3 chars with '*' to evade Soulseek
// banned-word filters without leaving the full banned word intact as a substring,
// skipping featuring connector tokens like "feat" or "ft".
func BypassBannedArtistTerm(name string) string {
	trimmed := strings.TrimSpace(name)
	if len([]rune(trimmed)) < 2 {
		return trimmed
	}
	words := strings.Fields(trimmed)
	out := make([]string, 0, len(words))
	for _, w := range words {
		if isFeatConnector(w) {
			continue
		}
		runes := []rune(w)
		if len(runes) >= 3 && runes[0] != '*' {
			w = "*" + string(runes[1:])
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

func isFeatConnector(w string) bool {
	switch strings.ToLower(strings.Trim(w, ".")) {
	case "feat", "ft", "featuring":
		return true
	default:
		return false
	}
}

func wildcardArtistTerm(name string) string {
	trimmed := strings.TrimSpace(name)
	if !isMultiWordLatinArtist(trimmed) {
		return BypassBannedArtistTerm(trimmed)
	}
	words := strings.Fields(trimmed)
	for i, w := range words {
		if isFeatConnector(w) {
			continue
		}
		runes := []rune(w)
		if len(runes) >= 3 && runes[0] != '*' {
			words[i] = "*" + string(runes[1:])
			break
		}
	}
	return strings.Join(words, " ")
}

func isMultiWordLatinArtist(name string) bool {
	words := strings.Fields(strings.TrimSpace(name))
	if len(words) < 2 {
		return false
	}
	for _, w := range words {
		for _, r := range w {
			if r > unicode.MaxASCII && !unicode.Is(unicode.Latin, r) {
				return false
			}
		}
	}
	return true
}

// BuildAlbumSearchTiers performs BuildAlbumSearchTiers.
func BuildAlbumSearchTiers(ctx TrackSearchContext) []SearchTier {
	r := resolveSearchCtx(ctx)
	tiers := []SearchTier{
		{Name: "base_album", Queries: []string{domain.FirstNonEmpty(artistAlbumQuery(r, r.artistName, true), r.albumName)}},
	}
	tiers = append(tiers, releaseFallbackTiers(r)...)
	if normQ := buildNormalizedFallbackQuery(ctx.ArtistName, ctx.AlbumName); normQ != "" {
		tiers = append(tiers, SearchTier{Name: "normalized_fallback", Queries: []string{normQ}})
	}
	if r.selfTitled && r.artistName != "" {
		tiers = append(tiers, SearchTier{Name: "artist_only", BroadFallback: true, Queries: []string{r.artistName}})
	}
	if !r.selfTitled && !r.shortAlbum && r.albumName != "" {
		tiers = append(tiers, SearchTier{Name: "album_only", BroadFallback: true, Queries: []string{r.albumName}})
	}
	return orderTiers(tiers)
}

// BuildTrackSearchTiers performs BuildTrackSearchTiers.
func BuildTrackSearchTiers(ctx TrackSearchContext) []SearchTier {
	r := resolveSearchCtx(ctx)
	var track string
	var trackVariants []string
	if len(r.trackVariants) > 0 {
		track = r.trackVariants[0]
		trackVariants = r.trackVariants[1:]
	}
	strippedTrack := stripVersionSuffix(track)
	wildcardArtist := wildcardArtistTerm(r.trackArtist)

	var primary []string
	if r.trackArtist != "" && track != "" {
		primary = append(primary, joinParts(r.trackArtist, track), joinParts(r.trackArtist, strippedTrack))
		if len(trackVariants) > 0 {
			primary = append(primary, joinParts(r.trackArtist, trackVariants[0]))
		}
	}

	tiers := []SearchTier{
		{Name: "base_album", Queries: []string{artistAlbumQuery(r, r.artistName, true)}},
		{Name: "primary_track", Queries: primary},
	}
	if len(r.titleAliases) > 0 && r.trackArtist != "" {
		var aliasTracks []string
		for _, ta := range r.titleAliases {
			if q := joinParts(r.trackArtist, ta); q != "" {
				aliasTracks = append(aliasTracks, q)
			}
		}
		if len(aliasTracks) > 0 {
			tiers = append(tiers, SearchTier{Name: "title_alias_track", Queries: aliasTracks})
		}
	}
	tiers = append(tiers, releaseFallbackTiers(r)...)
	if normQ := buildNormalizedFallbackQuery(ctx.ArtistName, ctx.TrackName); normQ != "" {
		tiers = append(tiers, SearchTier{Name: "normalized_track_fallback", Queries: []string{normQ}})
	}
	if r.alias != "" && track != "" {
		tiers = append(tiers, SearchTier{Name: "alias_track", Queries: []string{joinParts(r.alias, track)}})
	}
	if r.albumName != "" && track != "" {
		tiers = append(tiers, SearchTier{Name: "album_track", BroadFallback: true, Queries: []string{joinParts(r.albumName, track)}})
	}
	if !r.selfTitled && !r.shortAlbum && r.albumName != "" {
		tiers = append(tiers, SearchTier{Name: "album_only", BroadFallback: true, Queries: []string{r.albumName}})
	}
	if wildcardArtist != "" && wildcardArtist != r.trackArtist && track != "" {
		tiers = append(tiers, SearchTier{Name: "wildcard_track", BroadFallback: true, Queries: []string{joinParts(wildcardArtist, track)}})
	}
	return orderTiers(tiers)
}

// GroupSearchResults filters out failedPeers and locked/non-audio files,
// grouping remaining files by (username, directory) for judge/matcher evaluation.
func GroupSearchResults(responses []SearchResponse, failedPeers []string) []FolderCandidate {
	blocked := make(map[string]bool, len(failedPeers))
	for _, p := range failedPeers {
		if norm := strings.ToLower(strings.TrimSpace(p)); norm != "" {
			blocked[norm] = true
		}
	}

	type groupKey struct {
		user string
		dir  string
	}
	type groupEntry struct {
		candidate *FolderCandidate
		hasAudio  bool
	}
	groups := make(map[groupKey]*groupEntry)
	var order []groupKey

	for _, resp := range responses {
		user := strings.TrimSpace(resp.Username)
		if user == "" || blocked[strings.ToLower(user)] {
			continue
		}
		for _, f := range resp.Files {
			if f.IsLocked {
				continue
			}
			normPath := strings.ReplaceAll(strings.TrimSpace(f.Filename), "\\", "/")
			isAudio := normPath != "" && matcher.IsAudioFile(normPath)
			isCue := normPath != "" && strings.EqualFold(path.Ext(normPath), ".cue")
			if !isAudio && !isCue {
				continue
			}
			dir := collapseDiscSubfolderDir(path.Dir(normPath))
			key := groupKey{user: user, dir: dir}
			entry, exists := groups[key]
			if !exists {
				parentDir := path.Base(path.Dir(dir))
				if parentDir == "." || parentDir == "/" || strings.HasPrefix(parentDir, "@@") {
					parentDir = ""
				}
				entry = &groupEntry{
					candidate: &FolderCandidate{
						Key:               user + "\x00" + dir,
						Username:          user,
						DirectoryPath:     dir,
						HasFreeUploadSlot: resp.HasFreeUploadSlot,
						UploadSpeed:       int64(resp.UploadSpeed),
						QueueLength:       resp.QueueLength,
						Listing: judge.Listing{
							ArtistLabel: parentDir,
							AlbumLabel:  path.Base(dir),
						},
					},
				}
				groups[key] = entry
				order = append(order, key)
			}
			if isAudio {
				entry.hasAudio = true
			}
			entry.candidate.Files = append(entry.candidate.Files, f)
			entry.candidate.Listing.Files = append(entry.candidate.Listing.Files, judge.ListingFile{
				Filename:    path.Base(normPath),
				Path:        normPath,
				DurationMS:  f.Length * 1000,
				SizeBytes:   f.Size,
				BitrateKbps: f.BitRate,
				BitDepth:    f.BitDepth,
				SampleRate:  f.SampleRate,
			})
		}
	}

	out := make([]FolderCandidate, 0, len(order))
	for _, k := range order {
		if groups[k].hasAudio {
			out = append(out, *groups[k].candidate)
		}
	}
	return out
}

func collapseDiscSubfolderDir(dir string) string {
	base := path.Base(dir)
	parent := path.Dir(dir)
	if parent == "." || parent == "/" || parent == dir || strings.HasPrefix(path.Base(parent), "@@") {
		return dir
	}
	if matcher.IsDiscSubfolderLabel(base) {
		return parent
	}
	return dir
}

// CandidateFromSearchFile converts a SearchFile and username into a matcher.Candidate.
func CandidateFromSearchFile(_ string, f SearchFile) matcher.Candidate {
	normPath := strings.ReplaceAll(strings.TrimSpace(f.Filename), "\\", "/")
	return matcher.Candidate{
		Filename:      path.Base(normPath),
		Path:          f.Filename,
		DirectoryPath: path.Dir(normPath),
		DurationMS:    f.Length * 1000,
		SizeBytes:     f.Size,
	}
}

type resolvedSearchCtx struct {
	artistName      string
	primaryArtist   string
	trackArtist     string
	albumName       string
	coreAlbumName   string
	splitAlbum      string
	foldedAlbum     string
	foldedCoreAlbum string
	albumVariant    string
	alias           string
	releaseYear     string
	selfTitled      bool
	shortAlbum      bool
	trackVariants   []string
	albumAliases    []string
	titleAliases    []string
}

func resolveSearchCtx(ctx TrackSearchContext) resolvedSearchCtx {
	rawArtist := strings.TrimSpace(ctx.ArtistName)
	comp := ctx.Compilation || matcher.IsVariousArtists(rawArtist)
	rawAlbum := stripReleaseTypeSuffix(ctx.AlbumName)

	var artistName, primaryArtist string
	if !comp {
		artistName = SoulseekQueryText(normalizeArtistForSearch(rawArtist))
		if p := SoulseekQueryText(primaryArtistForSearch(rawArtist)); p != "" && !strings.EqualFold(p, artistName) {
			primaryArtist = p
		}
	}
	albumName := SoulseekQueryText(rawAlbum)
	core := SoulseekQueryText(coreAlbumTitle(rawAlbum))
	if strings.EqualFold(core, albumName) {
		core = ""
	}
	var splitAlbum string
	if sp := SoulseekQueryText(splitAlbumTitle(rawAlbum)); sp != "" && !strings.EqualFold(sp, albumName) && !strings.EqualFold(sp, core) {
		splitAlbum = sp
	}
	var foldedAlbum string
	if f := domain.FoldSearchText(rawAlbum); f != "" && !strings.EqualFold(f, albumName) && !strings.EqualFold(f, core) && !strings.EqualFold(f, splitAlbum) {
		foldedAlbum = f
	}
	var foldedCoreAlbum string
	if core != "" {
		if fc := domain.FoldSearchText(core); fc != "" && !strings.EqualFold(fc, albumName) && !strings.EqualFold(fc, core) && !strings.EqualFold(fc, splitAlbum) && !strings.EqualFold(fc, foldedAlbum) {
			foldedCoreAlbum = fc
		}
	}
	variant := SoulseekQueryText(volumeVariant(coreAlbumTitle(rawAlbum)))
	if strings.EqualFold(variant, albumName) {
		variant = ""
	}

	var aliases []string
	for _, a := range ctx.ArtistAliases {
		if matcher.IsVariousArtists(a) {
			continue
		}
		q := SoulseekQueryText(a)
		if q != "" && !strings.EqualFold(q, artistName) {
			aliases = append(aliases, q)
		}
	}

	trackArtist := artistName
	var alias string
	if comp {
		if len(aliases) > 0 {
			trackArtist = aliases[0]
		} else {
			trackArtist = ""
		}
	} else {
		for _, a := range aliases {
			if len([]rune(a)) >= 4 {
				alias = a
				break
			}
		}
	}

	year := yearPrefixRe.FindString(ctx.ReleaseYear)
	trackVars := cleanSearchVariants(buildTrackVariants(ctx.TrackName), true, 12, "")
	albumAliases := cleanSearchVariants(ctx.AlbumAliases, false, 4, albumName)
	titleAliases := cleanSearchVariants(ctx.TitleAliases, true, 4, "")

	return resolvedSearchCtx{
		artistName:      artistName,
		primaryArtist:   primaryArtist,
		trackArtist:     trackArtist,
		albumName:       albumName,
		coreAlbumName:   core,
		splitAlbum:      splitAlbum,
		foldedAlbum:     foldedAlbum,
		foldedCoreAlbum: foldedCoreAlbum,
		albumVariant:    variant,
		alias:           alias,
		releaseYear:     year,
		selfTitled:      artistName != "" && strings.EqualFold(artistName, albumName),
		shortAlbum:      len([]rune(albumName)) > 0 && len([]rune(albumName)) < 4,
		trackVariants:   uniqueNonEmpty(trackVars, 12),
		albumAliases:    uniqueNonEmpty(albumAliases, 4),
		titleAliases:    uniqueNonEmpty(titleAliases, 4),
	}
}

func cleanSearchVariants(items []string, stripFeat bool, limit int, exclude string) []string {
	var out []string
	for _, item := range items {
		s := item
		if stripFeat {
			s = strings.TrimSpace(multiSpaceRe.ReplaceAllString(featTokenRe.ReplaceAllString(s, " "), " "))
		} else {
			s = stripReleaseTypeSuffix(s)
		}
		q := SoulseekQueryText(s)
		if q != "" && (exclude == "" || !strings.EqualFold(q, exclude)) {
			out = append(out, q)
		}
	}
	return uniqueNonEmpty(out, limit)
}

func releaseFallbackTiers(r resolvedSearchCtx) []SearchTier {
	var wildcardQueries []string
	wildcard := wildcardArtistTerm(r.artistName)
	if wildcard != "" && wildcard != r.artistName {
		if q := domain.FirstNonEmpty(artistAlbumQuery(r, wildcard, false), artistAlbumQuery(r, wildcard, true)); q != "" {
			wildcardQueries = []string{q}
		}
	}
	var primaryQueries []string
	if r.primaryArtist != "" {
		if q := artistAlbumQuery(r, r.primaryArtist, false); q != "" {
			primaryQueries = append(primaryQueries, q)
		}
		if r.coreAlbumName != "" {
			if q := joinParts(r.primaryArtist, r.coreAlbumName); q != "" {
				primaryQueries = append(primaryQueries, q)
			}
		}
	}
	var coreQueries []string
	if r.coreAlbumName != "" {
		if r.artistName != "" {
			coreQueries = []string{joinParts(r.artistName, r.coreAlbumName)}
		} else {
			coreQueries = []string{r.coreAlbumName}
		}
	}
	var splitQueries []string
	if r.splitAlbum != "" {
		if lead := domain.FirstNonEmpty(r.primaryArtist, r.artistName); lead != "" {
			splitQueries = []string{joinParts(lead, r.splitAlbum)}
		} else {
			splitQueries = []string{r.splitAlbum}
		}
	}
	var foldedQueries []string
	appendFolded := func(album string) {
		if album == "" {
			return
		}
		if lead := domain.FirstNonEmpty(r.primaryArtist, r.artistName); lead != "" {
			if fLead := domain.FoldSearchText(lead); fLead != "" {
				foldedQueries = append(foldedQueries, joinParts(fLead, album))
			}
		} else {
			foldedQueries = append(foldedQueries, album)
		}
	}
	appendFolded(r.foldedAlbum)
	appendFolded(r.foldedCoreAlbum)
	var volQueries []string
	if r.albumVariant != "" {
		volQueries = []string{joinParts(r.artistName, r.albumVariant)}
	}
	var albumAliasQueries []string
	for _, aa := range r.albumAliases {
		if q := joinParts(r.artistName, aa); q != "" {
			albumAliasQueries = append(albumAliasQueries, q)
		}
	}
	return []SearchTier{
		{Name: "album_without_year", Queries: []string{artistAlbumQuery(r, r.artistName, false)}},
		{Name: "primary_artist_album", Queries: primaryQueries},
		{Name: "core_album", Queries: coreQueries},
		{Name: "split_album", Queries: splitQueries},
		{Name: "folded_album", Queries: foldedQueries},
		{Name: "volume_variant", Queries: volQueries},
		{Name: "album_alias", Queries: albumAliasQueries},
		{Name: "alias_album", Queries: []string{artistAlbumQuery(r, r.alias, true)}},
		{Name: "wildcard_album", BroadFallback: true, Queries: wildcardQueries},
	}
}

func artistAlbumQuery(r resolvedSearchCtx, artist string, withYear bool) string {
	if artist == "" || r.albumName == "" {
		return ""
	}
	if r.selfTitled {
		if withYear {
			return joinParts(artist, r.releaseYear)
		}
		return ""
	}
	if withYear && r.shortAlbum {
		return joinParts(artist, r.albumName, r.releaseYear)
	}
	return joinParts(artist, r.albumName)
}

func orderTiers(tiers []SearchTier) []SearchTier {
	seen := make(map[string]bool)
	var normal, wildcards []SearchTier
	for _, t := range tiers {
		var kept []string
		for _, q := range t.Queries {
			q = strings.TrimSpace(q)
			if q == "" {
				continue
			}
			key := strings.ToLower(q)
			if seen[key] {
				continue
			}
			hasSignificantToken := false
			for _, w := range strings.Fields(q) {
				runes := []rune(w)
				if len(runes) > 1 {
					hasSignificantToken = true
					break
				}
				if len(runes) == 1 && runes[0] > unicode.MaxASCII && unicode.IsLetter(runes[0]) {
					hasSignificantToken = true
					break
				}
			}
			if !hasSignificantToken {
				continue
			}
			seen[key] = true
			kept = append(kept, q)
		}
		if len(kept) > 0 {
			item := SearchTier{Name: t.Name, BroadFallback: t.BroadFallback, Queries: kept}
			if strings.HasPrefix(t.Name, "wildcard_") {
				wildcards = append(wildcards, item)
			} else {
				normal = append(normal, item)
			}
		}
	}
	normal = append(normal, wildcards...)
	for i := range normal {
		normal[i].Tier = i
	}
	return normal
}

// NormalizeFallbackTerm strips feat./ft. clauses, trailing brackets/parentheses,
// slash-separated alternates, and repeated dash-separated duplicate prefixes
// (e.g. Vocaloid-style artist/title credits) to produce a cleaner fallback search term.
func NormalizeFallbackTerm(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	// Replace full-width slash inside titles (e.g. "ハロ／ハワユ") with a space so
	// Soulseek tokenization matches both halves instead of truncating the title.
	t = strings.ReplaceAll(t, "／", " ")
	if idx := strings.Index(t, "/"); idx > 0 {
		if head := strings.TrimSpace(t[:idx]); head != "" {
			t = head
		}
	}
	for {
		trimmed := strings.TrimSpace(trailingBracketRe.ReplaceAllString(t, ""))
		if trimmed == "" || trimmed == t {
			break
		}
		t = trimmed
	}
	if loc := featTokenRe.FindStringIndex(t); loc != nil && loc[0] > 0 {
		if head := strings.TrimSpace(strings.TrimRight(t[:loc[0]], "([{-–— ")); head != "" {
			t = head
		}
	}
	if parts := dashSepRe.Split(t, -1); len(parts) > 1 {
		dedup := make([]string, 0, len(parts))
		seen := make(map[string]bool, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			key := strings.ToLower(p)
			if seen[key] {
				continue
			}
			seen[key] = true
			dedup = append(dedup, p)
		}
		if len(dedup) > 0 {
			t = strings.Join(dedup, " ")
		}
	}
	return strings.TrimSpace(multiSpaceRe.ReplaceAllString(SoulseekQueryText(t), " "))
}

// normalizeFallbackArtist collapses comma-separated multi-artist credits to the primary
// artist before applying NormalizeFallbackTerm.
func normalizeFallbackArtist(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	if loc := featTokenRe.FindStringIndex(t); loc != nil && loc[0] > 0 {
		if head := strings.TrimSpace(strings.TrimRight(t[:loc[0]], "([{-–— ")); head != "" {
			t = head
		}
	}
	if idx := strings.IndexAny(t, ",、"); idx > 0 {
		if head := strings.TrimSpace(t[:idx]); head != "" {
			t = head
		}
	}
	return NormalizeFallbackTerm(t)
}

func buildNormalizedFallbackQuery(artist, title string) string {
	na := normalizeFallbackArtist(artist)
	nt := NormalizeFallbackTerm(title)
	if na == "" && nt == "" {
		return ""
	}
	if na != "" && nt != "" {
		// Avoid duplicating when normalized title already begins with normalized artist.
		if strings.HasPrefix(strings.ToLower(nt), strings.ToLower(na)+" ") {
			return nt
		}
		return na + " " + nt
	}
	return domain.FirstNonEmpty(na, nt)
}

func stripReleaseTypeSuffix(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	if m := relSuffixRe.FindStringIndex(t); m != nil {
		// When the match is a non-ASCII char followed directly by EP, keep the non-ASCII char.
		matched := t[m[0]:m[1]]
		if strings.HasSuffix(strings.ToUpper(matched), "EP") && len(matched) > 2 && matched[0] >= 0x80 {
			stripped := strings.TrimSpace(t[:m[1]-2])
			if stripped != "" {
				return stripped
			}
		}
	}
	stripped := strings.TrimSpace(multiSpaceRe.ReplaceAllString(relSuffixRe.ReplaceAllString(t, ""), " "))
	if stripped == "" {
		return t
	}
	return stripped
}

func stripVersionSuffix(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	stripped := strings.TrimSpace(multiSpaceRe.ReplaceAllString(versionSufRe.ReplaceAllString(t, ""), " "))
	if stripped == "" {
		return t
	}
	return stripped
}

func buildTrackVariants(track string) []string {
	raw := strings.TrimSpace(track)
	if raw == "" {
		return nil
	}
	out := []string{raw}
	if stripped := strings.TrimSpace(multiSpaceRe.ReplaceAllString(parenRe.ReplaceAllString(raw, " "), " ")); stripped != "" && !strings.EqualFold(stripped, raw) {
		out = append(out, stripped)
	}
	if norm := stripVersionSuffix(raw); norm != "" && !strings.EqualFold(norm, raw) {
		out = append(out, norm)
	}
	if strings.Contains(raw, "/") {
		for _, part := range strings.Split(raw, "/") {
			p := strings.TrimSpace(multiSpaceRe.ReplaceAllString(parenRe.ReplaceAllString(part, " "), " "))
			if p != "" {
				out = append(out, p)
			}
		}
	}
	return uniqueNonEmpty(out, 12)
}

func volumeVariant(s string) string {
	m := volumeRe.FindStringSubmatchIndex(s)
	if m == nil {
		return ""
	}
	numStr := strings.ToLower(s[m[4]:m[5]])
	arabic := 0
	allDigits := true
	for _, r := range numStr {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		for _, r := range numStr {
			arabic = arabic*10 + int(r-'0')
		}
	} else {
		for i, rom := range romanNumerals {
			if rom == numStr {
				arabic = i + 1
				break
			}
		}
	}
	if arabic < 1 || arabic > len(romanNumerals) {
		return ""
	}
	var repl string
	if allDigits {
		repl = "Volume " + strings.ToUpper(romanNumerals[arabic-1])
	} else {
		repl = "Vol " + string(rune('0'+arabic/10)) + string(rune('0'+arabic%10))
		if arabic < 10 {
			repl = "Vol " + string(rune('0'+arabic))
		}
	}
	return s[:m[0]] + repl + s[m[1]:]
}

func joinParts(parts ...string) string {
	var nonEmpty []string
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			nonEmpty = append(nonEmpty, t)
		}
	}
	return strings.Join(nonEmpty, " ")
}

func uniqueNonEmpty(vals []string, limit int) []string {
	seen := make(map[string]bool)
	var out []string
	for _, v := range vals {
		t := strings.TrimSpace(multiSpaceRe.ReplaceAllString(v, " "))
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, t)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func normalizeArtistForSearch(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	// If featuring/with/pres. credits are present, extract the primary artist before the connector.
	if loc := artistFeatTokenRe.FindStringIndex(t); loc != nil {
		if primary := strings.TrimSpace(t[:loc[0]]); primary != "" {
			t = primary
		} else {
			t = strings.TrimSpace(artistFeatTokenRe.ReplaceAllString(t, " "))
		}
	}
	// Avoid stuffing 4+ artist names into a single AND-query; pick primary artist when bloated.
	parts := splitArtistCredits(t)
	if len(parts) >= 4 {
		return parts[0]
	}
	return t
}

func primaryArtistForSearch(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	if loc := artistFeatTokenRe.FindStringIndex(t); loc != nil {
		if primary := strings.TrimSpace(t[:loc[0]]); primary != "" {
			t = primary
		}
	}
	parts := splitArtistCredits(t)
	if len(parts) >= 2 {
		return parts[0]
	}
	return t
}

func splitArtistCredits(t string) []string {
	parts := artistSplitRe.Split(t, -1)
	var nonEmpty []string
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			nonEmpty = append(nonEmpty, s)
		}
	}
	return nonEmpty
}

func coreAlbumTitle(s string) string {
	cleaned := parenRe.ReplaceAllString(s, " ")
	cleaned = decorativeBracketRe.ReplaceAllString(cleaned, " ")
	stripped := strings.TrimSpace(multiSpaceRe.ReplaceAllString(cleaned, " "))
	stripped = stripReleaseTypeSuffix(stripped)
	if stripped == "" {
		return strings.TrimSpace(s)
	}
	return stripped
}

func splitAlbumTitle(s string) string {
	for _, sep := range []string{" / ", " + ", "/"} {
		if idx := strings.Index(s, sep); idx > 0 {
			first := coreAlbumTitle(s[:idx])
			rest := coreAlbumTitle(s[idx+len(sep):])
			if len([]rune(first)) >= 4 && (sep != "/" || len([]rune(rest)) >= 4) {
				return first
			}
		}
	}
	return ""
}

// DiversifyByPeer partitions ranked candidates into first-per-username followed by
// remaining duplicates, preserving relative order within each partition.
func DiversifyByPeer[T any](items []T, username func(T) string) []T {
	if len(items) <= 1 {
		return items
	}
	seen := make(map[string]bool, len(items))
	first := make([]T, 0, len(items))
	var rest []T
	for _, item := range items {
		u := strings.ToLower(strings.TrimSpace(username(item)))
		if u == "" || !seen[u] {
			if u != "" {
				seen[u] = true
			}
			first = append(first, item)
		} else {
			rest = append(rest, item)
		}
	}
	return append(first, rest...)
}
