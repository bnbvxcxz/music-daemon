package mb

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

const releaseIncludes = "release-rels+recordings+artist-credits+labels+isrcs"

var bracketedSpecialArtist = regexp.MustCompile(`^\[.*\]$`)

type mbArtistCredit struct {
	Name       string `json:"name"`
	JoinPhrase string `json:"joinphrase"`
	Artist     *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
}

type mbReleaseGroup struct {
	ID               string           `json:"id"`
	Title            string           `json:"title"`
	PrimaryType      string           `json:"primary-type"`
	SecondaryTypes   []string         `json:"secondary-types"`
	FirstReleaseDate string           `json:"first-release-date"`
	ArtistCredit     []mbArtistCredit `json:"artist-credit"`
}

type mbLabelInfo struct {
	CatalogNumber string `json:"catalog-number"`
	Label         *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"label"`
}

type mbTrack struct {
	ID           string           `json:"id"`
	Position     int              `json:"position"`
	Number       string           `json:"number"`
	Title        string           `json:"title"`
	Length       int              `json:"length"`
	ArtistCredit []mbArtistCredit `json:"artist-credit"`
	Recording    *struct {
		ID           string           `json:"id"`
		Title        string           `json:"title"`
		Length       int              `json:"length"`
		ArtistCredit []mbArtistCredit `json:"artist-credit"`
		ISRCs        []string         `json:"isrcs"`
	} `json:"recording"`
}

type mbMedium struct {
	Position int       `json:"position"`
	Format   string    `json:"format"`
	Tracks   []mbTrack `json:"tracks"`
}

type mbReleaseRelation struct {
	Type       string `json:"type"`
	TargetType string `json:"target-type"`
	Direction  string `json:"direction"`
	Release    *struct {
		ID                 string `json:"id"`
		Title              string `json:"title"`
		Status             string `json:"status"`
		TextRepresentation *struct {
			Script   string `json:"script"`
			Language string `json:"language"`
		} `json:"text-representation"`
	} `json:"release"`
}

type mbRelease struct {
	ID             string              `json:"id"`
	Title          string              `json:"title"`
	Status         string              `json:"status"`
	Disambiguation string              `json:"disambiguation"`
	Date           string              `json:"date"`
	Country        string              `json:"country"`
	ArtistCredit   []mbArtistCredit    `json:"artist-credit"`
	ReleaseGroup   *mbReleaseGroup     `json:"release-group"`
	LabelInfo      []mbLabelInfo       `json:"label-info"`
	Media          []mbMedium          `json:"media"`
	Relations      []mbReleaseRelation `json:"relations"`
}

// SearchArtistsByTag queries MusicBrainz for artists matching tag, filtering out
// special-purpose entries like Various Artists or bracketed placeholders.
func (c *Client) SearchArtistsByTag(ctx context.Context, tag string, limit, offset int) (domain.TagArtistSearchResult, error) {
	normTag := strings.ToLower(strings.TrimSpace(tag))
	if normTag == "" {
		return domain.TagArtistSearchResult{}, nil
	}

	if limit <= 0 {
		limit = 25
	} else if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	cacheKey := fmt.Sprintf("%s:%d:%d", normTag, limit, offset)
	if cached, ok := c.tagArtistsCache.Get(cacheKey); ok {
		return cached, nil
	}

	var raw struct {
		Count   int `json:"count"`
		Artists []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"artists"`
	}
	params := url.Values{
		"query":  {fmt.Sprintf(`tag:"%s"`, escapeLucene(normTag))},
		"limit":  {strconv.Itoa(limit)},
		"offset": {strconv.Itoa(offset)},
	}
	if err := c.getJSON(ctx, "/artist", params, &raw); err != nil {
		return domain.TagArtistSearchResult{}, err
	}

	artists := make([]domain.Artist, 0, len(raw.Artists))
	for _, a := range raw.Artists {
		normID := domain.NormalizeMBID(a.ID)
		if normID == domain.VariousArtistsMBID || bracketedSpecialArtist.MatchString(a.Name) {
			continue
		}
		artists = append(artists, domain.Artist{MBID: normID, Name: a.Name})
	}

	res := domain.TagArtistSearchResult{
		Total:      raw.Count,
		NextOffset: offset + len(raw.Artists),
		Artists:    artists,
	}
	c.tagArtistsCache.Set(cacheKey, res)
	return res, nil
}

