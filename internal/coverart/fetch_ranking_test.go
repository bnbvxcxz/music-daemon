// Tests remote image fetch limits, SSRF guards, singleflight dedup, and artwork ranking.
package coverart

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// pngHeaderOnly builds a minimal valid PNG header with arbitrary width/height for DecodeConfig testing.
func pngHeaderOnly(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ihdr)))
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr)
	crc := crc32.ChecksumIEEE(append([]byte("IHDR"), ihdr...))
	binary.BigEndian.PutUint32(lenBuf[:], crc)
	buf.Write(lenBuf[:])
	return buf.Bytes()
}

func TestFetchRemoteImageByteAndPixelLimits(t *testing.T) {
	// 1. Reject Content-Length > 25 MiB without downloading body.
	bigCL := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "27000000")
		w.WriteHeader(http.StatusOK)
	}))
	defer bigCL.Close()

	if _, _, err := FetchRemoteImage(context.Background(), bigCL.Client(), bigCL.URL+"/huge.png", FetchImageOptions{AllowLocal: true}); err == nil {
		t.Fatal("expected Content-Length > 25 MiB to be rejected")
	}

	// 2. Reject streamed body exceeding MaxBytes (even without Content-Length).
	streamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("a"), 2048))
	}))
	defer streamSrv.Close()

	if _, _, err := FetchRemoteImage(context.Background(), streamSrv.Client(), streamSrv.URL+"/stream.png", FetchImageOptions{
		AllowLocal: true,
		MaxBytes:   1024,
	}); err == nil {
		t.Fatal("expected streamed body > MaxBytes to be rejected")
	}

	// 3. Reject decoded image > 40,000,000 pixels (8000x6000 = 48M pixels).
	hugeDimPNG := pngHeaderOnly(8000, 6000)
	if _, _, err := ValidateImageBytes(hugeDimPNG, MaxRemoteImageBytes, MaxImagePixels); err == nil || !strings.Contains(err.Error(), "pixel") {
		t.Fatalf("expected pixel limit error for 8000x6000, got %v", err)
	}
}

func TestFetchRemoteImageSSRFRejection(t *testing.T) {
	for _, bad := range []string{
		"http://127.0.0.1/cover.jpg",
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.5/cover.png",
		"http://[::1]/cover.png",
	} {
		if _, _, err := FetchRemoteImage(context.Background(), nil, bad, FetchImageOptions{}); err == nil {
			t.Fatalf("expected SSRF rejection for %q", bad)
		}
	}

	// Reject redirect to loopback.
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://127.0.0.1/internal.png"}},
				Body:       http.NoBody,
				Request:    r,
			}, nil
		}),
	}
	if _, _, err := FetchRemoteImage(context.Background(), cli, "https://public.example.test/cover.png", FetchImageOptions{}); err == nil {
		t.Fatal("expected redirect to loopback to be rejected")
	}
}

func TestFetchRemoteImageInFlightDeduplication(t *testing.T) {
	var hits atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	pngData := minimalValidPNG()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			close(entered)
		}
		<-release
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngData)
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, ext, err := FetchRemoteImage(context.Background(), srv.Client(), srv.URL+"/shared.png", FetchImageOptions{
				AllowLocal: true,
				Key:        "dedup-test-key",
			})
			if err != nil {
				errs <- err
				return
			}
			if ext != ".png" || !bytes.Equal(raw, pngData) {
				errs <- err
			}
		}()
	}

	<-entered
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("unexpected fetch error: %v", err)
		}
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 4 concurrent fetches into 1, got %d", got)
	}
}

func TestNonFrontAlbumPartFiltering(t *testing.T) {
	for _, nonFront := range []string{"Back", "Booklet", "Medium", "Tray", "Spine", "Disc", "Logo"} {
		if !IsNonFrontAlbumPart([]string{nonFront}, false, "") {
			t.Fatalf("expected type %q to be rejected as non-front", nonFront)
		}
	}
	if IsNonFrontAlbumPart([]string{"Front"}, false, "") {
		t.Fatal("expected Front type to be accepted")
	}
	if IsNonFrontAlbumPart([]string{"Back"}, true, "") {
		t.Fatal("expected explicit front=true to be accepted")
	}

	filtered := FilterPrimaryAlbumCovers([]Candidate{
		{URL: "https://ex/front.jpg", Label: "Front"},
		{URL: "https://ex/back.jpg", Label: "Back"},
		{URL: "https://ex/booklet.jpg", Label: "Booklet"},
		{URL: "https://ex/disc.jpg", Label: "Disc 1"},
		{URL: "https://ex/spine.jpg", Label: "Spine"},
	})
	if len(filtered) != 1 || filtered[0].URL != "https://ex/front.jpg" {
		t.Fatalf("expected only Front cover to remain, got %+v", filtered)
	}
}

