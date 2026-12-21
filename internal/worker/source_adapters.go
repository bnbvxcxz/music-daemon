package worker

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// QBittorrentSource adapts a qBittorrent/Jackett-backed endpoint to worker.Source.
type QBittorrentSource struct {
	BaseURL string
	APIKey  string
	Client  *http.Client
}

// Name implements Source.
func (s *QBittorrentSource) Name() string { return "qbittorrent" }

// Search implements Source.
func (s *QBittorrentSource) Search(ctx context.Context, req SourceRequest) ([]SourceCandidate, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("qbittorrent base URL not configured")
	}
	cli := s.Client
	if cli == nil {
		cli = httpclient.NewSafeClient(15 * time.Second)
	}
	q := url.Values{}
	q.Set("pattern", strings.TrimSpace(req.ArtistName+" "+req.Title))
	q.Set("category", "music")
	var items []struct {
		FileName string `json:"fileName"`
		FileURL  string `json:"fileUrl"`
		FileSize int64  `json:"fileSize"`
	}
	if err := httpclient.DoJSON(ctx, cli, httpclient.JSONRequest{
		URL:     base + "/api/v2/search/results?" + q.Encode(),
		Headers: optionalAuthHeaders(s.APIKey),
	}, &items); err != nil {
		return nil, err
	}
	out := make([]SourceCandidate, 0, len(items))
	for i, it := range items {
		if strings.TrimSpace(it.FileURL) == "" {
			continue
		}
		out = append(out, SourceCandidate{
			SourceName:  s.Name(),
			CandidateID: fmt.Sprintf("qbit-%d", i),
			RemotePath:  it.FileURL,
			QualityTier: judge.TierFLACStandard,
			Score:       0.5,
		})
	}
	return out, nil
}

// Fetch implements Source.
func (s *QBittorrentSource) Fetch(ctx context.Context, cand SourceCandidate, stagingDir string) (FetchedArtifact, error) {
	return fetchHTTPSourceArtifact(ctx, s.Client, s.Name(), cand, stagingDir, s.APIKey)
}

// TidarrSource adapts a Tidarr HTTP API instance to worker.Source.
type TidarrSource struct {
	BaseURL string
	APIKey  string
	Client  *http.Client
}

// Name implements Source.
func (s *TidarrSource) Name() string { return "tidarr" }

// Search implements Source.
func (s *TidarrSource) Search(ctx context.Context, req SourceRequest) ([]SourceCandidate, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("tidarr base URL not configured")
	}
	cli := s.Client
	if cli == nil {
		cli = httpclient.NewSafeClient(15 * time.Second)
	}
	q := url.Values{}
	q.Set("q", strings.TrimSpace(req.ArtistName+" "+req.Title))
	var resp struct {
		Tracks []struct {
			ID       string `json:"id"`
			URL      string `json:"download_url"`
			Duration int    `json:"duration_ms"`
		} `json:"tracks"`
	}
	if err := httpclient.DoJSON(ctx, cli, httpclient.JSONRequest{
		URL:     base + "/api/search?" + q.Encode(),
		Headers: optionalAuthHeaders(s.APIKey),
	}, &resp); err != nil {
		return nil, err
	}
	out := make([]SourceCandidate, 0, len(resp.Tracks))
	for _, tr := range resp.Tracks {
		if strings.TrimSpace(tr.URL) == "" {
			continue
		}
		out = append(out, SourceCandidate{
			SourceName:         s.Name(),
			CandidateID:        tr.ID,
			RemotePath:         tr.URL,
			ExpectedDurationMS: tr.Duration,
			QualityTier:        judge.TierFLACStandard,
			Score:              0.6,
		})
	}
	return out, nil
}

// Fetch implements Source.
func (s *TidarrSource) Fetch(ctx context.Context, cand SourceCandidate, stagingDir string) (FetchedArtifact, error) {
	return fetchHTTPSourceArtifact(ctx, s.Client, s.Name(), cand, stagingDir, s.APIKey)
}

// DeemixSource adapts a deemix HTTP API instance to worker.Source.
type DeemixSource struct {
	BaseURL string
	APIKey  string
	Client  *http.Client
}

// Name implements Source.
func (s *DeemixSource) Name() string { return "deemix" }

// Search implements Source.
func (s *DeemixSource) Search(ctx context.Context, req SourceRequest) ([]SourceCandidate, error) {
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("deemix base URL not configured")
	}
	cli := s.Client
	if cli == nil {
		cli = httpclient.NewSafeClient(15 * time.Second)
	}
	q := url.Values{}
	q.Set("term", strings.TrimSpace(req.ArtistName+" "+req.Title))
	q.Set("type", "track")
	var resp struct {
		Data []struct {
			ID       int64  `json:"id"`
			Link     string `json:"download_url"`
			Duration int    `json:"duration"`
		} `json:"data"`
	}
	if err := httpclient.DoJSON(ctx, cli, httpclient.JSONRequest{
		URL:     base + "/api/search?" + q.Encode(),
		Headers: optionalAuthHeaders(s.APIKey),
	}, &resp); err != nil {
		return nil, err
	}
	out := make([]SourceCandidate, 0, len(resp.Data))
	for _, tr := range resp.Data {
		if strings.TrimSpace(tr.Link) == "" {
			continue
		}
		out = append(out, SourceCandidate{
			SourceName:         s.Name(),
			CandidateID:        fmt.Sprintf("%d", tr.ID),
			RemotePath:         tr.Link,
			ExpectedDurationMS: tr.Duration * 1000,
			QualityTier:        judge.TierFLACStandard,
			Score:              0.6,
		})
	}
	return out, nil
}

// Fetch implements Source.
func (s *DeemixSource) Fetch(ctx context.Context, cand SourceCandidate, stagingDir string) (FetchedArtifact, error) {
	return fetchHTTPSourceArtifact(ctx, s.Client, s.Name(), cand, stagingDir, s.APIKey)
}

func optionalAuthHeaders(apiKey string) map[string]string {
	if k := strings.TrimSpace(apiKey); k != "" {
		return map[string]string{"Authorization": "Bearer " + k}
	}
	return nil
}

func fetchHTTPSourceArtifact(ctx context.Context, cli *http.Client, sourceName string, cand SourceCandidate, stagingDir, apiKey string) (FetchedArtifact, error) {
	if cli == nil {
		cli = httpclient.NewSafeClient(60 * time.Second)
	}
	data, err := httpclient.DoBytes(ctx, cli, httpclient.JSONRequest{
		URL:      cand.RemotePath,
		Headers:  optionalAuthHeaders(apiKey),
		MaxBytes: 256 << 20,
	})
	if err != nil {
		return FetchedArtifact{}, err
	}
	ext := filepath.Ext(cand.RemotePath)
	if ext == "" {
		ext = ".flac"
	}
	dst := filepath.Join(stagingDir, fmt.Sprintf("%s-%s%s", sourceName, sanitizeFileID(cand.CandidateID), ext))
	if err := tagger.AtomicWriteFile(ctx, dst, data, 0o644, nil); err != nil {
		return FetchedArtifact{}, err
	}
	return FetchedArtifact{
		StagedPath: dst,
		Peer:       cand.Peer,
		SourceName: sourceName,
	}, nil
}

func sanitizeFileID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "track"
	}
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}
