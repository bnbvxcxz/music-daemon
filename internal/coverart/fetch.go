// Package coverart hardens remote cover and artist image fetching with byte, pixel,
// concurrency, in-flight deduplication, and SSRF guards.
package coverart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // Register GIF decoder for DecodeConfig pixel bounds checks.
	_ "image/jpeg" // Register JPEG decoder for DecodeConfig pixel bounds checks.
	_ "image/png"  // Register PNG decoder for DecodeConfig pixel bounds checks.
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	_ "golang.org/x/image/webp" // Register WebP decoder for DecodeConfig pixel bounds checks.
	"golang.org/x/sync/singleflight"
)

const (
	// MaxRemoteImageBytes is the hard cap for remote cover/artist image downloads (25 MiB).
	MaxRemoteImageBytes int64 = 25 << 20
	// MaxImagePixels is the hard cap for decoded image pixel count (40,000,000 pixels).
	MaxImagePixels int64 = 40_000_000

	maxConcurrentImageWork = 8
)

var (
	imageFetchFlight singleflight.Group
	imageWorkSem     = make(chan struct{}, maxConcurrentImageWork)
)

// FetchImageOptions configures limits and SSRF policy for FetchRemoteImage.
type FetchImageOptions struct {
	MaxBytes   int64
	MaxPixels  int64
	AllowLocal bool
	Key        string
}

type fetchedImageResult struct {
	data []byte
	ext  string
}

// ValidateImageBytes verifies byte size, image MIME type, and decoded pixel count bounds.
func ValidateImageBytes(raw []byte, maxBytes, maxPixels int64) (image.Config, string, error) {
	if maxBytes <= 0 || maxBytes > MaxRemoteImageBytes {
		maxBytes = MaxRemoteImageBytes
	}
	if maxPixels <= 0 || maxPixels > MaxImagePixels {
		maxPixels = MaxImagePixels
	}
	if int64(len(raw)) > maxBytes {
		return image.Config{}, "", fmt.Errorf("image exceeds max byte limit (%d > %d)", len(raw), maxBytes)
	}
	if len(raw) == 0 {
		return image.Config{}, "", errors.New("empty image body")
	}
	ct := strings.ToLower(http.DetectContentType(raw))
	if !strings.HasPrefix(ct, "image/") {
		return image.Config{}, "", fmt.Errorf("unsupported image content type %q", ct)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return image.Config{}, "", fmt.Errorf("decode image dimensions: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return image.Config{}, "", fmt.Errorf("invalid image dimensions %dx%d", cfg.Width, cfg.Height)
	}
	pixels := int64(cfg.Width) * int64(cfg.Height)
	if pixels > maxPixels {
		return image.Config{}, "", fmt.Errorf("image exceeds max pixel limit (%d > %d)", pixels, maxPixels)
	}
	return cfg, DetectImageExt(raw, ct), nil
}

func resolveImageHTTPClient(client *http.Client, allowLocal bool) *http.Client {
	if client == nil {
		return httpclient.NewSafeClient(0)
	}
	if allowLocal {
		return client
	}
	cloned := *client
	origRedirect := cloned.CheckRedirect
	cloned.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if _, err := httpclient.ValidateExternalURL(req.URL.String()); err != nil {
			return fmt.Errorf("ssrf redirect blocked: %w", err)
		}
		if origRedirect != nil {
			return origRedirect(req, via)
		}
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects")
		}
		return nil
	}
	return &cloned
}

func fetchImageOnce(ctx context.Context, client *http.Client, rawURL string, maxBytes, maxPixels int64, allowLocal bool) (fetchedImageResult, error) {
	flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	select {
	case imageWorkSem <- struct{}{}:
		defer func() { <-imageWorkSem }()
	case <-flightCtx.Done():
		return fetchedImageResult{}, fmt.Errorf("wait image worker slot: %w", flightCtx.Err())
	}

	req, err := http.NewRequestWithContext(flightCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return fetchedImageResult{}, fmt.Errorf("build image request: %w", err)
	}
	req.Header.Set("User-Agent", httpclient.DefaultUserAgent)
	req.Header.Set("Accept", "image/*,*/*;q=0.8")

	resp, err := resolveImageHTTPClient(client, allowLocal).Do(req)
	if err != nil {
		return fetchedImageResult{}, fmt.Errorf("fetch image: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fetchedImageResult{}, fmt.Errorf("unexpected image HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return fetchedImageResult{}, fmt.Errorf("image Content-Length %d exceeds max %d", resp.ContentLength, maxBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return fetchedImageResult{}, fmt.Errorf("read image body: %w", err)
	}
	if int64(len(raw)) > maxBytes {
		return fetchedImageResult{}, fmt.Errorf("image body exceeds max %d bytes", maxBytes)
	}
	_, ext, err := ValidateImageBytes(raw, maxBytes, maxPixels)
	if err != nil {
		return fetchedImageResult{}, err
	}
	return fetchedImageResult{data: raw, ext: ext}, nil
}

// FetchRemoteImage downloads and validates a remote image with SSRF protection,
// singleflight in-flight deduplication, bounded concurrency, and byte/pixel caps.
func FetchRemoteImage(ctx context.Context, client *http.Client, rawURL string, opts FetchImageOptions) ([]byte, string, error) {
	if !opts.AllowLocal {
		if _, err := httpclient.ValidateExternalURL(rawURL); err != nil {
			return nil, "", fmt.Errorf("ssrf image url blocked: %w", err)
		}
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 || maxBytes > MaxRemoteImageBytes {
		maxBytes = MaxRemoteImageBytes
	}
	maxPixels := opts.MaxPixels
	if maxPixels <= 0 || maxPixels > MaxImagePixels {
		maxPixels = MaxImagePixels
	}
	key := strings.TrimSpace(opts.Key)
	if key == "" {
		key = rawURL
	}

	v, err, _ := imageFetchFlight.Do(key, func() (any, error) {
		return fetchImageOnce(ctx, client, rawURL, maxBytes, maxPixels, opts.AllowLocal)
	})
	if err != nil {
		return nil, "", fmt.Errorf("fetch remote image: %w", err)
	}
	res := v.(fetchedImageResult)
	return res.data, res.ext, nil
}