// GetArtistNameByMBID looks up and caches an artist's canonical MusicBrainz name.
func (c *Client) GetArtistNameByMBID(ctx context.Context, mbid string) (string, error) {
	normID, err := domain.ValidateMBID(mbid)
	if err != nil {
		return "", err
	}
	if cached, ok := c.artistNameCache.Get(normID); ok {
		return cached, nil
	}

	var raw struct {
		Name string `json:"name"`
	}
	if err := c.getJSON(ctx, "/artist/"+normID, nil, &raw); err != nil {
		return "", err
	}

	name := strings.TrimSpace(raw.Name)
	if name != "" {
		c.artistNameCache.Set(normID, name)
	}
	return name, nil
}

// FindTrackReleaseGroup resolves the best release-group MBID for a standalone track,
// prioritizing matching album titles and direct artist credits over earliest release date.
func (c *Client) FindTrackReleaseGroup(ctx context.Context, artistMBID, trackName, albumName string) (string, error) {
	normArtist, err := domain.ValidateMBID(artistMBID)
	if err != nil {
		return "", err
	}

	cacheKey := strings.ToLower(normArtist + "\x00" + trackName + "\x00" + albumName)
	if cached, ok := c.trackRGCache.Get(cacheKey); ok {
		return cached, nil
	}
	if _, neg := c.trackRGNegCache.Get(cacheKey); neg {
		return "", nil
	}

	var raw struct {
		Recordings []struct {
			Title    string      `json:"title"`
			Releases []mbRelease `json:"releases"`
		} `json:"recordings"`
	}
	params := url.Values{
		"query": {fmt.Sprintf(`recording:"%s" AND arid:%s`, escapeLucene(trackName), normArtist)},
		"limit": {"10"},
	}
	if err := c.getJSON(ctx, "/recording", params, &raw); err != nil {
		return "", err
	}

	type candidate struct {
		rel  mbRelease
		rank int
		date string
	}
	var candidates []candidate
	for _, rec := range raw.Recordings {
		if scoreTextMatch(rec.Title, trackName) < 85 {
			continue
		}
		for _, rel := range rec.Releases {
			if rel.ReleaseGroup == nil || !domain.IsValidMBID(rel.ReleaseGroup.ID) {
				continue
			}
			score := 0
			if scoreTextMatch(rel.ReleaseGroup.Title, albumName) >= 85 {
				score += 2
			}
			if artistCreditIncludesMBID(rel.ArtistCredit, normArtist) {
				score++
			}
			date := strings.TrimSpace(rel.Date)
			if date == "" {
				date = "9999"
			}
			candidates = append(candidates, candidate{rel: rel, rank: score, date: date})
		}
	}

	if len(candidates) == 0 {
		if len(raw.Recordings) == 0 {
			c.trackRGNegCache.Set(cacheKey, struct{}{})
		}
		return "", nil
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].rank != candidates[j].rank {
			return candidates[i].rank > candidates[j].rank
		}
		return candidates[i].date < candidates[j].date
	})

	rgID := domain.NormalizeMBID(candidates[0].rel.ReleaseGroup.ID)
	c.trackRGCache.Set(cacheKey, rgID)
	return rgID, nil
}

