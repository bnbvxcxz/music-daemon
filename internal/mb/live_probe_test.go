package mb

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

func TestLiveMusicBrainzProbe(t *testing.T) {
	if os.Getenv("MB_LIVE_TEST") != "1" {
		t.Skip("set MB_LIVE_TEST=1 to run live MusicBrainz probe")
	}

	cli := httpclient.NewClient(15 * time.Second)
	ua := defaultUserAgent
	saveFixtures := os.Getenv("MB_SAVE_FIXTURES") == "1"

	fetch := func(label, rawURL string) []byte {
		t.Helper()
		for attempt := 1; attempt <= 5; attempt++ {
			time.Sleep(1100 * time.Millisecond)
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
			if err != nil {
				t.Fatalf("%s new request: %v", label, err)
			}
			req.Header.Set("User-Agent", ua)
			req.Header.Set("Accept", "application/json")
			start := time.Now()
			resp, err := cli.Do(req)
			dur := time.Since(start).Round(time.Millisecond)
			if err != nil {
				t.Fatalf("%s request failed (%s): %v", label, dur, err)
			}
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			if readErr != nil {
				t.Fatalf("%s read body: %v", label, readErr)
			}
			ra := resp.Header.Get("Retry-After")
			t.Logf("%s attempt=%d status=%d dur=%s retry-after=%q zone=%q who=%q limiter=%q bytes=%d",
				label,
				attempt,
				resp.StatusCode,
				dur,
				ra,
				resp.Header.Get("X-RateLimit-Zone"),
				resp.Header.Get("X-RateLimit-Who"),
				resp.Header.Get("X-MB-Rate-Limiter"),
				len(body),
			)
			if resp.StatusCode == http.StatusOK {
				return body
			}
			if resp.StatusCode == http.StatusServiceUnavailable && attempt < 5 {
				wait := 2 * time.Second
				if d, ok := httpclient.ParseRetryAfter(ra, time.Now()); ok && d > 0 {
					wait = d
				}
				time.Sleep(wait)
				continue
			}
			if resp.StatusCode == http.StatusServiceUnavailable {
				t.Skipf("%s upstream returned 503 after %d attempts (retry-after=%q, zone=%q, who=%q)",
					label, attempt, ra, resp.Header.Get("X-RateLimit-Zone"), resp.Header.Get("X-RateLimit-Who"))
			}
			t.Fatalf("%s unexpected status %d: %s", label, resp.StatusCode, string(body))
		}
		t.Fatalf("%s exhausted retries", label)
		return nil
	}

	// 1. Romanized/alias artist lookup: haisuinonasa -> ハイスイノナサ
	artistQuery := url.QueryEscape(`artist:"haisuinonasa" OR alias:"haisuinonasa" OR sortname:"haisuinonasa"`)
	artistBody := fetch("artist_search", defaultBaseURL+"/artist?query="+artistQuery+"&limit=5&fmt=json")
	var artistSearch struct {
		Artists []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"artists"`
	}
	if err := json.Unmarshal(artistBody, &artistSearch); err != nil {
		t.Fatalf("unmarshal artist search: %v", err)
	}
	if len(artistSearch.Artists) == 0 {
		t.Fatalf("expected at least 1 artist for haisuinonasa")
	}
	artistID := artistSearch.Artists[0].ID
	t.Logf("matched artist[0]: id=%s name=%q", artistID, artistSearch.Artists[0].Name)

	// 2. Release-group search + lookup for that artist
	rgSearchBody := fetch("rg_search", defaultBaseURL+"/release-group?artist="+artistID+"&limit=2&fmt=json")
	var rgSearch struct {
		ReleaseGroups []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"release-groups"`
	}
	if err := json.Unmarshal(rgSearchBody, &rgSearch); err != nil {
		t.Fatalf("unmarshal rg search: %v", err)
	}
	if len(rgSearch.ReleaseGroups) == 0 {
		t.Fatalf("expected at least 1 release-group for %s", artistID)
	}
	rgID := rgSearch.ReleaseGroups[0].ID
	rgBody := fetch("release_group_lookup", defaultBaseURL+"/release-group/"+rgID+"?inc=artists+releases&fmt=json")

	// 3. Recording search + lookup
	recSearchBody := fetch("recording_search", defaultBaseURL+"/recording?query="+url.QueryEscape("arid:"+artistID)+"&limit=1&fmt=json")
	var recSearch struct {
		Recordings []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"recordings"`
	}
	if err := json.Unmarshal(recSearchBody, &recSearch); err != nil {
		t.Fatalf("unmarshal recording search: %v", err)
	}
	if len(recSearch.Recordings) == 0 {
		t.Fatalf("expected at least 1 recording for %s", artistID)
	}
	recID := recSearch.Recordings[0].ID
	recBody := fetch("recording_lookup", defaultBaseURL+"/recording/"+recID+"?inc=artists+releases&fmt=json")

	if saveFixtures {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatalf("mkdir testdata: %v", err)
		}
		writePretty := func(name string, raw []byte) {
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				t.Fatalf("pretty %s: %v", name, err)
			}
			out, err := json.MarshalIndent(v, "", "  ")
			if err != nil {
				t.Fatalf("marshal %s: %v", name, err)
			}
			if err := os.WriteFile(filepath.Join("testdata", name), append(out, '\n'), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		writePretty("artist_search_haisuinonasa.json", artistBody)
		writePretty("release_group_haisuinonasa.json", rgBody)
		writePretty("recording_haisuinonasa.json", recBody)
	}
}

func TestOfflineReplayMusicBrainzFixtures(t *testing.T) {
	artistBytes, err := os.ReadFile(filepath.Join("testdata", "artist_search_haisuinonasa.json"))
	if err != nil {
		t.Fatalf("read artist fixture: %v", err)
	}
	rgBytes, err := os.ReadFile(filepath.Join("testdata", "release_group_haisuinonasa.json"))
	if err != nil {
		t.Fatalf("read release-group fixture: %v", err)
	}
	recBytes, err := os.ReadFile(filepath.Join("testdata", "recording_haisuinonasa.json"))
	if err != nil {
		t.Fatalf("read recording fixture: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/artist":
			_, _ = w.Write(artistBytes)
		case len(r.URL.Path) > len("/release-group/") && r.URL.Path[:len("/release-group/")] == "/release-group/":
			_, _ = w.Write(rgBytes)
		case len(r.URL.Path) > len("/recording/") && r.URL.Path[:len("/recording/")] == "/recording/":
			_, _ = w.Write(recBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(
		WithBaseURL(srv.URL),
		WithRateLimiter(rate.NewLimiter(rate.Inf, 1)),
	)
	ctx := context.Background()

	res, err := cli.SearchCatalog(ctx, "haisuinonasa")
	if err != nil {
		t.Fatalf("SearchCatalog fixture replay: %v", err)
	}
	if len(res.Artists) == 0 || res.Artists[0].Name == "" {
		t.Fatalf("expected artists from fixture, got %+v", res.Artists)
	}

	var rgRaw struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(rgBytes, &rgRaw); err != nil {
		t.Fatalf("unmarshal rg id: %v", err)
	}
	var rgOut struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Releases []struct {
			ID string `json:"id"`
		} `json:"releases"`
	}
	if err := cli.getJSON(ctx, "/release-group/"+rgRaw.ID, url.Values{"inc": {"artists+releases"}}, &rgOut); err != nil {
		t.Fatalf("getJSON release-group fixture replay: %v", err)
	}
	if rgOut.ID != rgRaw.ID || rgOut.Title != rgRaw.Title || len(rgOut.Releases) == 0 {
		t.Fatalf("unexpected release group decode: %+v", rgOut)
	}

	var recRaw struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(recBytes, &recRaw); err != nil {
		t.Fatalf("unmarshal rec id: %v", err)
	}
	var recOut struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if err := cli.getJSON(ctx, "/recording/"+recRaw.ID, url.Values{"inc": {"artists+releases"}}, &recOut); err != nil {
		t.Fatalf("getJSON recording fixture replay: %v", err)
	}
	if recOut.ID != recRaw.ID || recOut.Title != recRaw.Title {
		t.Fatalf("unexpected recording decode: %+v", recOut)
	}
}
