package worker

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// SourceRequest represents SourceRequest data.
type SourceRequest struct {
	ArtistName         string
	Title              string
	ExpectedDurationMS int
	FailedPeers        []string
	QualityProfile     judge.QualityProfile
}

// SourceCandidate represents SourceCandidate data.
type SourceCandidate struct {
	SourceName         string
	Peer               string
	CandidateID        string
	RemotePath         string
	ExpectedDurationMS int
	QualityTier        judge.QualityTier
	Score              float64
}

// FetchedArtifact represents FetchedArtifact data.
type FetchedArtifact struct {
	StagedPath string
	Peer       string
	SourceName string
}

// Source abstracts audio search and staged fetch across slskd, yt-dlp, and future backends.
type Source interface {
	Name() string
	Search(ctx context.Context, req SourceRequest) ([]SourceCandidate, error)
	Fetch(ctx context.Context, cand SourceCandidate, stagingDir string) (FetchedArtifact, error)
}

// AcquisitionPipeline searches multiple Sources in order, ranks candidates (neutral on
// missing remote durations, weighted when known), enforces universal staging quarantine,
// and falls through on peer rejections, stalls, or poisoned downloads.
type AcquisitionPipeline struct {
	Sources       []Source
	Validator     *QuarantineValidator
	QuarantineDir string
}

