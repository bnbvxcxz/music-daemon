package coverart

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func minimalValidPNG() []byte {
	hdr := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	return append(hdr, make([]byte, 200)...)
}

func TestFetchArtistPhotoDeezerFallbackAndSSRFGuard(t *testing.T) {
	pngData := minimalValidPNG()
	cli := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "api.deezer.com":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{
						"data":[
							{"name":"Loopback","picture_xl":"http://127.0.0.1/evil.png"},
							{"name":"Akiko Yano","picture_xl":"https://cdn-images.dzcdn.net/images/artist/ok.png"}
						]
					}`)),
					Request: r,
				}, nil
			case "cdn-images.dzcdn.net":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"image/png"}},
					Body:       io.NopCloser(bytes.NewReader(pngData)),
					Request:    r,
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
		}),
	}

	raw, ext := FetchArtistPhoto(context.Background(), cli, nil, "11111111-1111-4111-8111-111111111111", "Akiko Yano", Config{}, nil)
	if ext != ".png" || !bytes.Equal(raw, pngData) {
		t.Fatalf("unexpected artist photo result: ext=%q len=%d", ext, len(raw))
	}
}