type stubCoverProvider struct {
	id    string
	cands []Candidate
}

func (s *stubCoverProvider) ID() string          { return s.id }
func (s *stubCoverProvider) Name() string        { return s.id }
func (s *stubCoverProvider) Enabled(Config) bool { return true }
func (s *stubCoverProvider) Search(_ context.Context, _ Query, _ Config) ([]Candidate, error) {
	return s.cands, nil
}

func TestRegistrySearchFiltersNonFrontPartsWithFallback(t *testing.T) {
	// 1. When a Front cover exists alongside non-front parts, Registry.Search drops non-front parts.
	reg := NewRegistry()
	reg.Register(&stubCoverProvider{
		id: "caa",
		cands: []Candidate{
			{URL: "https://ex/back.jpg", Label: "Back", Provider: "caa"},
			{URL: "https://ex/booklet.jpg", Label: "Booklet", Provider: "caa"},
			{URL: "https://ex/medium.jpg", Label: "Medium", Provider: "caa"},
			{URL: "https://ex/tray.jpg", Label: "Tray", Provider: "caa"},
			{URL: "https://ex/spine.jpg", Label: "Spine", Provider: "caa"},
			{URL: "https://ex/disc.jpg", Label: "Disc", Provider: "caa"},
			{URL: "https://ex/logo.jpg", Label: "Logo", Provider: "caa"},
			{URL: "https://ex/front.jpg", Label: "Front", Provider: "caa"},
		},
	})
	cfg := Config{Priority: []string{"caa"}, EnabledProviders: map[string]bool{"caa": true}}
	got := reg.Search(context.Background(), Query{Album: "Test"}, cfg)
	if len(got) != 1 || got[0].URL != "https://ex/front.jpg" {
		t.Fatalf("expected Registry.Search to keep only front.jpg, got %+v", got)
	}

	// 2. When filtering drops every candidate, Registry.Search falls back so the album isn't left empty.
	regFallback := NewRegistry()
	regFallback.Register(&stubCoverProvider{
		id: "caa",
		cands: []Candidate{
			{URL: "https://ex/back-only.jpg", Label: "Back", Provider: "caa"},
		},
	})
	gotFallback := regFallback.Search(context.Background(), Query{Album: "Test"}, cfg)
	if len(gotFallback) != 1 || gotFallback[0].URL != "https://ex/back-only.jpg" {
		t.Fatalf("expected fallback to return back-only.jpg when no front exists, got %+v", gotFallback)
	}
}

func TestArtistImageKindRanking(t *testing.T) {
	cands := []ArtistImageCandidate{
		{URL: "https://ex/logo.png", Kind: "clearlogo", Width: 1000, Height: 1000},
		{URL: "https://ex/banner.jpg", Kind: "banner", Width: 1000, Height: 1000},
		{URL: "https://ex/bg.jpg", Kind: "background", Width: 1000, Height: 1000},
		{URL: "https://ex/fanart.jpg", Kind: "fanart", Width: 1000, Height: 1000},
		{URL: "https://ex/thumb.jpg", Kind: "thumb", Width: 1000, Height: 1000},
		{URL: "https://ex/artist.jpg", Kind: "artist", Width: 1000, Height: 1000},
		{URL: "https://ex/poster.jpg", Kind: "poster", Width: 1000, Height: 1000},
		{URL: "https://ex/tiny-poster.jpg", Kind: "poster", Width: 200, Height: 200},
	}
	cfg := NormalizeConfig(Config{MinResolution: 500, MaxAspectRatioDiff: 1.5})
	sorted := SortArtistImageCandidates(cands, cfg)

	wantOrder := []string{"poster", "artist", "thumb", "fanart", "background", "banner", "clearlogo"}
	if len(sorted) != len(wantOrder) {
		t.Fatalf("expected %d filtered candidates, got %d (%+v)", len(wantOrder), len(sorted), sorted)
	}
	for i, wantKind := range wantOrder {
		if sorted[i].Kind != wantKind {
			t.Fatalf("index %d kind = %q, want %q", i, sorted[i].Kind, wantKind)
		}
	}
}
