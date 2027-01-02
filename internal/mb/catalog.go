package mb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

// ArtistSearchHit represents ArtistSearchHit data.
type ArtistSearchHit struct {
	MBID           string `json:"mbid"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	Disambiguation string `json:"disambiguation"`
	Country        string `json:"country"`
	Score          int    `json:"score"`
}

// ReleaseGroupHit represents ReleaseGroupHit data.
type ReleaseGroupHit struct {
	MBID             string   `json:"mbid"`
	Title            string   `json:"title"`
	ArtistName       string   `json:"artist_name"`
	ArtistMBID       string   `json:"artist_mbid"`
	PrimaryType      string   `json:"primary_type"`
	SecondaryTypes   []string `json:"secondary_types"`
	FirstReleaseDate string   `json:"first_release_date"`
	Disambiguation   string   `json:"disambiguation"`
	Score            int      `json:"score"`
}

// RecordingSearchHit represents RecordingSearchHit data.
type RecordingSearchHit struct {
	MBID             string `json:"mbid"`
	Title            string `json:"title"`
	ArtistName       string `json:"artist_name"`
	ArtistMBID       string `json:"artist_mbid"`
	ReleaseTitle     string `json:"release_title"`
	ReleaseMBID      string `json:"release_mbid"`
	ReleaseGroupMBID string `json:"release_group_mbid"`
	DurationMS       int    `json:"duration_ms"`
	Score            int    `json:"score"`
}

// CatalogHit represents CatalogHit data.
type CatalogHit struct {
	Kind       string `json:"kind"` // artist | album | single | recording
	MBID       string `json:"mbid"`
	Title      string `json:"title"`
	Subtitle   string `json:"subtitle"`
	ArtistMBID string `json:"artist_mbid,omitempty"`
	Date       string `json:"date,omitempty"`
	CoverURL   string `json:"cover_url,omitempty"`
}

// CatalogSearchResult represents CatalogSearchResult data.
type CatalogSearchResult struct {
	Query      string               `json:"query"`
	TopResult  *CatalogHit          `json:"top_result,omitempty"`
	Artists    []ArtistSearchHit    `json:"artists"`
	Albums     []ReleaseGroupHit    `json:"albums"`
	SinglesEPs []ReleaseGroupHit    `json:"singles_eps"`
	Recordings []RecordingSearchHit `json:"recordings"`
}

// ExternalLink represents ExternalLink data.
type ExternalLink struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	URL   string `json:"url"`
}

// ArtistProfile represents ArtistProfile data.
type ArtistProfile struct {
	MBID           string                `json:"mbid"`
	Name           string                `json:"name"`
	SortName       string                `json:"sort_name,omitempty"`
	Type           string                `json:"type"`
	Disambiguation string                `json:"disambiguation"`
	Country        string                `json:"country"`
	Aliases        []string              `json:"aliases"`
	AliasEntries   []domain.ArtistAlias  `json:"alias_entries,omitempty"`
	Genres         []string              `json:"genres"`
	Tags           []string              `json:"tags"`
	Rating         float64               `json:"rating"`
	RatingVotes    int                   `json:"rating_votes"`
	Bio            string                `json:"bio"`
	BioSource      string                `json:"bio_source"`
	Links          []ExternalLink        `json:"links"`
	ExternalURLs   []string              `json:"external_urls"`
	ImageURLs      []string              `json:"image_urls,omitempty"`
	Albums         []domain.ReleaseGroup `json:"albums"`
	SinglesEPs     []domain.ReleaseGroup `json:"singles_eps"`
	Compilations   []domain.ReleaseGroup `json:"compilations"`
	LiveBootlegs   []domain.ReleaseGroup `json:"live_bootlegs"`
	AppearsOn      []domain.ReleaseGroup `json:"appears_on"`
}

// GetArtistProfile fetches artist metadata, tags, external links, and release groups
// in a single MusicBrainz API call using inc= joins (no N+1 per-release requests).
type mbArtistProfileResp struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	SortName       string `json:"sort-name"`
	Type           string `json:"type"`
	Disambiguation string `json:"disambiguation"`
	Country        string `json:"country"`
	Aliases        []struct {
		Name     string `json:"name"`
		SortName string `json:"sort-name"`
		Locale   string `json:"locale"`
		Type     string `json:"type"`
		Primary  bool   `json:"primary"`
	} `json:"aliases"`
	Genres []struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	} `json:"genres"`
	Tags []struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	} `json:"tags"`
	Rating struct {
		Value      float64 `json:"value"`
		VotesCount int     `json:"votes-count"`
	} `json:"rating"`
	Relations []struct {
		Type string `json:"type"`
		URL  struct {
			Resource string `json:"resource"`
		} `json:"url"`
	} `json:"relations"`
	ReleaseGroups []struct {
		ID               string           `json:"id"`
		Title            string           `json:"title"`
		PrimaryType      string           `json:"primary-type"`
		SecondaryTypes   []string         `json:"secondary-types"`
		FirstReleaseDate string           `json:"first-release-date"`
		ArtistCredit     []mbArtistCredit `json:"artist-credit"`
	} `json:"release-groups"`
}

// GetArtistProfile implements GetArtistProfile.
func (c *Client) GetArtistProfile(ctx context.Context, mbid string) (ArtistProfile, error) {
	return c.getArtistProfile(ctx, mbid, true)
}

// GetArtistBasic fetches artist metadata, aliases, genres, tags, and external links
// without the 25-item release-groups lookup preview.
func (c *Client) GetArtistBasic(ctx context.Context, mbid string) (ArtistProfile, error) {
	return c.getArtistProfile(ctx, mbid, false)
}

func (c *Client) getArtistProfile(ctx context.Context, mbid string, includeReleaseGroups bool) (ArtistProfile, error) {
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return ArtistProfile{}, fmt.Errorf("invalid artist mbid %q", mbid)
	}
	if includeReleaseGroups && c.artistProfileCache != nil {
		if cached, ok := c.artistProfileCache.Get(norm); ok {
			return cached, nil
		}
	}

	inc := "aliases+genres+url-rels+ratings+tags"
	sfKey := "artist_basic:" + norm
	if includeReleaseGroups {
		inc = "aliases+genres+url-rels+ratings+release-groups+artist-credits+tags"
		sfKey = "artist_profile:" + norm
	}

	prof, err := doSingleflight(ctx, &c.sf, sfKey, defaultTimeout*3, func(sfCtx context.Context) (ArtistProfile, error) {
		var resp mbArtistProfileResp
		params := url.Values{"inc": {inc}}
		if gErr := c.getJSON(sfCtx, "/artist/"+norm, params, &resp); gErr != nil {
			return ArtistProfile{}, gErr
		}

		prof := buildArtistProfileFromResp(norm, resp)
		wikiURL, wikidataURL := collectArtistLinks(&prof, resp)
		if bio, srcURL := c.fetchArtistBio(sfCtx, wikiURL, wikidataURL); bio != "" {
			prof.Bio = bio
			prof.BioSource = srcURL
		}
		if includeReleaseGroups {
			appendArtistReleaseGroups(&prof, norm, resp)
			domain.Debugf("musicbrainz: artist_profile=%s name=%q albums=%d singles_eps=%d bio_len=%d", norm, prof.Name, len(prof.Albums), len(prof.SinglesEPs), len(prof.Bio))
			if c.artistProfileCache != nil {
				c.artistProfileCache.Set(norm, prof)
			}
		} else {
			domain.Debugf("musicbrainz: artist_basic=%s name=%q bio_len=%d", norm, prof.Name, len(prof.Bio))
		}
		return prof, nil
	})
	if err != nil {
		return ArtistProfile{}, fmt.Errorf("fetch artist profile %s: %w", norm, err)
	}
	return prof, nil
}

func appendArtistAliasVariant(prof *ArtistProfile, seen map[string]bool, raw string) {
	n := strings.TrimSpace(raw)
	if n == "" || strings.EqualFold(n, prof.Name) {
		return
	}
	key := strings.ToLower(n)
	if seen[key] || len(prof.Aliases) >= 16 {
		return
	}
	seen[key] = true
	prof.Aliases = append(prof.Aliases, n)
}

func appendInvertedSortName(prof *ArtistProfile, seen map[string]bool, sortName string) {
	appendArtistAliasVariant(prof, seen, sortName)
	parts := strings.SplitN(strings.TrimSpace(sortName), ",", 2)
	if len(parts) == 2 {
		first := strings.TrimSpace(parts[1])
		last := strings.TrimSpace(parts[0])
		if first != "" && last != "" {
			appendArtistAliasVariant(prof, seen, first+" "+last)
		}
	}
}

func buildArtistProfileFromResp(norm string, resp mbArtistProfileResp) ArtistProfile {
	prof := ArtistProfile{
		MBID:           norm,
		Name:           strings.TrimSpace(resp.Name),
		SortName:       strings.TrimSpace(resp.SortName),
		Type:           strings.TrimSpace(resp.Type),
		Disambiguation: strings.TrimSpace(resp.Disambiguation),
		Country:        strings.TrimSpace(resp.Country),
		Rating:         resp.Rating.Value,
		RatingVotes:    resp.Rating.VotesCount,
	}
	seenAlias := make(map[string]bool)
	appendInvertedSortName(&prof, seenAlias, prof.SortName)
	for _, al := range resp.Aliases {
		n := strings.TrimSpace(al.Name)
		sn := strings.TrimSpace(al.SortName)
		if n != "" {
			prof.AliasEntries = append(prof.AliasEntries, domain.ArtistAlias{
				Name:     n,
				SortName: sn,
				Locale:   strings.TrimSpace(al.Locale),
				Type:     strings.TrimSpace(al.Type),
				Primary:  al.Primary,
			})
		}
		appendArtistAliasVariant(&prof, seenAlias, n)
		appendInvertedSortName(&prof, seenAlias, sn)
	}
	seenGenre := make(map[string]bool)
	for _, g := range resp.Genres {
		if n := strings.TrimSpace(g.Name); n != "" {
			k := strings.ToLower(n)
			if seenGenre[k] {
				continue
			}
			seenGenre[k] = true
			prof.Genres = append(prof.Genres, n)
			if len(prof.Genres) >= 8 {
				break
			}
		}
	}
	seenTag := make(map[string]bool)
	for _, t := range resp.Tags {
		if len(prof.Tags) >= 8 {
			break
		}
		if name := strings.TrimSpace(t.Name); name != "" {
			k := strings.ToLower(name)
			if seenGenre[k] || seenTag[k] {
				continue
			}
			seenTag[k] = true
			prof.Tags = append(prof.Tags, name)
		}
	}
	return prof
}

func collectArtistLinks(prof *ArtistProfile, resp mbArtistProfileResp) (wikiURL, wikidataURL string) {
	seenURL := make(map[string]bool)
	for _, rel := range resp.Relations {
		u := strings.TrimSpace(rel.URL.Resource)
		if u == "" || seenURL[u] {
			continue
		}
		seenURL[u] = true
		prof.ExternalURLs = append(prof.ExternalURLs, u)
		link := classifyExternalLink(rel.Type, u)
		prof.Links = append(prof.Links, link)
		if strings.EqualFold(rel.Type, "image") || strings.EqualFold(rel.Type, "picture") || strings.Contains(strings.ToLower(u), "commons.wikimedia.org") || strings.Contains(strings.ToLower(u), "upload.wikimedia.org") {
			prof.ImageURLs = append(prof.ImageURLs, u)
		}
		if link.Kind == "wikipedia" && wikiURL == "" {
			wikiURL = u
		} else if link.Kind == "wikidata" && wikidataURL == "" {
			wikidataURL = u
		}
	}
	return wikiURL, wikidataURL
}

// appendArtistReleaseGroups maps release groups embedded in a /ws/2/artist lookup response.
// Note: MusicBrainz caps lookup inc=release-groups at 25 entities ordered alphabetically by gid,
// so callers needing a full discography must paginate via ListArtistReleaseGroups.
// Retained on GetArtistProfile because catalog_artists.go relies on this preview for ArtistDetailView.Profile.
func appendArtistReleaseGroups(prof *ArtistProfile, norm string, resp mbArtistProfileResp) {
	for _, rg := range resp.ReleaseGroups {
		parts, credit, _ := parseArtistCreditParts(rg.ArtistCredit)
		if credit == "" {
			credit = prof.Name
		}
		item := domain.ReleaseGroup{
			MBID:              domain.NormalizeMBID(rg.ID),
			ArtistMBID:        norm,
			Title:             strings.TrimSpace(rg.Title),
			PrimaryType:       strings.TrimSpace(rg.PrimaryType),
			SecondaryTypes:    rg.SecondaryTypes,
			FirstReleaseDate:  strings.TrimSpace(rg.FirstReleaseDate),
			ArtistCredit:      credit,
			ArtistCreditParts: parts,
		}
		switch ClassifyReleaseGroup(item) {
		case "album":
			prof.Albums = append(prof.Albums, item)
		case "single_ep":
			prof.SinglesEPs = append(prof.SinglesEPs, item)
		case "compilation":
			prof.Compilations = append(prof.Compilations, item)
		case "live_bootleg":
			prof.LiveBootlegs = append(prof.LiveBootlegs, item)
		default:
			prof.AppearsOn = append(prof.AppearsOn, item)
		}
	}
}

// ClassifyReleaseGroup maps a MusicBrainz release group to a UI discography section.
func ClassifyReleaseGroup(rg domain.ReleaseGroup) string {
	for _, sec := range rg.SecondaryTypes {
		s := strings.ToLower(strings.TrimSpace(sec))
		switch s {
		case "live", "bootleg":
			return "live_bootleg"
		case "compilation", "soundtrack", "remix", "dj-mix", "mixtape/street":
			return "compilation"
		}
	}
	switch strings.ToLower(strings.TrimSpace(rg.PrimaryType)) {
	case "single", "ep":
		return "single_ep"
	case "album":
		return "album"
	default:
		return "appears_on"
	}
}

// SearchArtists queries MusicBrainz artists with bounded retries and an unfielded fallback on zero hits.
func (c *Client) SearchArtists(ctx context.Context, query string, limit int) ([]ArtistSearchHit, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 25 {
		limit = 8
	}
	limitStr := strconv.Itoa(limit)
	var artistResp struct {
		Artists []struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			Type           string `json:"type"`
			Disambiguation string `json:"disambiguation"`
			Country        string `json:"country"`
			Score          int    `json:"score"`
		} `json:"artists"`
	}
	artistQuery := BuildArtistSearchQuery(trimmed)
	primaryCtx, primaryCancel := context.WithTimeout(WithMaxBusyRetries(ctx, min(maxBusyRetriesFromContext(ctx, 1), 1)), 10*time.Second)
	err := c.getJSON(primaryCtx, "/artist", url.Values{"query": {artistQuery}, "limit": {limitStr}}, &artistResp)
	primaryCancel()
	if err != nil {
		return nil, err
	}
	if len(artistResp.Artists) == 0 {
		// Fall back to an unfielded query so MusicBrainz can match across alternate
		// indexed fields or tokenization when the fielded query returns zero hits.
		if fallbackQuery := quoteMBFreeQuery(trimmed); fallbackQuery != "" && fallbackQuery != artistQuery {
			fbCtx, fbCancel := context.WithTimeout(WithMaxBusyRetries(ctx, 0), 8*time.Second)
			_ = c.getJSON(fbCtx, "/artist", url.Values{"query": {fallbackQuery}, "limit": {limitStr}}, &artistResp)
			fbCancel()
		}
	}
	out := make([]ArtistSearchHit, 0, len(artistResp.Artists))
	for _, a := range artistResp.Artists {
		out = append(out, ArtistSearchHit{
			MBID:           domain.NormalizeMBID(a.ID),
			Name:           strings.TrimSpace(a.Name),
			Type:           strings.TrimSpace(a.Type),
			Disambiguation: strings.TrimSpace(a.Disambiguation),
			Country:        strings.TrimSpace(a.Country),
			Score:          a.Score,
		})
	}
	return out, nil
}

// SearchCatalog searches artists, release groups, and recordings for /search.
func (c *Client) SearchCatalog(ctx context.Context, query string) (CatalogSearchResult, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return CatalogSearchResult{}, nil
	}
	key := strings.ToLower(trimmed)
	if c.catalogSearchCache != nil {
		if cached, ok := c.catalogSearchCache.Get(key); ok {
			return cached, nil
		}
	}
	if c.catalogSearchPartialCache != nil {
		if cached, ok := c.catalogSearchPartialCache.Get(key); ok {
			return cached, nil
		}
	}

	out := CatalogSearchResult{Query: trimmed}
	var searchErrs []error

	artists, err := c.SearchArtists(ctx, trimmed, 8)
	if err != nil {
		searchErrs = append(searchErrs, err)
	} else {
		out.Artists = artists
	}

	var rgResp struct {
		ReleaseGroups []struct {
			ID               string           `json:"id"`
			Title            string           `json:"title"`
			PrimaryType      string           `json:"primary-type"`
			SecondaryTypes   []string         `json:"secondary-types"`
			FirstReleaseDate string           `json:"first-release-date"`
			Disambiguation   string           `json:"disambiguation"`
			Score            int              `json:"score"`
			ArtistCredit     []mbArtistCredit `json:"artist-credit"`
		} `json:"release-groups"`
	}
	rgQuery := quoteMBFreeQuery(trimmed)
	rgCtx, rgCancel := context.WithTimeout(WithMaxBusyRetries(ctx, min(maxBusyRetriesFromContext(ctx, 1), 1)), 10*time.Second)
	if err := c.getJSON(rgCtx, "/release-group", url.Values{"query": {rgQuery}, "limit": {"12"}}, &rgResp); err != nil {
		searchErrs = append(searchErrs, err)
	}
	rgCancel()
	for _, rg := range rgResp.ReleaseGroups {
		artistName, artistIDs := parseArtistCredit(rg.ArtistCredit)
		var artistMBID string
		if len(artistIDs) > 0 {
			artistMBID = artistIDs[0]
		}
		hit := ReleaseGroupHit{
			MBID:             domain.NormalizeMBID(rg.ID),
			Title:            strings.TrimSpace(rg.Title),
			ArtistName:       artistName,
			ArtistMBID:       artistMBID,
			PrimaryType:      strings.TrimSpace(rg.PrimaryType),
			SecondaryTypes:   rg.SecondaryTypes,
			FirstReleaseDate: strings.TrimSpace(rg.FirstReleaseDate),
			Disambiguation:   strings.TrimSpace(rg.Disambiguation),
			Score:            rg.Score,
		}
		if strings.EqualFold(hit.PrimaryType, "Single") || strings.EqualFold(hit.PrimaryType, "EP") {
			out.SinglesEPs = append(out.SinglesEPs, hit)
		} else {
			out.Albums = append(out.Albums, hit)
		}
	}

	recCtx, recCancel := context.WithTimeout(WithMaxBusyRetries(ctx, 0), 8*time.Second)
	recs, err := c.SearchRecordings(recCtx, trimmed, 10)
	recCancel()
	if err != nil {
		searchErrs = append(searchErrs, err)
	} else {
		out.Recordings = recs
	}
	if len(out.Artists) == 0 && len(out.Albums) == 0 && len(out.SinglesEPs) == 0 && len(out.Recordings) == 0 && len(searchErrs) > 0 {
		return CatalogSearchResult{}, searchErrs[0]
	}

	out.TopResult = pickTopCatalogResult(normalizeForMatch(trimmed), out)

	domain.Debugf("musicbrainz: search_catalog query=%q artists=%d albums=%d recordings=%d errs=%d", trimmed, len(out.Artists), len(out.Albums), len(out.Recordings), len(searchErrs))
	if len(searchErrs) == 0 {
		if c.catalogSearchCache != nil {
			c.catalogSearchCache.Set(key, out)
		}
		if c.catalogSearchPartialCache != nil {
			c.catalogSearchPartialCache.Delete(key)
		}
	} else if c.catalogSearchPartialCache != nil {
		// Cache partial hits briefly so follow-up reloads do not re-fire all 3-4 sub-queries.
		c.catalogSearchPartialCache.Set(key, out)
	}
	return out, nil
}

func pickTopCatalogResult(normQuery string, out CatalogSearchResult) *CatalogHit {
	var bestTop *CatalogHit
	bestTopRank := -1
	considerTop := func(exact bool, score int, hit CatalogHit) {
		rank := score
		if exact {
			rank += 1000
		}
		if rank > bestTopRank {
			bestTopRank = rank
			h := hit
			bestTop = &h
		}
	}
	if len(out.Artists) > 0 {
		a := out.Artists[0]
		considerTop(normQuery != "" && normalizeForMatch(a.Name) == normQuery, a.Score, CatalogHit{
			Kind:     "artist",
			MBID:     a.MBID,
			Title:    a.Name,
			Subtitle: strings.TrimSpace(a.Type + " " + a.Disambiguation),
		})
	}
	if len(out.Albums) > 0 {
		al := out.Albums[0]
		considerTop(normQuery != "" && normalizeForMatch(al.Title) == normQuery, al.Score, CatalogHit{
			Kind:       "album",
			MBID:       al.MBID,
			Title:      al.Title,
			Subtitle:   al.ArtistName,
			ArtistMBID: al.ArtistMBID,
			Date:       al.FirstReleaseDate,
		})
	}
	if len(out.SinglesEPs) > 0 {
		sg := out.SinglesEPs[0]
		considerTop(normQuery != "" && normalizeForMatch(sg.Title) == normQuery, sg.Score, CatalogHit{
			Kind:       "album",
			MBID:       sg.MBID,
			Title:      sg.Title,
			Subtitle:   sg.ArtistName,
			ArtistMBID: sg.ArtistMBID,
			Date:       sg.FirstReleaseDate,
		})
	}
	if len(out.Recordings) > 0 {
		r := out.Recordings[0]
		considerTop(normQuery != "" && normalizeForMatch(r.Title) == normQuery, r.Score, CatalogHit{
			Kind:       "recording",
			MBID:       r.MBID,
			Title:      r.Title,
			Subtitle:   r.ArtistName,
			ArtistMBID: r.ArtistMBID,
		})
	}
	return bestTop
}

// SearchReleases queries MusicBrainz releases for album-level matching.
func (c *Client) SearchReleases(ctx context.Context, query string, limit int) ([]domain.Release, error) {
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	var resp struct {
		Releases []struct {
			ID           string `json:"id"`
			Title        string `json:"title"`
			Date         string `json:"date"`
			Country      string `json:"country"`
			Status       string `json:"status"`
			ReleaseGroup struct {
				ID string `json:"id"`
			} `json:"release-group"`
			ArtistCredit []struct {
				Name       string `json:"name"`
				JoinPhrase string `json:"joinphrase"`
				Artist     struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"artist"`
			} `json:"artist-credit"`
			Media []struct {
				Format     string `json:"format"`
				TrackCount int    `json:"track-count"`
			} `json:"media"`
		} `json:"releases"`
	}
	rawQuery := strings.TrimSpace(query)
	allowDismax := !isFieldedLuceneQuery(rawQuery) && containsLuceneSpecial(rawQuery)
	err := c.getJSON(ctx, "/release", url.Values{"query": {rawQuery}, "limit": {strconv.Itoa(limit)}}, &resp)
	if allowDismax && shouldRetryDismax(err, len(resp.Releases)) {
		if fErr := c.getJSON(ctx, "/release", url.Values{"query": {rawQuery}, "limit": {strconv.Itoa(limit)}, "dismax": {"true"}}, &resp); fErr == nil {
			err = nil
		} else if err == nil {
			err = fErr
		}
	}
	if err != nil {
		return nil, err
	}
	out := make([]domain.Release, 0, len(resp.Releases))
	for _, r := range resp.Releases {
		var parts []domain.ArtistCreditPart
		var ids []string
		for _, ac := range r.ArtistCredit {
			name := ac.Name
			if name == "" {
				name = ac.Artist.Name
			}
			parts = append(parts, domain.ArtistCreditPart{ArtistMBID: domain.NormalizeMBID(ac.Artist.ID), Name: name, JoinPhrase: ac.JoinPhrase})
			if id := domain.NormalizeMBID(ac.Artist.ID); domain.IsValidMBID(id) {
				ids = append(ids, id)
			}
		}
		var format string
		trackCount := 0
		for i, m := range r.Media {
			if i == 0 {
				format = m.Format
			}
			trackCount += m.TrackCount
		}
		out = append(out, domain.Release{
			MBID:             domain.NormalizeMBID(r.ID),
			ReleaseGroupMBID: domain.NormalizeMBID(r.ReleaseGroup.ID),
			Title:            strings.TrimSpace(r.Title),
			ArtistCredit:     domain.FormatArtistCredit(parts),
			ArtistMBIDs:      ids,
			Country:          strings.TrimSpace(r.Country),
			Status:           strings.TrimSpace(r.Status),
			Format:           strings.TrimSpace(format),
			ReleaseDate:      strings.TrimSpace(r.Date),
			TrackCount:       trackCount,
		})
	}
	return out, nil
}