// GetRelease fetches a release with relationships, recordings, artist credits, and labels,
// resolving any linked transl-tracklisting pseudo-release into TrackManifest.Aliases and
// preserving track-level artist credits for Various Artists compilations.
func (c *Client) GetRelease(ctx context.Context, mbid string) (domain.Release, error) {
	normID, err := domain.ValidateMBID(mbid)
	if err != nil {
		return domain.Release{}, err
	}
	rel, err := doSingleflight(ctx, &c.sf, "release:"+normID, defaultTimeout*3, func(sfCtx context.Context) (domain.Release, error) {
		var raw mbRelease
		params := url.Values{"inc": {releaseIncludes}}
		if gErr := c.getJSON(sfCtx, "/release/"+normID, params, &raw); gErr != nil {
			return domain.Release{}, gErr
		}

		rel := mapRelease(raw)

		pseudoID := findTranslTracklistingID(raw.Relations, normID)
		if pseudoID != "" {
			var pseudoRaw mbRelease
			pseudoParams := url.Values{"inc": {"recordings+artist-credits"}}
			if pErr := c.getJSON(sfCtx, "/release/"+pseudoID, pseudoParams, &pseudoRaw); pErr != nil {
				domain.Debugf("musicbrainz: optional transl-tracklisting %s fetch failed for %s: %v", pseudoID, normID, pErr)
			} else {
				rel.PseudoReleaseMBID = pseudoID
				applyPseudoAliases(&rel, mapRelease(pseudoRaw))
			}
		}
		return rel, nil
	})
	if err != nil {
		return domain.Release{}, fmt.Errorf("fetch release %s: %w", normID, err)
	}
	return rel, nil
}