// AcquireTrack implements AcquireTrack.
func (p *AcquisitionPipeline) AcquireTrack(ctx context.Context, req SourceRequest, stagingDir string) (FetchedArtifact, StreamProbe, error) {
	if p.Validator == nil {
		p.Validator = NewQuarantineValidator()
	}
	blocked := make(map[string]bool, len(req.FailedPeers))
	for _, peer := range req.FailedPeers {
		blocked[strings.ToLower(strings.TrimSpace(peer))] = true
	}

	var lastErr error
	for _, src := range p.Sources {
		if src == nil {
			continue
		}
		cands, err := src.Search(ctx, req)
		if err != nil {
			lastErr = err
			continue
		}
		rankSourceCandidates(cands, req)

		for _, cand := range cands {
			if cand.Peer != "" && blocked[strings.ToLower(strings.TrimSpace(cand.Peer))] {
				continue
			}
			art, err := src.Fetch(ctx, cand, stagingDir)
			if err != nil {
				lastErr = err
				if cand.Peer != "" {
					blocked[strings.ToLower(strings.TrimSpace(cand.Peer))] = true
				}
				continue
			}

			probe, valErr := p.Validator.Validate(ctx, art.StagedPath, req.ExpectedDurationMS)
			if valErr != nil {
				_, _ = QuarantineArtifact(art.StagedPath, p.QuarantineDir)
				lastErr = valErr
				if cand.Peer != "" {
					blocked[strings.ToLower(strings.TrimSpace(cand.Peer))] = true
				}
				continue
			}
			return art, probe, nil
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no valid candidates found across %d source(s)", len(p.Sources))
	}
	return FetchedArtifact{}, StreamProbe{}, lastErr
}

func rankSourceCandidates(cands []SourceCandidate, req SourceRequest) {
	for i := range cands {
		score := cands[i].Score
		// Neutral when remote duration is unknown (0); weighted when known.
		if req.ExpectedDurationMS > 0 && cands[i].ExpectedDurationMS > 0 {
			diff := cands[i].ExpectedDurationMS - req.ExpectedDurationMS
			if diff < 0 {
				diff = -diff
			}
			switch {
			case diff <= 3000:
				score += 0.30
			case diff <= 10000:
				score += 0.10
			default:
				score -= 0.50
			}
		}
		if rank := judge.RankTier(cands[i].QualityTier, req.QualityProfile); rank < 100 {
			score += float64(100-rank) * 0.01
		}
		cands[i].Score = score
	}
	sort.SliceStable(cands, func(i, j int) bool {
		return cands[i].Score > cands[j].Score
	})
}

// ReleasePreferences represents ReleasePreferences data.
type ReleasePreferences struct {
	PreferredCountries  []string `json:"preferred_countries"`
	PreferredMedia      []string `json:"preferred_media"`
	PreferPseudoRelease bool     `json:"prefer_pseudo_release"`
	PerReleaseDedupe    bool     `json:"per_release_dedupe"`
	CrossReleaseCopy    bool     `json:"cross_release_copy"`
}

// RankReleases performs RankReleases.
func RankReleases(releases []domain.Release, prefs ReleasePreferences) []domain.Release {
	out := append([]domain.Release(nil), releases...)
	countryRank := make(map[string]int, len(prefs.PreferredCountries))
	for i, c := range prefs.PreferredCountries {
		countryRank[strings.ToUpper(strings.TrimSpace(c))] = i + 1
	}
	mediaRank := make(map[string]int, len(prefs.PreferredMedia))
	for i, m := range prefs.PreferredMedia {
		mediaRank[strings.ToLower(strings.TrimSpace(m))] = i + 1
	}
	score := func(r domain.Release) int {
		s := 0
		if strings.EqualFold(r.Status, "Official") {
			s += 1000
		} else if prefs.PreferPseudoRelease && strings.EqualFold(r.Status, "Pseudo-Release") {
			s += 1100
		}
		if rk := countryRank[strings.ToUpper(strings.TrimSpace(r.Country))]; rk > 0 {
			s += (100 - rk) * 10
		}
		if rk := mediaRank[strings.ToLower(strings.TrimSpace(r.Format))]; rk > 0 {
			s += (100 - rk) * 5
		}
		s += len(r.Tracks)
		return s
	}
	sort.SliceStable(out, func(i, j int) bool {
		return score(out[i]) > score(out[j])
	})
	return out
}

// SeedTrack represents SeedTrack data.
type SeedTrack struct {
	DiscNumber   int
	TrackNumber  int
	Title        string
	ArtistCredit string
	DurationMS   int
	Path         string
}

// TracklistSeed represents TracklistSeed data.
type TracklistSeed struct {
	AlbumTitle    string
	AlbumArtist   string
	ReleaseDate   string
	Tracks        []SeedTrack
	TracklistText string
	SeedURL       string
}

// GenerateTracklistSeed inspects audio files (including read-only paths via ReadTags)
// and builds a prefilled MusicBrainz Release Editor seed URL and copy-pasteable tracklist.
func GenerateTracklistSeed(ctx context.Context, paths []string, reader tagger.TagBackend) (TracklistSeed, error) {
	if reader == nil {
		return TracklistSeed{}, fmt.Errorf("tag reader is nil")
	}
	var seed TracklistSeed
	for _, p := range paths {
		tags, err := reader.ReadTags(ctx, p)
		if err != nil {
			continue
		}
		if seed.AlbumTitle == "" {
			seed.AlbumTitle = tags.Album
		}
		if seed.AlbumArtist == "" {
			seed.AlbumArtist = tags.AlbumArtist
			if seed.AlbumArtist == "" {
				seed.AlbumArtist = tags.Artist
			}
		}
		if seed.ReleaseDate == "" {
			seed.ReleaseDate = tags.Date
		}
		disc := tags.DiscNumber
		if disc <= 0 {
			disc = 1
		}
		title := tags.Title
		if title == "" {
			title = strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		}
		seed.Tracks = append(seed.Tracks, SeedTrack{
			DiscNumber:   disc,
			TrackNumber:  tags.TrackNumber,
			Title:        title,
			ArtistCredit: tags.Artist,
			DurationMS:   tags.DurationMS,
			Path:         p,
		})
	}
	sort.Slice(seed.Tracks, func(i, j int) bool {
		if seed.Tracks[i].DiscNumber != seed.Tracks[j].DiscNumber {
			return seed.Tracks[i].DiscNumber < seed.Tracks[j].DiscNumber
		}
		if seed.Tracks[i].TrackNumber != seed.Tracks[j].TrackNumber {
			return seed.Tracks[i].TrackNumber < seed.Tracks[j].TrackNumber
		}
		return seed.Tracks[i].Path < seed.Tracks[j].Path
	})

	var lines []string
	q := url.Values{}
	q.Set("name", seed.AlbumTitle)
	q.Set("artist_credit.names.0.name", seed.AlbumArtist)
	for i, tr := range seed.Tracks {
		num := tr.TrackNumber
		if num <= 0 {
			num = i + 1
		}
		dur := ""
		if tr.DurationMS > 0 {
			sec := tr.DurationMS / 1000
			dur = fmt.Sprintf(" (%d:%02d)", sec/60, sec%60)
		}
		lines = append(lines, fmt.Sprintf("%d.%02d. %s - %s%s", tr.DiscNumber, num, tr.ArtistCredit, tr.Title, dur))
		q.Set(fmt.Sprintf("mediums.0.track.%d.name", i), tr.Title)
		q.Set(fmt.Sprintf("mediums.0.track.%d.artist_credit.names.0.name", i), tr.ArtistCredit)
		if tr.DurationMS > 0 {
			q.Set(fmt.Sprintf("mediums.0.track.%d.length", i), fmt.Sprintf("%d", tr.DurationMS))
		}
	}
	seed.TracklistText = strings.Join(lines, "\n")
	seed.SeedURL = "https://musicbrainz.org/release/add?" + q.Encode()
	return seed, nil
}