// SearchRecordings queries MusicBrainz recordings for track-level matching.
func (c *Client) SearchRecordings(ctx context.Context, query string, limit int) ([]RecordingSearchHit, error) {
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	var resp struct {
		Recordings []struct {
			ID           string           `json:"id"`
			Title        string           `json:"title"`
			Length       int              `json:"length"`
			Score        int              `json:"score"`
			ArtistCredit []mbArtistCredit `json:"artist-credit"`
			Releases     []struct {
				ID           string `json:"id"`
				Title        string `json:"title"`
				ReleaseGroup struct {
					ID string `json:"id"`
				} `json:"release-group"`
			} `json:"releases"`
		} `json:"recordings"`
	}
	rawQuery := strings.TrimSpace(query)
	recQuery := rawQuery
	allowDismax := !isFieldedLuceneQuery(rawQuery) && containsLuceneSpecial(rawQuery)
	if allowDismax {
		recQuery = `"` + escapeLucenePhrase(rawQuery) + `"`
	}
	err := c.getJSON(ctx, "/recording", url.Values{"query": {recQuery}, "limit": {strconv.Itoa(limit)}}, &resp)
	if allowDismax && shouldRetryDismax(err, len(resp.Recordings)) {
		if fErr := c.getJSON(ctx, "/recording", url.Values{"query": {rawQuery}, "limit": {strconv.Itoa(limit)}, "dismax": {"true"}}, &resp); fErr == nil {
			err = nil
		} else if err == nil {
			err = fErr
		}
	}
	if err != nil {
		return nil, err
	}
	out := make([]RecordingSearchHit, 0, len(resp.Recordings))
	for _, r := range resp.Recordings {
		hit := RecordingSearchHit{
			MBID:       domain.NormalizeMBID(r.ID),
			Title:      strings.TrimSpace(r.Title),
			DurationMS: r.Length,
			Score:      r.Score,
		}
		credit, artistIDs := parseArtistCredit(r.ArtistCredit)
		hit.ArtistName = credit
		if len(artistIDs) > 0 {
			hit.ArtistMBID = artistIDs[0]
		}
		if len(r.Releases) > 0 {
			hit.ReleaseMBID = domain.NormalizeMBID(r.Releases[0].ID)
			hit.ReleaseTitle = strings.TrimSpace(r.Releases[0].Title)
			hit.ReleaseGroupMBID = domain.NormalizeMBID(r.Releases[0].ReleaseGroup.ID)
		}
		out = append(out, hit)
	}
	return out, nil
}