// GetReleaseGroupReleases fetches candidate pressings for a release group with media,
// artist credits, and label metadata suitable for SelectBestRelease.
func (c *Client) GetReleaseGroupReleases(ctx context.Context, releaseGroupMBID string) ([]domain.Release, error) {
	normRG, err := domain.ValidateMBID(releaseGroupMBID)
	if err != nil {
		return nil, err
	}
	rels, err := doSingleflight(ctx, &c.sf, "rg_releases:"+normRG, defaultTimeout*4, func(sfCtx context.Context) ([]domain.Release, error) {
		const pageLimit = 100
		const maxPages = 5
		var out []domain.Release
		offset := 0
		for page := 0; page < maxPages; page++ {
			var raw struct {
				Count    int         `json:"release-count"`
				Releases []mbRelease `json:"releases"`
			}
			params := url.Values{
				"release-group": {normRG},
				"inc":           {"media+artist-credits+labels"},
				"limit":         {strconv.Itoa(pageLimit)},
				"offset":        {strconv.Itoa(offset)},
			}
			if gErr := c.getJSON(sfCtx, "/release", params, &raw); gErr != nil {
				if page > 0 {
					domain.Debugf("musicbrainz: rg_releases %s page %d error: %v", normRG, page, gErr)
					break
				}
				return nil, gErr
			}
			for _, r := range raw.Releases {
				mapped := mapRelease(r)
				if mapped.ReleaseGroupMBID == "" {
					mapped.ReleaseGroupMBID = normRG
				}
				out = append(out, mapped)
			}
			if len(raw.Releases) == 0 {
				break
			}
			offset += len(raw.Releases)
			if raw.Count > 0 && offset >= raw.Count {
				break
			}
			if raw.Count == 0 && len(raw.Releases) < pageLimit {
				break
			}
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("fetch release group editions %s: %w", normRG, err)
	}
	return rels, nil
}

// ResolveBestRelease selects the deterministic winning pressing for a release group
// and hydrates its full tracklist and transl-tracklisting aliases.
func (c *Client) ResolveBestRelease(ctx context.Context, releaseGroupMBID string) (domain.Release, error) {
	normRG, err := domain.ValidateMBID(releaseGroupMBID)
	if err != nil {
		return domain.Release{}, err
	}
	rel, err := doSingleflight(ctx, &c.sf, "best_release:"+normRG, defaultTimeout*4, func(sfCtx context.Context) (domain.Release, error) {
		candidates, gErr := c.GetReleaseGroupReleases(sfCtx, normRG)
		if gErr != nil {
			return domain.Release{}, gErr
		}
		best, ok := SelectBestRelease(candidates)
		if !ok {
			domain.Debugf("musicbrainz: ResolveBestRelease rg=%s candidates=%d no eligible release", normRG, len(candidates))
			return domain.Release{}, fmt.Errorf("no releases found for release group %s", normRG)
		}
		domain.Debugf("musicbrainz: ResolveBestRelease rg=%s candidates=%d picked=%s title=%q", normRG, len(candidates), best.MBID, best.Title)
		return c.GetRelease(sfCtx, best.MBID)
	})
	if err != nil {
		return domain.Release{}, fmt.Errorf("resolve best release %s: %w", normRG, err)
	}
	return rel, nil
}

// ListArtistReleaseGroups browses all release groups for artistMBID using offset pagination
// through the shared rate-limited and circuit-broken MusicBrainz client.
func (c *Client) ListArtistReleaseGroups(ctx context.Context, artistMBID string) ([]domain.ReleaseGroup, error) {
	normID, err := domain.ValidateMBID(artistMBID)
	if err != nil {
		return nil, err
	}

	const pageLimit = 100
	var out []domain.ReleaseGroup
	offset := 0
	for {
		var payload struct {
			Count         int `json:"release-group-count"`
			Offset        int `json:"release-group-offset"`
			ReleaseGroups []struct {
				ID               string           `json:"id"`
				Title            string           `json:"title"`
				PrimaryType      string           `json:"primary-type"`
				SecondaryTypes   []string         `json:"secondary-types"`
				FirstReleaseDate string           `json:"first-release-date"`
				ArtistCredit     []mbArtistCredit `json:"artist-credit"`
			} `json:"release-groups"`
		}
		params := url.Values{
			"artist": {normID},
			"inc":    {"artist-credits"},
			"limit":  {strconv.Itoa(pageLimit)},
			"offset": {strconv.Itoa(offset)},
		}
		if err := c.getJSON(ctx, "/release-group", params, &payload); err != nil {
			return nil, err
		}
		for _, rg := range payload.ReleaseGroups {
			parts, credit, _ := parseArtistCreditParts(rg.ArtistCredit)
			out = append(out, domain.ReleaseGroup{
				MBID:              domain.NormalizeMBID(rg.ID),
				ArtistMBID:        normID,
				Title:             strings.TrimSpace(rg.Title),
				PrimaryType:       strings.TrimSpace(rg.PrimaryType),
				SecondaryTypes:    rg.SecondaryTypes,
				FirstReleaseDate:  strings.TrimSpace(rg.FirstReleaseDate),
				ArtistCredit:      credit,
				ArtistCreditParts: parts,
			})
		}
		if len(payload.ReleaseGroups) == 0 {
			break
		}
		offset += len(payload.ReleaseGroups)
		if payload.Count > 0 && offset >= payload.Count {
			break
		}
		if payload.Count == 0 && len(payload.ReleaseGroups) < pageLimit {
			break
		}
	}
	return out, nil
}

// SortReleasesByPriority returns a copy of candidates ordered by pressing priority:
// Official status > Country (JP > US > GB) > Format (Digital Media > CD) > earliest date > MBID.
func SortReleasesByPriority(candidates []domain.Release) []domain.Release {
	sorted := make([]domain.Release, len(candidates))
	copy(sorted, candidates)
	sort.Slice(sorted, func(i, j int) bool {
		return compareReleasePriority(sorted[i], sorted[j]) < 0
	})
	return sorted
}

// SelectBestRelease breaks pressing ties deterministically:
// Official status > Country (JP > US > GB) > Format (Digital Media > CD) > earliest date > MBID.
func SelectBestRelease(candidates []domain.Release) (domain.Release, bool) {
	if len(candidates) == 0 {
		return domain.Release{}, false
	}
	sorted := SortReleasesByPriority(candidates)
	return sorted[0], true
}

func releaseCompletenessRank(r domain.Release) (hasTracks int, withDuration int) {
	if len(r.Tracks) == 0 {
		return 0, 0
	}
	for _, tr := range r.Tracks {
		if tr.DurationMS > 0 {
			withDuration++
		}
	}
	return 1, withDuration
}

func compareReleasePriority(a, b domain.Release) int {
	aHas, aDur := releaseCompletenessRank(a)
	bHas, bDur := releaseCompletenessRank(b)
	if aHas != bHas {
		if aHas > bHas {
			return -1
		}
		return 1
	}
	if sa, sb := statusRank(a.Status), statusRank(b.Status); sa != sb {
		if sa > sb {
			return -1
		}
		return 1
	}
	if aDur != bDur {
		if aDur > bDur {
			return -1
		}
		return 1
	}
	if ca, cb := countryRank(a.Country), countryRank(b.Country); ca != cb {
		if ca > cb {
			return -1
		}
		return 1
	}
	if fa, fb := formatRank(a.Format), formatRank(b.Format); fa != fb {
		if fa > fb {
			return -1
		}
		return 1
	}
	da, db := sortableDate(a.ReleaseDate), sortableDate(b.ReleaseDate)
	if da != db {
		if da < db {
			return -1
		}
		return 1
	}
	if a.MBID != b.MBID {
		if a.MBID < b.MBID {
			return -1
		}
		return 1
	}
	return 0
}

func statusRank(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "official":
		return 2
	case "pseudo-release", "bootleg":
		return 0
	default:
		return 1
	}
}

func countryRank(country string) int {
	switch strings.ToUpper(strings.TrimSpace(country)) {
	case "JP":
		return 3
	case "US":
		return 2
	case "GB":
		return 1
	default:
		return 0
	}
}

func formatRank(format string) int {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "digital media":
		return 3
	case "cd":
		return 2
	case "":
		return 0
	default:
		return 1
	}
}

