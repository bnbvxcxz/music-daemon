package mb

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

// LabelProfile represents LabelProfile data.
type LabelProfile struct {
	MBID              string           `json:"mbid"`
	Name              string           `json:"name"`
	Type              string           `json:"type"`
	Country           string           `json:"country"`
	Disambiguation    string           `json:"disambiguation"`
	Links             []ExternalLink   `json:"links"`
	Releases          []domain.Release `json:"releases"`
	ReleaseFetchError string           `json:"release_fetch_error,omitempty"`
}

// GetLabelProfile implements GetLabelProfile.
func (c *Client) GetLabelProfile(ctx context.Context, mbid string) (LabelProfile, error) {
	norm := domain.NormalizeMBID(mbid)
	if !domain.IsValidMBID(norm) {
		return LabelProfile{}, fmt.Errorf("invalid label mbid %q", mbid)
	}

	var lblResp struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		Type           string `json:"type"`
		Country        string `json:"country"`
		Disambiguation string `json:"disambiguation"`
		Relations      []struct {
			Type string `json:"type"`
			URL  struct {
				Resource string `json:"resource"`
			} `json:"url"`
		} `json:"relations"`
	}
	if err := c.getJSON(ctx, "/label/"+norm, url.Values{"inc": {"url-rels"}}, &lblResp); err != nil {
		return LabelProfile{}, err
	}

	prof := LabelProfile{
		MBID:           norm,
		Name:           strings.TrimSpace(lblResp.Name),
		Type:           strings.TrimSpace(lblResp.Type),
		Country:        strings.TrimSpace(lblResp.Country),
		Disambiguation: strings.TrimSpace(lblResp.Disambiguation),
	}
	seenURL := make(map[string]bool)
	for _, rel := range lblResp.Relations {
		u := strings.TrimSpace(rel.URL.Resource)
		if u == "" || seenURL[u] {
			continue
		}
		seenURL[u] = true
		prof.Links = append(prof.Links, classifyExternalLink(rel.Type, u))
	}

	const pageLimit = 100
	const maxPages = 5
	offset := 0
	for page := 0; page < maxPages; page++ {
		var relList struct {
			Count    int         `json:"release-count"`
			Releases []mbRelease `json:"releases"`
		}
		params := url.Values{
			"label":  {norm},
			"limit":  {strconv.Itoa(pageLimit)},
			"offset": {strconv.Itoa(offset)},
			"inc":    {"release-groups+artist-credits"},
		}
		if err := c.getJSON(ctx, "/release", params, &relList); err != nil {
			prof.ReleaseFetchError = err.Error()
			break
		}
		for _, raw := range relList.Releases {
			r := mapRelease(raw)
			if r.Label == "" {
				r.Label = prof.Name
			}
			r.LabelMBID = norm
			prof.Releases = append(prof.Releases, r)
		}
		if len(relList.Releases) == 0 {
			break
		}
		offset += len(relList.Releases)
		if relList.Count > 0 && offset >= relList.Count {
			break
		}
		if relList.Count == 0 && len(relList.Releases) < pageLimit {
			break
		}
	}
	return prof, nil
}