func shouldRetryDismax(err error, resultCount int) bool {
	if err == nil {
		return resultCount == 0
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		// Only retry Lucene/Solr syntax rejections (HTTP 400); never burst-retry 429/5xx.
		return apiErr.StatusCode == http.StatusBadRequest
	}
	return false
}

func hostMatchesDomain(host, target string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	t := strings.ToLower(strings.TrimSpace(target))
	return h == t || strings.HasSuffix(h, "."+t)
}

func classifyExternalLink(relType, rawURL string) ExternalLink {
	var host string
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	kind := strings.ToLower(strings.TrimSpace(relType))
	label := relType
	switch {
	case hostMatchesDomain(host, "bandcamp.com"):
		kind, label = "bandcamp", "Bandcamp"
	case hostMatchesDomain(host, "discogs.com"):
		kind, label = "discogs", "Discogs"
	case hostMatchesDomain(host, "vgmdb.net"):
		kind, label = "vgmdb", "VGMdb"
	case hostMatchesDomain(host, "rateyourmusic.com"):
		kind, label = "rateyourmusic", "RateYourMusic"
	case hostMatchesDomain(host, "open.spotify.com"):
		kind, label = "spotify", "Spotify"
	case hostMatchesDomain(host, "youtube.com") || hostMatchesDomain(host, "youtu.be"):
		kind, label = "youtube", "YouTube"
	case hostMatchesDomain(host, "last.fm"):
		kind, label = "lastfm", "Last.fm"
	case hostMatchesDomain(host, "listenbrainz.org"):
		kind, label = "listenbrainz", "ListenBrainz"
	case hostMatchesDomain(host, "wikidata.org"):
		kind, label = "wikidata", "Wikidata"
	case hostMatchesDomain(host, "wikipedia.org"):
		kind, label = "wikipedia", "Wikipedia"
	case hostMatchesDomain(host, "music.apple.com"):
		kind, label = "apple_music", "Apple Music"
	case hostMatchesDomain(host, "deezer.com"):
		kind, label = "deezer", "Deezer"
	case hostMatchesDomain(host, "tidal.com"):
		kind, label = "tidal", "Tidal"
	case hostMatchesDomain(host, "soundcloud.com"):
		kind, label = "soundcloud", "SoundCloud"
	case strings.EqualFold(kind, "official homepage"):
		kind, label = "official", "Official Site"
	default:
		if label == "" {
			label = "Link"
		}
	}
	return ExternalLink{Kind: kind, Label: label, URL: rawURL}
}