// SortReleasesForCoverArt ranks releases in a release group for Cover Art Archive lookups:
// Official > Format (Digital Media > CD > other) > plain non-disambiguated edition >
// Region (XW > US > GB > XE > other) > earliest date > MBID.
func SortReleasesForCoverArt(candidates []domain.Release) []domain.Release {
	sorted := make([]domain.Release, len(candidates))
	copy(sorted, candidates)
	sort.Slice(sorted, func(i, j int) bool {
		return compareCoverReleasePriority(sorted[i], sorted[j]) < 0
	})
	return sorted
}

func compareCoverReleasePriority(a, b domain.Release) int {
	if sa, sb := statusRank(a.Status), statusRank(b.Status); sa != sb {
		if sa > sb {
			return -1
		}
		return 1
	}
	if fa, fb := formatRank(a.Format), formatRank(b.Format); fa != fb {
		if fa > fb {
			return -1
		}
		return 1
	}
	if pa, pb := plainEditionRank(a), plainEditionRank(b); pa != pb {
		if pa > pb {
			return -1
		}
		return 1
	}
	if ca, cb := coverCountryRank(a.Country), coverCountryRank(b.Country); ca != cb {
		if ca > cb {
			return -1
		}
		return 1
	}
	da, db := sortableDate(a.ReleaseDate), sortableDate(b.ReleaseDate)
	if da != db {
		if da < db {
			return -1
		}
		return 1
	}
	return strings.Compare(a.MBID, b.MBID)
}

func plainEditionRank(r domain.Release) int {
	if strings.TrimSpace(r.Disambiguation) != "" {
		return 0
	}
	low := strings.ToLower(r.Title)
	for _, tok := range []string{"deluxe", "expanded", "reissue", "remaster", "anniversary", "bonus"} {
		if strings.Contains(low, tok) {
			return 0
		}
	}
	return 1
}

func coverCountryRank(country string) int {
	switch strings.ToUpper(strings.TrimSpace(country)) {
	case "XW":
		return 4
	case "US":
		return 3
	case "GB":
		return 2
	case "XE":
		return 1
	default:
		return 0
	}
}

func sortableDate(date string) string {
	trimmed := strings.TrimSpace(date)
	if trimmed == "" {
		return "9999-99-99"
	}
	return trimmed
}

func mapRelease(raw mbRelease) domain.Release {
	relCreditStr, relArtistIDs := parseArtistCredit(raw.ArtistCredit)
	rel := domain.Release{
		MBID:           domain.NormalizeMBID(raw.ID),
		Title:          strings.TrimSpace(raw.Title),
		ArtistCredit:   relCreditStr,
		ArtistMBIDs:    relArtistIDs,
		Country:        strings.ToUpper(strings.TrimSpace(raw.Country)),
		Status:         strings.TrimSpace(raw.Status),
		Disambiguation: strings.TrimSpace(raw.Disambiguation),
		ReleaseDate:    strings.TrimSpace(raw.Date),
	}
	if raw.ReleaseGroup != nil {
		rel.ReleaseGroupMBID = domain.NormalizeMBID(raw.ReleaseGroup.ID)
	}
	for _, li := range raw.LabelInfo {
		if rel.CatalogNumber == "" && strings.TrimSpace(li.CatalogNumber) != "" {
			rel.CatalogNumber = strings.TrimSpace(li.CatalogNumber)
		}
		if rel.Label == "" && li.Label != nil && strings.TrimSpace(li.Label.Name) != "" {
			rel.Label = strings.TrimSpace(li.Label.Name)
			rel.LabelMBID = domain.NormalizeMBID(li.Label.ID)
		}
	}
	rel.Tracks, rel.Format = mapReleaseMediaTracks(raw.Media, relCreditStr, relArtistIDs)
	rel.DiscCount = len(raw.Media)
	return rel
}

func mapReleaseMediaTracks(media []mbMedium, relCreditStr string, relArtistIDs []string) ([]domain.TrackManifest, string) {
	var tracks []domain.TrackManifest
	var format string
	for idx, med := range media {
		discNum := med.Position
		if discNum <= 0 {
			discNum = idx + 1
		}
		if format == "" && strings.TrimSpace(med.Format) != "" {
			format = strings.TrimSpace(med.Format)
		}
		for tIdx, tr := range med.Tracks {
			tracks = append(tracks, mapReleaseTrack(discNum, tIdx, tr, relCreditStr, relArtistIDs))
		}
	}
	return tracks, format
}

func mapReleaseTrack(discNum, tIdx int, tr mbTrack, relCreditStr string, relArtistIDs []string) domain.TrackManifest {
	pos := tr.Position
	if pos <= 0 {
		pos = tIdx + 1
	}
	title := strings.TrimSpace(tr.Title)
	var recMBID string
	var isrcs []string
	dur := tr.Length
	if tr.Recording != nil {
		recMBID = domain.NormalizeMBID(tr.Recording.ID)
		isrcs = append([]string(nil), tr.Recording.ISRCs...)
		if title == "" {
			title = strings.TrimSpace(tr.Recording.Title)
		}
		if dur <= 0 {
			dur = tr.Recording.Length
		}
	}
	trackCredit, trackArtistIDs := parseArtistCredit(tr.ArtistCredit)
	if trackCredit == "" && tr.Recording != nil {
		trackCredit, trackArtistIDs = parseArtistCredit(tr.Recording.ArtistCredit)
	}
	if trackCredit == "" {
		trackCredit = relCreditStr
		trackArtistIDs = relArtistIDs
	}
	return domain.TrackManifest{
		DiscNumber:       discNum,
		Position:         pos,
		ReleaseTrackMBID: domain.NormalizeMBID(tr.ID),
		RecordingMBID:    recMBID,
		Title:            title,
		ArtistCredit:     trackCredit,
		ArtistMBIDs:      trackArtistIDs,
		DurationMS:       dur,
		ISRCs:            isrcs,
	}
}

func parseArtistCredit(raw []mbArtistCredit) (string, []string) {
	_, credit, ids := parseArtistCreditParts(raw)
	return credit, ids
}