func (c *Client) fetchArtistBio(ctx context.Context, wikiURL, wikidataURL string) (string, string) {
	if httpclient.IsInteractivePriority(ctx) {
		return "", wikiURL
	}
	if wikiURL == "" && wikidataURL != "" {
		wikiURL = c.resolveWikidataWikipediaURL(ctx, wikidataURL)
	}
	if wikiURL == "" {
		return "", ""
	}
	u, err := url.Parse(strings.TrimSpace(wikiURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !hostMatchesDomain(u.Hostname(), "wikipedia.org") {
		return "", ""
	}
	title := strings.TrimPrefix(u.Path, "/wiki/")
	if title == "" || title == u.Path {
		return "", ""
	}
	apiURL := fmt.Sprintf("https://%s/api/rest_v1/page/summary/%s", u.Hostname(), url.PathEscape(title))
	if _, err := httpclient.ValidateExternalURL(apiURL); err != nil {
		return "", ""
	}
	var payload struct {
		Extract string `json:"extract"`
	}
	if err := httpclient.DoJSON(ctx, c.httpClient, httpclient.JSONRequest{
		URL:      apiURL,
		Headers:  map[string]string{"User-Agent": c.userAgent, "Accept": "application/json"},
		MaxBytes: 1 << 20,
		Budget:   c.budget,
		Provider: "wikipedia",
		Spacing:  500 * time.Millisecond,
	}, &payload); err != nil {
		return "", ""
	}
	return strings.TrimSpace(payload.Extract), wikiURL
}

func (c *Client) resolveWikidataWikipediaURL(ctx context.Context, wikidataURL string) string {
	idx := strings.LastIndex(strings.TrimRight(wikidataURL, "/"), "/")
	if idx < 0 {
		return ""
	}
	qid := strings.TrimSpace(wikidataURL[idx+1:])
	if !strings.HasPrefix(qid, "Q") {
		return ""
	}
	apiURL := "https://www.wikidata.org/wiki/Special:EntityData/" + url.PathEscape(qid) + ".json"
	var doc struct {
		Entities map[string]struct {
			Sitelinks map[string]struct {
				Title string `json:"title"`
				URL   string `json:"url"`
			} `json:"sitelinks"`
		} `json:"entities"`
	}
	if err := httpclient.DoJSON(ctx, c.httpClient, httpclient.JSONRequest{
		URL:      apiURL,
		Headers:  map[string]string{"User-Agent": c.userAgent},
		MaxBytes: 2 << 20,
		Budget:   c.budget,
		Provider: "wikidata",
		Spacing:  500 * time.Millisecond,
	}, &doc); err != nil {
		return ""
	}
	ent, ok := doc.Entities[qid]
	if !ok {
		return ""
	}
	if en, ok := ent.Sitelinks["enwiki"]; ok {
		if en.URL != "" {
			return en.URL
		}
		if en.Title != "" {
			return "https://en.wikipedia.org/wiki/" + strings.ReplaceAll(en.Title, " ", "_")
		}
	}
	for site, sl := range ent.Sitelinks {
		if !strings.HasSuffix(site, "wiki") || site == "commonswiki" {
			continue
		}
		if sl.URL != "" {
			return sl.URL
		}
		if sl.Title != "" {
			lang := strings.TrimSuffix(site, "wiki")
			if lang != "" {
				return "https://" + lang + ".wikipedia.org/wiki/" + strings.ReplaceAll(sl.Title, " ", "_")
			}
		}
	}
	return ""
}

var luceneSpecialReplacer = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	`+`, `\+`,
	`-`, `\-`,
	`!`, `\!`,
	`&`, `\&`,
	`|`, `\|`,
	`(`, `\(`,
	`)`, `\)`,
	`{`, `\{`,
	`}`, `\}`,
	`[`, `\[`,
	`]`, `\]`,
	`^`, `\^`,
	`~`, `\~`,
	`*`, `\*`,
	`?`, `\?`,
	`:`, `\:`,
	`/`, `\/`,
)

func escapeLucenePhrase(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func containsLuceneSpecial(s string) bool {
	return strings.ContainsAny(s, `+\-&|!(){}[]^"~*?:\/`)
}

var fieldedLuceneQueryRe = regexp.MustCompile(`(?i)(?:^|\s)(?:artist|alias|sortname|release|recording|rgid|arid|reid|mbid):`)

func isFieldedLuceneQuery(q string) bool {
	return fieldedLuceneQueryRe.MatchString(q)
}

// BuildArtistSearchQuery builds a MusicBrainz artist search query across canonical name,
// alias, and sort-name fields so romanized and alternate names match alongside exact names.
// Lucene operators such as '+', '!', or '/' (e.g. "E+E") are escaped inside quotes.
func BuildArtistSearchQuery(artist string) string {
	trimmed := strings.TrimSpace(artist)
	if trimmed == "" {
		return ""
	}
	if isFieldedLuceneQuery(trimmed) {
		return trimmed
	}
	var quoted string
	if containsLuceneSpecial(trimmed) {
		quoted = `"` + luceneSpecialReplacer.Replace(trimmed) + `"`
	} else {
		quoted = `"` + escapeLucenePhrase(trimmed) + `"`
	}
	if !containsLuceneSpecial(trimmed) && !strings.ContainsAny(trimmed, " \t\n\r") {
		return fmt.Sprintf(`(artist:%s^3 OR alias:%s^2 OR sortname:%s^2 OR artist:%s)`, quoted, quoted, quoted, trimmed)
	}
	return fmt.Sprintf(`(artist:%s^3 OR alias:%s^2 OR sortname:%s^2)`, quoted, quoted, quoted)
}

func quoteMBFreeQuery(q string) string {
	trimmed := strings.TrimSpace(q)
	if trimmed == "" || isFieldedLuceneQuery(trimmed) {
		return trimmed
	}
	if containsLuceneSpecial(trimmed) {
		return `"` + luceneSpecialReplacer.Replace(trimmed) + `"`
	}
	return trimmed
}

// BuildReleaseSearchQuery builds a fielded MusicBrainz Lucene query from artist and album title.
func BuildReleaseSearchQuery(artist, album string) string {
	artist = escapeLucenePhrase(artist)
	album = escapeLucenePhrase(album)
	switch {
	case album != "" && artist != "":
		return fmt.Sprintf(`release:"%s" AND artist:"%s"`, album, artist)
	case album != "":
		return fmt.Sprintf(`release:"%s"`, album)
	case artist != "":
		return fmt.Sprintf(`artist:"%s"`, artist)
	default:
		return ""
	}
}

// RankReleaseMatches sorts MusicBrainz release candidates by artist similarity, title match, and track count.
func RankReleaseMatches(rels []domain.Release, artist, album string, trackCount int) []domain.Release {
	if len(rels) <= 1 {
		return rels
	}
	wantArtist := normReleaseMatchText(artist)
	wantAlbum := normReleaseMatchText(album)
	out := make([]domain.Release, len(rels))
	copy(out, rels)
	sort.SliceStable(out, func(i, j int) bool {
		return scoreReleaseMatch(out[i], wantArtist, wantAlbum, trackCount) > scoreReleaseMatch(out[j], wantArtist, wantAlbum, trackCount)
	})
	return out
}

func normReleaseMatchText(s string) string {
	s = norm.NFC.String(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		r = unicode.ToLower(r)
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == ' ' {
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func scoreReleaseMatch(r domain.Release, wantArtist, wantAlbum string, trackCount int) int {
	score := 0
	gotArtist := normReleaseMatchText(r.ArtistCredit)
	gotAlbum := normReleaseMatchText(r.Title)
	if wantArtist != "" {
		switch {
		case gotArtist == wantArtist:
			score += 50
		case strings.Contains(gotArtist, wantArtist) || strings.Contains(wantArtist, gotArtist):
			score += 30
		default:
			for _, tok := range strings.Fields(wantArtist) {
				if len(tok) > 1 && strings.Contains(gotArtist, tok) {
					score += 10
				}
			}
		}
	}
	if wantAlbum != "" {
		switch {
		case gotAlbum == wantAlbum:
			score += 40
		case strings.Contains(gotAlbum, wantAlbum) || strings.Contains(wantAlbum, gotAlbum):
			score += 20
		}
	}
	if trackCount > 0 && r.TrackCount > 0 {
		diff := r.TrackCount - trackCount
		if diff < 0 {
			diff = -diff
		}
		switch {
		case diff == 0:
			score += 35
		case diff <= 2:
			score += 15
		default:
			score -= min(25, diff*3)
		}
	}
	if strings.EqualFold(r.Status, "Official") {
		score += 5
	}
	if r.ReleaseDate != "" {
		score += 3
	}
	return score
}