func parseArtistCreditParts(raw []mbArtistCredit) ([]domain.ArtistCreditPart, string, []string) {
	if len(raw) == 0 {
		return nil, "", nil
	}
	parts := make([]domain.ArtistCreditPart, 0, len(raw))
	ids := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, c := range raw {
		name := strings.TrimSpace(c.Name)
		var aid string
		if c.Artist != nil {
			aid = domain.NormalizeMBID(c.Artist.ID)
			if name == "" {
				name = strings.TrimSpace(c.Artist.Name)
			}
		}
		if aid != "" && !seen[aid] {
			seen[aid] = true
			ids = append(ids, aid)
		}
		parts = append(parts, domain.ArtistCreditPart{
			ArtistMBID: aid,
			Name:       name,
			JoinPhrase: c.JoinPhrase,
		})
	}
	return parts, domain.FormatArtistCredit(parts), ids
}

func artistCreditIncludesMBID(raw []mbArtistCredit, targetMBID string) bool {
	norm := domain.NormalizeMBID(targetMBID)
	if norm == "" {
		return false
	}
	for _, c := range raw {
		if c.Artist != nil && domain.NormalizeMBID(c.Artist.ID) == norm {
			return true
		}
	}
	return false
}

func findTranslTracklistingID(rels []mbReleaseRelation, selfMBID string) string {
	bestID := ""
	bestScore := -1
	for _, rel := range rels {
		if !strings.EqualFold(strings.TrimSpace(rel.Type), "transl-tracklisting") {
			continue
		}
		if dir := strings.TrimSpace(rel.Direction); dir != "" && !strings.EqualFold(dir, "forward") {
			continue
		}
		if rel.Release == nil {
			continue
		}
		id, err := domain.ValidateMBID(rel.Release.ID)
		if err != nil || id == selfMBID {
			continue
		}
		score := 0
		if tr := rel.Release.TextRepresentation; tr != nil {
			if strings.EqualFold(strings.TrimSpace(tr.Script), "Latn") {
				score += 2
			}
			if strings.EqualFold(strings.TrimSpace(tr.Language), "eng") {
				score++
			}
		}
		if score > bestScore {
			bestScore = score
			bestID = id
		}
	}
	return bestID
}

func applyPseudoAliases(dst *domain.Release, pseudo domain.Release) {
	type trackKey struct {
		disc int
		pos  int
	}
	byKey := make(map[trackKey]string, len(pseudo.Tracks))
	for _, tr := range pseudo.Tracks {
		if tr.Title != "" {
			byKey[trackKey{disc: tr.DiscNumber, pos: tr.Position}] = tr.Title
		}
	}

	for idx := range dst.Tracks {
		tr := &dst.Tracks[idx]
		alias, ok := byKey[trackKey{disc: tr.DiscNumber, pos: tr.Position}]
		if !ok || alias == "" || strings.EqualFold(alias, tr.Title) {
			continue
		}
		if !domain.ContainsFold(tr.Aliases, alias) {
			tr.Aliases = append(tr.Aliases, alias)
		}
	}
}

func escapeLucene(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

// scoreTextMatch computes a 0-100 Dice-coefficient similarity over normalized character bigrams.
func scoreTextMatch(a, b string) int {
	na := normalizeForMatch(a)
	nb := normalizeForMatch(b)
	if na == "" || nb == "" {
		return 0
	}
	if na == nb {
		return 100
	}
	ba := bigrams(na)
	bb := bigrams(nb)
	if len(ba) == 0 || len(bb) == 0 {
		return 0
	}
	counts := make(map[string]int, len(ba))
	for _, g := range ba {
		counts[g]++
	}
	overlap := 0
	for _, g := range bb {
		if counts[g] > 0 {
			overlap++
			counts[g]--
		}
	}
	return (200 * overlap) / (len(ba) + len(bb))
}

func normalizeForMatch(s string) string {
	trimmed := strings.ToLower(strings.TrimSpace(norm.NFC.String(s)))
	if trimmed == "" {
		return ""
	}
	var buf strings.Builder
	for _, r := range trimmed {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			buf.WriteRune(r)
		}
	}
	if buf.Len() == 0 {
		return trimmed
	}
	return buf.String()
}

func bigrams(s string) []string {
	runes := []rune(s)
	if len(runes) < 2 {
		return nil
	}
	out := make([]string, 0, len(runes)-1)
	for i := 0; i < len(runes)-1; i++ {
		out = append(out, string(runes[i:i+2]))
	}
	return out
}

// GetRecording fetches canonical track metadata for a MusicBrainz recording MBID.
func (c *Client) GetRecording(ctx context.Context, recordingMBID string) (domain.TrackManifest, error) {
	norm := domain.NormalizeMBID(recordingMBID)
	if !domain.IsValidMBID(norm) {
		return domain.TrackManifest{}, fmt.Errorf("invalid recording mbid %q", recordingMBID)
	}
	tm, err := doSingleflight(ctx, &c.sf, "recording:"+norm, defaultTimeout*3, func(sfCtx context.Context) (domain.TrackManifest, error) {
		var raw struct {
			ID           string           `json:"id"`
			Title        string           `json:"title"`
			Length       int              `json:"length"`
			ArtistCredit []mbArtistCredit `json:"artist-credit"`
		}
		params := url.Values{"inc": {"artist-credits"}}
		if err := c.getJSON(sfCtx, "/recording/"+url.PathEscape(norm), params, &raw); err != nil {
			return domain.TrackManifest{}, err
		}
		credit, artistIDs := parseArtistCredit(raw.ArtistCredit)
		return domain.TrackManifest{
			RecordingMBID: domain.FirstNonEmpty(domain.NormalizeMBID(raw.ID), norm),
			Title:         strings.TrimSpace(raw.Title),
			ArtistCredit:  credit,
			ArtistMBIDs:   artistIDs,
			DurationMS:    raw.Length,
		}, nil
	})
	if err != nil {
		return domain.TrackManifest{}, fmt.Errorf("fetch recording %s: %w", norm, err)
	}
	return tm, nil
}

// normalizeLookupISRC strips hyphens/spaces and uppercases an ISRC, returning "" if invalid.
func normalizeLookupISRC(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	code := b.String()
	if len(code) != 12 {
		return ""
	}
	for i := 0; i < 2; i++ {
		if code[i] < 'A' || code[i] > 'Z' {
			return ""
		}
	}
	for i := 5; i < 12; i++ {
		if code[i] < '0' || code[i] > '9' {
			return ""
		}
	}
	return code
}

// LookupISRC queries the MusicBrainz non-MBID /ws/2/isrc/<ISRC>?inc=artist-credits endpoint.
// Note: verified against live MusicBrainz API; responses contain recordings with id, title,
// length, and artist-credit (no embedded releases array).
func (c *Client) LookupISRC(ctx context.Context, isrc string) ([]RecordingSearchHit, error) {
	code := normalizeLookupISRC(isrc)
	if code == "" {
		return nil, fmt.Errorf("invalid ISRC %q", isrc)
	}
	hits, err := doSingleflight(ctx, &c.sf, "isrc:"+code, defaultTimeout*3, func(sfCtx context.Context) ([]RecordingSearchHit, error) {
		var raw struct {
			ISRC       string `json:"isrc"`
			Recordings []struct {
				ID           string           `json:"id"`
				Title        string           `json:"title"`
				Length       int              `json:"length"`
				ArtistCredit []mbArtistCredit `json:"artist-credit"`
			} `json:"recordings"`
		}
		if err := c.getJSON(sfCtx, "/isrc/"+url.PathEscape(code), url.Values{"inc": {"artist-credits"}}, &raw); err != nil {
			return nil, err
		}
		out := make([]RecordingSearchHit, 0, len(raw.Recordings))
		for _, rec := range raw.Recordings {
			credit, artistIDs := parseArtistCredit(rec.ArtistCredit)
			hit := RecordingSearchHit{
				MBID:       domain.NormalizeMBID(rec.ID),
				Title:      strings.TrimSpace(rec.Title),
				ArtistName: credit,
				DurationMS: rec.Length,
			}
			if len(artistIDs) > 0 {
				hit.ArtistMBID = artistIDs[0]
			}
			out = append(out, hit)
		}
		return out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("lookup ISRC %s: %w", code, err)
	}
	return hits, nil
}
