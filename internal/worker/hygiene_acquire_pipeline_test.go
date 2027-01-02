// Unit tests for hygiene wiring, single-pass ffmpeg, album ReplayGain, cover art, cross-edition fallback, and AcoustID.
package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestLoadHygieneConfigFromDaemonState(t *testing.T) {
	custom := HygieneConfig{
		GenreAliases:     map[string]string{"synth": "Synthwave"},
		MaxGenres:        2,
		StripJunkTags:    false,
		JunkTagKeys:      []string{"comment"},
		EnableReplayGain: true,
		FetchCoverArt:    false,
		EmbedCoverArt:    true,
		LyricsMode:       "both",
	}
	raw, _ := json.Marshal(custom)
	state := &workerStubState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "FROM daemon_state") && (strings.Contains(query, "hygiene_config") || (len(args) > 0 && args[0].Value == "hygiene_config")) {
				return []string{"value", "updated_at"}, [][]driver.Value{{string(raw), time.Now().UTC()}}, nil
			}
			return []string{"value", "updated_at"}, nil, nil
		},
	}
	w := &Worker{st: openWorkerStubStore(t, state)}
	got := w.loadHygieneConfig(context.Background())
	if !got.EnableReplayGain || got.StripJunkTags || got.FetchCoverArt || !got.EmbedCoverArt || got.LyricsMode != "both" || got.MaxGenres != 2 {
		t.Fatalf("loadHygieneConfig = %+v, want %+v", got, custom)
	}
}

func TestApplyTrackHygieneSingleFFmpegPassAndPathGuard(t *testing.T) {
	tmp := t.TempDir()
	rwDir := filepath.Join(tmp, "music")
	roDir := filepath.Join(tmp, "readonly")
	if err := os.MkdirAll(rwDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}

	callCount := filepath.Join(tmp, "ffmpeg-calls.log")
	argsLog := filepath.Join(tmp, "ffmpeg-last-args.log")
	fakeFFmpeg := filepath.Join(tmp, "ffmpeg")
	script := `#!/bin/sh
echo "$*" >> "` + callCount + `"
case "$*" in
  *ebur128*)
    echo "  Integrated loudness:" >&2
    echo "    I:         -14.0 LUFS" >&2
    echo "  True peak:" >&2
    echo "    Peak:      -6.0 dBFS" >&2
    exit 0
    ;;
esac
printf '%s\n' "$@" > "` + argsLog + `"
for last in "$@"; do :; done
printf 'audio' > "$last"
`
	if err := os.WriteFile(fakeFFmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeFFprobe := filepath.Join(tmp, "ffprobe")
	probeScript := `#!/bin/sh
echo '{"format":{"duration":"180.0","bit_rate":"900000","tags":{"title":"Song","artist":"Artist","genre":"hip hop; dnb"}},"streams":[{"codec_type":"audio","sample_rate":"44100","bits_per_sample":16}]}'
`
	if err := os.WriteFile(fakeFFprobe, []byte(probeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{rwDir}, []string{roDir})
	ffBackend := &FFmpegTagBackend{FFprobeBin: fakeFFprobe, FFmpegBin: fakeFFmpeg}

	rwTrack := filepath.Join(rwDir, "track.flac")
	if err := os.WriteFile(rwTrack, []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}
	roTrack := filepath.Join(roDir, "ro.flac")
	if err := os.WriteFile(roTrack, []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultHygieneConfig()
	cfg.EnableReplayGain = true

	// Read-only path must be rejected before running ffmpeg.
	if err := ApplyTrackHygiene(context.Background(), roTrack, cfg, guard, ffBackend); err == nil {
		t.Fatal("expected PathGuard error on read-only path")
	}
	if _, err := os.Stat(callCount); !os.IsNotExist(err) {
		t.Fatal("expected zero ffmpeg calls on read-only path")
	}

	// Writable path must collapse genre normalization, junk-tag stripping, and ReplayGain into ONE copy pass.
	if err := ApplyTrackHygiene(context.Background(), rwTrack, cfg, guard, ffBackend); err != nil {
		t.Fatalf("ApplyTrackHygiene err: %v", err)
	}
	callsRaw, err := os.ReadFile(callCount)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(callsRaw)), "\n")
	copyPasses := 0
	for _, ln := range lines {
		if !strings.Contains(ln, "ebur128") {
			copyPasses++
		}
	}
	if copyPasses != 1 {
		t.Fatalf("expected 1 ffmpeg metadata copy pass, got %d (all calls:\n%s)", copyPasses, string(callsRaw))
	}
	argsRaw, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	argsStr := string(argsRaw)
	for _, want := range []string{
		"genre=Hip-Hop; Drum and Bass",
		"encoder=",
		"REPLAYGAIN_TRACK_GAIN=-4.00 dB",
		"REPLAYGAIN_TRACK_PEAK=0.501187",
	} {
		if !strings.Contains(argsStr, want) {
			t.Fatalf("expected %q in single ffmpeg pass args:\n%s", want, argsStr)
		}
	}
}

func TestApplyAlbumReplayGain(t *testing.T) {
	tmp := t.TempDir()
	rwDir := filepath.Join(tmp, "music")
	roDir := filepath.Join(tmp, "ro")
	_ = os.MkdirAll(rwDir, 0o755)
	_ = os.MkdirAll(roDir, 0o755)

	argsLog := filepath.Join(tmp, "album-rg-args.log")
	fakeFFmpeg := filepath.Join(tmp, "ffmpeg")
	script := `#!/bin/sh
case "$*" in
  *concat*ebur128*)
    echo "    I:         -16.0 LUFS" >&2
    echo "    Peak:      -3.0 dBFS" >&2
    exit 0
    ;;
  *ebur128*)
    echo "    I:         -15.0 LUFS" >&2
    echo "    Peak:      -6.0 dBFS" >&2
    exit 0
    ;;
esac
printf '%s\n' "$@" >> "` + argsLog + `"
for last in "$@"; do :; done
printf 'audio' > "$last"
`
	if err := os.WriteFile(fakeFFmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t1 := filepath.Join(rwDir, "01.flac")
	t2 := filepath.Join(rwDir, "02.flac")
	ro := filepath.Join(roDir, "03.flac")
	_ = os.WriteFile(t1, []byte("a"), 0o644)
	_ = os.WriteFile(t2, []byte("b"), 0o644)
	_ = os.WriteFile(ro, []byte("c"), 0o644)

	guard := tagger.NewPathGuard([]string{rwDir}, []string{roDir})
	if err := ApplyAlbumReplayGain(context.Background(), fakeFFmpeg, []string{t1, ro}, guard); err == nil {
		t.Fatal("expected PathGuard error when any path is read-only")
	}

	if err := ApplyAlbumReplayGain(context.Background(), fakeFFmpeg, []string{t1, t2}, guard); err != nil {
		t.Fatalf("ApplyAlbumReplayGain err: %v", err)
	}
	raw, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{
		"REPLAYGAIN_ALBUM_GAIN=-2.00 dB",
		"REPLAYGAIN_ALBUM_PEAK=0.707946",
		"REPLAYGAIN_TRACK_GAIN=-3.00 dB",
		"REPLAYGAIN_TRACK_PEAK=0.501187",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expected %q in album replaygain args:\n%s", want, s)
		}
	}
}

func TestPromoteStagedTrackWiresHygiene(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(musicRoot, 0o755)
	_ = os.MkdirAll(stagingRoot, 0o755)

	staged := filepath.Join(stagingRoot, "01.flac")
	_ = os.WriteFile(staged, []byte("audio"), 0o644)

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	expectedDst := filepath.Join(musicRoot, "Artist", "Album", "01 - Track One.flac")
	mb := &memTagBackend{
		tags: map[string]tagger.AudioTags{
			staged:      {Genres: []string{"hip hop"}},
			expectedDst: {Genres: []string{"hip hop"}},
		},
	}
	// Disable strip_junk_tags in hygiene_config so test runs purely against memTagBackend without external ffmpeg binary.
	hygRaw, _ := json.Marshal(HygieneConfig{
		GenreAliases:  map[string]string{"hip hop": "Hip-Hop"},
		MaxGenres:     3,
		StripJunkTags: false,
	})
	state := &workerStubState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "FROM daemon_state") && (strings.Contains(query, "hygiene_config") || (len(args) > 0 && args[0].Value == "hygiene_config")) {
				return []string{"value"}, [][]driver.Value{{string(hygRaw)}}, nil
			}
			return []string{"value", "updated_at"}, nil, nil
		},
	}

	w := NewWorker(Config{MusicRoot: musicRoot, StagingRoot: stagingRoot}, openWorkerStubStore(t, state), nil, nil, nil, nil, tagger.New(guard, mb), guard, nil, nil, nil)
	rel := domain.Release{Title: "Album", ArtistCredit: "Artist"}
	tr := domain.TrackManifest{DiscNumber: 1, Position: 1, Title: "Track One"}
	dst, _, err := w.promoteStagedTrack(context.Background(), staged, rel, tr, "", false, nil)
	if err != nil {
		t.Fatalf("promoteStagedTrack err: %v", err)
	}
	gotTags, _ := mb.ReadTags(context.Background(), dst)
	if len(gotTags.Genres) != 1 || gotTags.Genres[0] != "Hip-Hop" {
		t.Fatalf("expected normalized genre [Hip-Hop] after promoteStagedTrack, got %v", gotTags.Genres)
	}
}

type coverMemBackend struct {
	memTagBackend
	mu     sync.Mutex
	covers map[string][]byte
}

func (c *coverMemBackend) WriteCoverArt(_ context.Context, path string, data []byte, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.covers == nil {
		c.covers = make(map[string][]byte)
	}
	c.covers[path] = append([]byte(nil), data...)
	return nil
}

func TestCoverArtFetchFallbackAndPathGuard(t *testing.T) {
	caaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/release/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.Contains(r.URL.Path, "/release-group/") {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("JPEGDATA"))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer caaSrv.Close()

	tmp := t.TempDir()
	rwDir := filepath.Join(tmp, "music", "Artist", "Album")
	roDir := filepath.Join(tmp, "ro", "Artist", "Album")
	_ = os.MkdirAll(rwDir, 0o755)
	_ = os.MkdirAll(roDir, 0o755)
	rwTrack := filepath.Join(rwDir, "01 - Track.flac")
	roTrack := filepath.Join(roDir, "01 - Track.flac")
	_ = os.WriteFile(rwTrack, []byte("a"), 0o644)
	_ = os.WriteFile(roTrack, []byte("b"), 0o644)

	guard := tagger.NewPathGuard([]string{filepath.Join(tmp, "music")}, []string{filepath.Join(tmp, "ro")})
	cb := &coverMemBackend{}
	w := &Worker{
		cfg:    Config{CoverArtBaseURL: caaSrv.URL},
		guard:  guard,
		tagger: tagger.New(guard, cb),
	}
	rel := domain.Release{
		MBID:             "11111111-1111-4111-8111-111111111111",
		ReleaseGroupMBID: "22222222-2222-4222-8222-222222222222",
	}
	hyg := HygieneConfig{FetchCoverArt: true, EmbedCoverArt: true}

	// Read-only album dir must never get cover.jpg or embedded art.
	w.applyReleaseCoverArt(context.Background(), rel, []string{roTrack}, hyg)
	if _, err := os.Stat(filepath.Join(roDir, "cover.jpg")); !os.IsNotExist(err) {
		t.Fatal("expected no cover.jpg in read-only directory")
	}
	if len(cb.covers[roTrack]) > 0 {
		t.Fatal("expected no embedded cover on read-only track")
	}

	// Writable album dir gets cover.jpg from release-group fallback and embeds into track.
	w.applyReleaseCoverArt(context.Background(), rel, []string{rwTrack}, hyg)
	gotCover, err := os.ReadFile(filepath.Join(rwDir, "cover.jpg"))
	if err != nil || string(gotCover) != "JPEGDATA" {
		t.Fatalf("cover.jpg = %q (err=%v), want JPEGDATA", string(gotCover), err)
	}
	if string(cb.covers[rwTrack]) != "JPEGDATA" {
		t.Fatalf("embedded cover = %q, want JPEGDATA", string(cb.covers[rwTrack]))
	}
}

type crossEditionMB struct {
	best     domain.Release
	releases map[string]domain.Release
	group    []domain.Release
}

func (m *crossEditionMB) GetRelease(_ context.Context, mbid string) (domain.Release, error) {
	return m.releases[mbid], nil
}

func (m *crossEditionMB) ResolveBestRelease(_ context.Context, _ string) (domain.Release, error) {
	return m.best, nil
}

func (m *crossEditionMB) ListArtistReleaseGroups(_ context.Context, _ string) ([]domain.ReleaseGroup, error) {
	return nil, nil
}

func (m *crossEditionMB) GetReleaseGroupReleases(_ context.Context, _ string) ([]domain.Release, error) {
	return m.group, nil
}

func TestHandleReleaseAcquireCrossEditionFallback(t *testing.T) {
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(musicRoot, 0o755)
	_ = os.MkdirAll(stagingRoot, 0o755)

	stagedFile := filepath.Join(stagingRoot, "01 - Track One.flac")
	_ = os.WriteFile(stagedFile, []byte("flac"), 0o644)

	jpID := "11111111-1111-4111-8111-111111111111"
	usID := "22222222-2222-4222-8222-222222222222"
	rgID := "33333333-3333-4333-8333-333333333333"

	jpRel := domain.Release{
		MBID:             jpID,
		ReleaseGroupMBID: rgID,
		Title:            "Test Album",
		ArtistCredit:     "Test Artist",
		Country:          "JP",
		Status:           "Official",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "Track One"},
			{DiscNumber: 1, Position: 2, Title: "Japan Bonus Track"},
		},
	}
	usRel := domain.Release{
		MBID:             usID,
		ReleaseGroupMBID: rgID,
		Title:            "Test Album",
		ArtistCredit:     "Test Artist",
		Country:          "US",
		Status:           "Official",
		Tracks: []domain.TrackManifest{
			{DiscNumber: 1, Position: 1, Title: "Track One"},
		},
	}
	mbStub := &crossEditionMB{
		best:     jpRel,
		releases: map[string]domain.Release{jpID: jpRel, usID: usRel},
		group:    []domain.Release{jpRel, usRel},
	}

	sl := &fakeSlskdClient{
		searchResp: slskd.Search{
			IsComplete: true,
			Responses: []slskd.SearchResponse{
				{
					Username: "peer1",
					Files: []slskd.SearchFile{
						{Filename: `@@peer1\Test Artist\Test Album\01 - Track One.flac`, Size: 15000000, Length: 180},
					},
				},
			},
		},
		translateMap: map[string]string{
			`@@peer1\Test Artist\Test Album\01 - Track One.flac`: stagedFile,
		},
	}

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	tb := &memTagBackend{tags: map[string]tagger.AudioTags{stagedFile: {}}}
	w := NewWorker(
		Config{
			MusicRoot:       musicRoot,
			StagingRoot:     stagingRoot,
			HygieneDefaults: &HygieneConfig{StripJunkTags: false, FetchCoverArt: false},
		},
		nil, nil, mbStub, sl, nil, tagger.New(guard, tb), guard, nil, nil, nil,
	)

	err := w.handleReleaseAcquire(context.Background(), ReleaseAcquirePayload{
		ReleaseGroupMBID: rgID,
		ArtistName:       "Test Artist",
		Title:            "Test Album",
	})
	if err != nil {
		t.Fatalf("expected cross-edition fallback to succeed, got: %v", err)
	}
	expectedDst := filepath.Join(musicRoot, "Test Artist", "Test Album", "01 - Track One.flac")
	if _, statErr := os.Stat(expectedDst); statErr != nil {
		t.Fatalf("expected fallback release track promoted to %s: %v", expectedDst, statErr)
	}
}

func TestAcoustIDClientLookupFile(t *testing.T) {
	tmp := t.TempDir()
	fakeFpcalc := filepath.Join(tmp, "fpcalc")
	if err := os.WriteFile(fakeFpcalc, []byte("#!/bin/sh\necho DURATION=210\necho FINGERPRINT=AQADtMkk\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	audio := filepath.Join(tmp, "unknown.mp3")
	_ = os.WriteFile(audio, []byte("mp3"), 0o644)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("client") != "test-key" || r.FormValue("fingerprint") != "AQADtMkk" || !strings.Contains(r.FormValue("meta"), "releases") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"results": []map[string]any{
				{
					"id":    "aid-1",
					"score": 0.96,
					"recordings": []map[string]any{
						{
							"id":    "44444444-4444-4444-8444-444444444444",
							"title": "Identified Song",
							"artists": []map[string]any{
								{"id": "55555555-5555-4555-8555-555555555555", "name": "Identified Artist"},
							},
							"releasegroups": []map[string]any{
								{
									"id":    "66666666-6666-4666-8666-666666666666",
									"title": "Identified Album",
									"releases": []map[string]any{
										{
											"id":      "77777777-7777-4777-8777-777777777777",
											"title":   "Identified Album",
											"country": "JP",
											"mediums": []map[string]any{{"trackcount": 10}},
										},
									},
								},
							},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	cli := NewAcoustIDClient("test-key", fakeFpcalc)
	cli.BaseURL = srv.URL
	matches, err := cli.LookupFile(context.Background(), audio)
	if err != nil {
		t.Fatalf("LookupFile err: %v", err)
	}
	if len(matches) != 1 || matches[0].RecordingMBID != "44444444-4444-4444-8444-444444444444" || matches[0].Artist != "Identified Artist" || matches[0].Album != "Identified Album" || matches[0].ReleaseMBID != "77777777-7777-4777-8777-777777777777" || matches[0].TrackCount != 10 {
		t.Fatalf("unexpected matches: %+v", matches)
	}
}

func TestWorkerConfigAndImportListStatus(t *testing.T) {
	ctx := context.Background()

	// 1. liveQualityProfile reads default_monitoring_rule + cutoff_tier.
	ruleJSON := `{"quality_profile":"320_or_better","cutoff_tier":"mp3-320"}`
	// 2. shouldMonitorRG reads artist_rule:<mbid> and handles year-only future dates.
	artistMBID := "11111111-1111-4111-8111-111111111111"
	artistRuleJSON := `{"scope":"future"}`
	state := &workerStubState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "FROM daemon_state") && len(args) > 0 {
				switch args[0].Value {
				case "default_monitoring_rule":
					return []string{"value", "updated_at"}, [][]driver.Value{{ruleJSON, time.Now().UTC()}}, nil
				case "artist_rule:" + artistMBID:
					return []string{"value", "updated_at"}, [][]driver.Value{{artistRuleJSON, time.Now().UTC()}}, nil
				}
			}
			return []string{"value", "updated_at"}, nil, nil
		},
	}
	w := &Worker{st: openWorkerStubStore(t, state)}
	prof := w.liveQualityProfile(ctx)
	if prof.Cutoff != judge.TierMP3320 {
		t.Fatalf("liveQualityProfile Cutoff = %q, want %q", prof.Cutoff, judge.TierMP3320)
	}
	curYear := time.Now().UTC().Format("2006")
	if !w.shouldMonitorRG(ctx, artistMBID, domain.ReleaseGroup{Title: "This Year", FirstReleaseDate: curYear}) {
		t.Fatalf("expected year-only current-year release %q to satisfy future scope", curYear)
	}
	if w.shouldMonitorRG(ctx, artistMBID, domain.ReleaseGroup{Title: "Old", FirstReleaseDate: "2001-01-01"}) {
		t.Fatal("expected old release to fail future scope")
	}

	// 3. SetDirectoryConfig updates MusicRoot, StagingRoot, and derived QuarantineDir.
	w.SetDirectoryConfig("/old-music", "/old-stage", nil)
	w.SetDirectoryConfig("/new-music", "/new-stage", []string{"/ro"})
	mr, sr, qd := w.dirs()
	if mr != "/new-music" || sr != "/new-stage" || qd != filepath.Join("/new-stage", "quarantine") {
		t.Fatalf("unexpected dirs after SetDirectoryConfig: (%q, %q, %q)", mr, sr, qd)
	}

	// 4. SyncImportList inserts status='pending' (never 'queued').
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:120,Artist - Song\n/a.flac\n"))
	}))
	defer srv.Close()

	var insertedStatus string
	stImport := &workerStubState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "FROM library_tracks") || strings.Contains(query, "FROM wanted_items") {
				return []string{"exists"}, [][]driver.Value{{false}}, nil
			}
			if strings.Contains(query, "INSERT INTO wanted_items") {
				for _, a := range args {
					if s, ok := a.Value.(string); ok && (s == "pending" || s == "queued") {
						insertedStatus = s
					}
				}
				return []string{"id"}, [][]driver.Value{{int64(7)}}, nil
			}
			if strings.Contains(query, "INSERT INTO jobs") {
				return []string{"id"}, [][]driver.Value{{int64(9)}}, nil
			}
			return []string{"id"}, nil, nil
		},
	}
	st := openWorkerStubStore(t, stImport)
	n, err := SyncImportList(ctx, st, NewPostgresQueue(st), ImportList{ID: 1, Kind: "m3u", Source: srv.URL, Enabled: true}, srv.Client())
	if err != nil || n != 1 {
		t.Fatalf("SyncImportList = (%d, %v), want (1, nil)", n, err)
	}
	if insertedStatus != string(domain.WantedStatusPending) {
		t.Fatalf("SyncImportList inserted wanted status %q, want %q", insertedStatus, domain.WantedStatusPending)
	}
}

func TestWorkerConcurrencyLeaseAndStateMachine(t *testing.T) {
	ctx := context.Background()

	// 1. EndNowPlaying never races into negative / clobbers BeginNowPlaying.
	sched := NewUsageScheduler(DefaultSleepConfig(), time.Now())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				sched.BeginNowPlaying()
				sched.EndNowPlaying()
				sched.EndNowPlaying()
			}
		}()
	}
	wg.Wait()
	if got := sched.nowPlaying.Load(); got < 0 {
		t.Fatalf("nowPlaying underflowed: %d", got)
	}

	// 2. Lease heartbeat extends active job lease and exhausted attempts mark wanted_items failed.
	var extendCalls atomic.Int32
	var markedFailed atomic.Bool
	state := &workerStubState{
		onQuery: func(query string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "FROM wanted_items") {
				return []string{"id", "kind", "release_mbid", "release_group_mbid", "recording_mbid", "artist_name", "title", "status", "slskd_search_id", "slskd_username", "staged_path", "failed_peers", "last_error", "requested_by", "created_at", "updated_at"},
					[][]driver.Value{{int64(77), "recording", "", "", "", "Artist", "Song", "downloading", "", "", "", "{}", "", "", time.Now().UTC(), time.Now().UTC()}}, nil
			}
			return []string{"id"}, nil, nil
		},
	}
	st := openWorkerStubStore(t, state)
	hbQ := &heartbeatTestQueue{
		job: &Job{
			ID:          10,
			Kind:        JobKindArtistMonitor,
			Payload:     json.RawMessage(`{"wanted_id":77,"artist_mbid":"11111111-1111-4111-8111-111111111111","artist_name":"Artist"}`),
			Attempts:    3,
			MaxAttempts: 3,
		},
		onExtend: func() { extendCalls.Add(1) },
	}
	hbDir := t.TempDir()
	slowMB := &slowFailMB{sleep: 140 * time.Millisecond}
	w := NewWorker(Config{MusicRoot: hbDir, StagingRoot: hbDir, LeaseDuration: 150 * time.Millisecond}, st, hbQ, slowMB, nil, nil, nil, nil, nil, nil, nil)
	_, _ = w.RunOnce(ctx)
	state.mu.Lock()
	for _, q := range state.queries {
		if strings.Contains(q.query, "UPDATE wanted_items") {
			markedFailed.Store(true)
		}
	}
	state.mu.Unlock()
	if extendCalls.Load() == 0 {
		t.Fatal("expected lease heartbeat to call ExtendLease during slow job")
	}
	if !markedFailed.Load() {
		t.Fatal("expected exhausted job to mark wanted_items failed")
	}

	// 3. Transient slskd error in handleReleaseAcquire must NOT mark wanted_items failed.
	var failedOnTransient atomic.Bool
	relState := &workerStubState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "UPDATE wanted_items") {
				for _, a := range args {
					if s, ok := a.Value.(string); ok && s == "failed" {
						failedOnTransient.Store(true)
					}
				}
			}
			return []string{"id"}, nil, nil
		},
	}
	tmp := t.TempDir()
	rw := filepath.Join(tmp, "music")
	stg := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(rw, 0o755)
	_ = os.MkdirAll(stg, 0o755)
	guard := tagger.NewPathGuard([]string{rw, stg}, nil)
	relMB := &fakeMBClient{release: domain.Release{
		MBID:         "11111111-1111-4111-8111-111111111111",
		Title:        "Album",
		ArtistCredit: "Artist",
		Tracks:       []domain.TrackManifest{{DiscNumber: 1, Position: 1, Title: "Track One", DurationMS: 180000}},
	}}
	relSl := &fakeSlskdClient{
		searchResp: slskd.Search{Responses: []slskd.SearchResponse{{
			Username: "peer1",
			Files:    []slskd.SearchFile{{Filename: `@@peer1\Artist\Album\01 - Track One.flac`, Size: 20000000, Length: 180}},
		}}},
		failUsers: map[string]error{"peer1": slskd.ErrTransientOutage},
	}
	relW := NewWorker(Config{MusicRoot: rw, StagingRoot: stg}, openWorkerStubStore(t, relState), nil, relMB, relSl, nil, tagger.New(guard, nil), guard, nil, nil, nil)
	if err := relW.handleReleaseAcquire(ctx, ReleaseAcquirePayload{WantedID: 5, ReleaseMBID: relMB.release.MBID}); !errors.Is(err, slskd.ErrTransientOutage) {
		t.Fatalf("expected ErrTransientOutage, got %v", err)
	}
	if failedOnTransient.Load() {
		t.Fatal("wanted_items was prematurely marked failed on transient slskd outage")
	}
	if !isTransientSlskdErr(slskd.ErrSoulseekBanned) || !isTransientSlskdErr(slskd.ErrSoulseekLoggedOut) {
		t.Fatal("expected Soulseek ban/logged-out errors to defer instead of failing wanted_items")
	}

	// 4. Partial EnqueueBatch (len(Failed) > 0) cancels partial transfers and fails candidate.
	partSl := &partialEnqueueSlskd{
		fakeSlskdClient: fakeSlskdClient{},
	}
	cand := scoredReleaseCandidate{
		folder: slskd.FolderCandidate{
			Username: "partialPeer",
			Files:    []slskd.SearchFile{{Filename: "01.flac", Size: 1000}},
		},
		verdict: judge.ReleaseVerdict{
			FileForTrack: []int{0},
			AudioFiles:   []judge.ListingFile{{Filename: "01.flac", Path: "01.flac"}},
		},
	}
	_, _, planned, pErr := relW.attemptCandidateDownload(ctx, ReleaseAcquirePayload{}, relMB.release, cand, partSl, new([]string), DefaultHygieneConfig())
	if !planned || pErr == nil || len(partSl.deleted) == 0 {
		t.Fatalf("expected partial enqueue rejection & transfer cleanup: planned=%v err=%v deleted=%v", planned, pErr, partSl.deleted)
	}
}

type slowFailMB struct {
	fakeMBClient
	sleep time.Duration
}

func (s *slowFailMB) ListArtistReleaseGroups(context.Context, string) ([]domain.ReleaseGroup, error) {
	time.Sleep(s.sleep)
	return nil, errors.New("mb boom")
}

type heartbeatTestQueue struct {
	job      *Job
	onExtend func()
}

func (q *heartbeatTestQueue) Enqueue(context.Context, string, any, time.Time) (int64, error) {
	return 1, nil
}

func (q *heartbeatTestQueue) EnqueueIdempotent(context.Context, string, any, string, string, time.Time) (int64, error) {
	return 1, nil
}

func (q *heartbeatTestQueue) ClaimNext(context.Context, time.Duration) (*Job, error) {
	return q.job, nil
}

func (q *heartbeatTestQueue) ExtendLease(context.Context, int64, time.Duration) error {
	q.onExtend()
	return nil
}

func (q *heartbeatTestQueue) Complete(context.Context, int64) error             { return nil }
func (q *heartbeatTestQueue) Fail(context.Context, int64, error) error          { return nil }
func (q *heartbeatTestQueue) SweepExpiredLeases(context.Context) (int64, error) { return 0, nil }
func (q *heartbeatTestQueue) IsQueuePaused(context.Context) (bool, error)       { return false, nil }
func (q *heartbeatTestQueue) SetQueuePaused(context.Context, bool) error        { return nil }

type partialEnqueueSlskd struct{ fakeSlskdClient }

func (p *partialEnqueueSlskd) EnqueueBatch(context.Context, string, []slskd.EnqueueFile) (slskd.EnqueueResult, error) {
	return slskd.EnqueueResult{
		Transfers: []slskd.Transfer{{ID: "t-partial"}},
		Failed:    []slskd.EnqueueFailure{{Filename: "02.flac", Message: "denied"}},
	}, nil
}

type staticLyricsFetcher struct {
	res lyrics.LookupResult
}

func (f staticLyricsFetcher) GetLyrics(context.Context, lyrics.LookupRequest) (lyrics.LookupResult, error) {
	return f.res, nil
}

type failWriteTagBackend struct{ stubUpgradeTagBackend }

func (failWriteTagBackend) WriteTags(context.Context, string, tagger.TagPatch) error {
	return errors.New("write tags failed")
}

func TestHandleLyricsBackfillPreservesSidecarOnEmbedError(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	stagingDir := filepath.Join(root, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	trackPath := filepath.Join(musicDir, "Artist", "Album", "01.flac")
	if err := os.MkdirAll(filepath.Dir(trackPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trackPath, []byte("flac"), 0o644); err != nil {
		t.Fatal(err)
	}

	hygRaw, _ := json.Marshal(HygieneConfig{LyricsMode: "embed"})
	st := openWorkerStubStore(t, &workerStubState{
		onQuery: func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(q, "daemon_state") && strings.Contains(q, "key =") {
				return []string{"value"}, [][]driver.Value{{hygRaw}}, nil
			}
			if strings.Contains(q, "FROM library_tracks lt") {
				return []string{"id", "path", "release_mbid", "recording_mbid", "artist_credit", "album_title", "track_title", "disc_number", "track_number", "duration_ms", "read_only", "ignore_cutoff", "starred", "lyric_status", "lyric_checked_at", "search_norm", "created_at", "format", "bitrate_kbps", "bit_depth", "sample_rate", "size_bytes", "genres", "release_group_mbid", "release_track_mbid", "album_artist", "year", "ctime", "ignore_mb_matching"},
					[][]driver.Value{{int64(1), trackPath, "", "", "Artist", "Album", "Song", int64(1), int64(1), int64(180000), false, false, false, "", nil, "", time.Now().UTC(), "flac", int64(0), int64(16), int64(44100), int64(4), "", "", "", "Artist", int64(2024), time.Now().UTC(), false}}, nil
			}
			return nil, nil, nil
		},
	})
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	tgr := tagger.New(guard, &failWriteTagBackend{})
	lyr := lyrics.NewService(staticLyricsFetcher{
		res: lyrics.LookupResult{Status: domain.LyricStatusSynced, SyncedLyrics: "[00:01.00] Hello"},
	}, guard)
	w := NewWorker(Config{MusicRoot: musicDir, StagingRoot: stagingDir}, st, nil, nil, nil, nil, tgr, guard, nil, lyr, nil)
	if err := w.handleLyricsBackfill(context.Background(), LyricsBackfillPayload{Paths: []string{trackPath}}); err != nil {
		t.Fatalf("handleLyricsBackfill: %v", err)
	}
	sidecar := filepath.Join(filepath.Dir(trackPath), "01.lrc")
	if _, err := os.Stat(sidecar); err != nil {
		t.Fatalf("expected .lrc sidecar preserved on embed failure: %v", err)
	}
}

func TestPromoteStagedTrackIgnoreCutoffCrossExtRollbackAndCoverDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	stagingRoot := filepath.Join(root, "staging")
	albumDir := filepath.Join(musicRoot, "Artist", "Album")
	for _, d := range []string{albumDir, stagingRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	tgr := tagger.New(guard, &stubUpgradeTagBackend{})

	// 1. commonAlbumDir returns "" when LCA == MusicRoot.
	pA := filepath.Join(musicRoot, "ArtistA", "01.flac")
	pB := filepath.Join(musicRoot, "ArtistB", "01.flac")
	if got := commonAlbumDir([]string{pA, pB}, guard); got != "" {
		t.Fatalf("commonAlbumDir across artists = %q, want empty", got)
	}

	// 2. IgnoreCutoff blocks findExistingTrackMeetingCutoff skip & promoteStagedTrackInternal unless forceReplace.
	mp3Path := filepath.Join(albumDir, "01 - Song.mp3")
	if err := os.WriteFile(mp3Path, []byte("old-mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	recMBID := "22222222-2222-2222-2222-222222222222"
	st := openWorkerStubStore(t, &workerStubState{
		onQuery: func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(q, "lt.ignore_cutoff") && strings.Contains(q, "recording_mbid =") {
				return []string{"path", "bitrate_kbps", "bit_depth", "sample_rate", "duration_ms", "ignore_cutoff"},
					[][]driver.Value{{mp3Path, int64(192), int64(0), int64(0), int64(180000), true}}, nil
			}
			if strings.Contains(q, "FROM library_tracks lt") {
				return []string{"id", "path", "release_mbid", "recording_mbid", "artist_credit", "album_title", "track_title", "disc_number", "track_number", "duration_ms", "read_only", "ignore_cutoff", "starred", "lyric_status", "lyric_checked_at", "search_norm", "created_at", "format", "bitrate_kbps", "bit_depth", "sample_rate", "size_bytes", "genres", "release_group_mbid", "release_track_mbid", "album_artist", "year", "ctime", "ignore_mb_matching"},
					[][]driver.Value{{int64(1), mp3Path, "", recMBID, "Artist", "Album", "Song", int64(1), int64(1), int64(180000), false, true, false, "", nil, "", time.Now().UTC(), "mp3", int64(192), int64(0), int64(0), int64(7), "", "", "", "Artist", int64(2024), time.Now().UTC(), false}}, nil
			}
			return nil, nil, nil
		},
	})
	w := NewWorker(Config{
		MusicRoot:      musicRoot,
		StagingRoot:    stagingRoot,
		PathRules:      tagger.DefaultPathRulesConfig(),
		QualityProfile: judge.DefaultQualityProfile(),
	}, st, nil, nil, nil, nil, tgr, guard, nil, nil, nil)
	if ep, ok := w.findExistingTrackMeetingCutoff(ctx, recMBID, 0, judge.DefaultQualityProfile()); !ok || ep != mp3Path {
		t.Fatalf("expected IgnoreCutoff track to satisfy cutoff check: ok=%v ep=%q", ok, ep)
	}
	if _, ok := w.findExistingTrackMeetingCutoff(ctx, recMBID, 240000, judge.DefaultQualityProfile()); ok {
		t.Fatal("expected >10s duration mismatch to reject existing track reuse")
	}
	rel := domain.Release{MBID: "11111111-1111-1111-1111-111111111111", Title: "Album", ArtistCredit: "Artist"}
	tr1 := domain.TrackManifest{DiscNumber: 1, Position: 1, Title: "Song", ArtistCredit: "Artist", RecordingMBID: recMBID}
	stagedFLAC := filepath.Join(stagingRoot, "01.flac")
	if err := os.WriteFile(stagedFLAC, []byte("new-flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.promoteStagedTrackInternal(ctx, stagedFLAC, rel, tr1, "", false, nil, HygieneOptions{}, false, nil); err != nil {
		t.Fatalf("promoteStagedTrackInternal locked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(albumDir, "01 - Song.flac")); !os.IsNotExist(err) {
		t.Fatalf("expected locked track NOT to be replaced without forceReplace")
	}

	// 3. Cross-extension inferior incoming file (.mp3 when .flac exists) must not remain on disk.
	wNoLock := NewWorker(Config{
		MusicRoot:      musicRoot,
		StagingRoot:    stagingRoot,
		PathRules:      tagger.DefaultPathRulesConfig(),
		QualityProfile: judge.DefaultQualityProfile(),
	}, nil, nil, nil, nil, nil, tgr, guard, nil, nil, nil)
	_ = os.Remove(mp3Path)
	existingFLAC := filepath.Join(albumDir, "01 - Song.flac")
	if err := os.WriteFile(existingFLAC, []byte("existing-flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	stagedInferior := filepath.Join(stagingRoot, "inferior.mp3")
	if err := os.WriteFile(stagedInferior, []byte("low-mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	keeper, _, err := wNoLock.promoteStagedTrack(ctx, stagedInferior, rel, tr1, "", false, nil)
	if err != nil || keeper != existingFLAC {
		t.Fatalf("expected existing superior flac kept, got keeper=%q err=%v", keeper, err)
	}
	if _, err := os.Stat(mp3Path); !os.IsNotExist(err) {
		t.Fatalf("expected inferior cross-extension mp3 discarded, not left beside flac")
	}

	// 4. Partial release rollback restores overwritten track & superseded sibling + moved .lrc.
	_ = os.Remove(existingFLAC)
	if err := os.WriteFile(mp3Path, []byte("orig-mp3"), 0o644); err != nil {
		t.Fatal(err)
	}
	lrcPath := filepath.Join(albumDir, "01 - Song.lrc")
	if err := os.WriteFile(lrcPath, []byte("[00:01.00] Keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr2Path := filepath.Join(albumDir, "02 - Two.flac")
	if err := os.WriteFile(tr2Path, []byte("orig-two"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr2 := domain.TrackManifest{DiscNumber: 1, Position: 2, Title: "Two", ArtistCredit: "Artist"}
	staged1 := filepath.Join(stagingRoot, "up1.flac")
	staged2 := filepath.Join(stagingRoot, "up2.flac")
	if err := os.WriteFile(staged1, []byte("new-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged2, []byte("new-2"), 0o644); err != nil {
		t.Fatal(err)
	}
	var rollbacks []rollbackEntry
	if _, _, err := wNoLock.promoteStagedTrackInternal(ctx, staged1, rel, tr1, "", false, nil, HygieneOptions{}, true, &rollbacks); err != nil {
		t.Fatalf("promote track 1: %v", err)
	}
	if _, _, err := wNoLock.promoteStagedTrackInternal(ctx, staged2, rel, tr2, "", false, nil, HygieneOptions{}, true, &rollbacks); err != nil {
		t.Fatalf("promote track 2: %v", err)
	}
	wNoLock.rollbackCandidate(ctx, rollbacks, musicRoot)
	if data, rErr := os.ReadFile(mp3Path); rErr != nil || string(data) != "orig-mp3" {
		t.Fatalf("expected superseded mp3 restored, got err=%v data=%q", rErr, string(data))
	}
	if data, rErr := os.ReadFile(lrcPath); rErr != nil || string(data) != "[00:01.00] Keep" {
		t.Fatalf("expected moved .lrc restored, got err=%v data=%q", rErr, string(data))
	}
	if _, sErr := os.Stat(existingFLAC); !os.IsNotExist(sErr) {
		t.Fatalf("expected promoted flac removed on rollback")
	}
	if data, rErr := os.ReadFile(tr2Path); rErr != nil || string(data) != "orig-two" {
		t.Fatalf("expected overwritten track 2 restored, got err=%v data=%q", rErr, string(data))
	}
}

func TestVerifyYtdlpAcoustIDAndMultiPressingAcquire(t *testing.T) {
	tmp := t.TempDir()
	stg := filepath.Join(tmp, "staging")
	quarantineDir := filepath.Join(stg, "quarantine")
	_ = os.MkdirAll(stg, 0o755)
	_ = os.MkdirAll(quarantineDir, 0o755)

	fakeFpcalc := filepath.Join(tmp, "fpcalc")
	if err := os.WriteFile(fakeFpcalc, []byte("#!/bin/sh\necho DURATION=200\necho FINGERPRINT=AQAA\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	var mode atomic.Int32
	acSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1: // High-confidence mismatch -> quarantine
			_, _ = w.Write([]byte(`{"status":"ok","results":[{"score":0.95,"recordings":[{"id":"99999999-9999-4999-8999-999999999999","title":"Wrong Remix Cover","artists":[{"id":"art-other","name":"Someone Else"}]}]}]}`))
		case 2: // Matching target -> allow
			_, _ = w.Write([]byte(`{"status":"ok","results":[{"score":0.92,"recordings":[{"id":"11111111-1111-4111-8111-111111111111","title":"Right Track","artists":[{"id":"art-1","name":"Target Artist"}]}]}]}`))
		default: // Transient HTTP 500 -> do not block
			http.Error(w, "upstream busy", http.StatusInternalServerError)
		}
	}))
	defer acSrv.Close()

	cli := NewAcoustIDClient("app-key", fakeFpcalc)
	cli.BaseURL = acSrv.URL
	w := NewWorker(Config{StagingRoot: stg, QuarantineDir: quarantineDir}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	w.acoustid = cli

	payload := RecordingAcquirePayload{
		RecordingMBID: "11111111-1111-4111-8111-111111111111",
		ArtistName:    "Target Artist",
		Title:         "Right Track",
	}

	// 1. Conflicting high-confidence match rejects and moves file to quarantine.
	badFile := filepath.Join(stg, "bad.m4a")
	_ = os.WriteFile(badFile, []byte("m4a"), 0o644)
	mode.Store(1)
	if err := w.verifyYtdlpAcoustID(context.Background(), badFile, payload, quarantineDir); !errors.Is(err, ErrIdentityConflict) {
		t.Fatalf("expected ErrIdentityConflict on conflicting AcoustID match, got %v", err)
	}
	if _, statErr := os.Stat(badFile); !os.IsNotExist(statErr) {
		t.Fatal("expected conflicting file moved into quarantine")
	}

	// 2. Matching target recording passes.
	cli.ClearCache()
	goodFile := filepath.Join(stg, "good.m4a")
	_ = os.WriteFile(goodFile, []byte("m4a"), 0o644)
	mode.Store(2)
	if err := w.verifyYtdlpAcoustID(context.Background(), goodFile, payload, quarantineDir); err != nil {
		t.Fatalf("expected matching AcoustID to pass, got %v", err)
	}

	// 3. Transient AcoustID error must not block valid track.
	cli.ClearCache()
	mode.Store(3)
	if err := w.verifyYtdlpAcoustID(context.Background(), goodFile, payload, quarantineDir); err != nil {
		t.Fatalf("expected transient AcoustID outage not to block track, got %v", err)
	}
}

type spyCleanupSlskd struct {
	*fakeSlskdClient
	deleted []string
}

func (s *spyCleanupSlskd) DeleteTransfer(_ context.Context, user, id string, remove bool) error {
	if remove {
		s.deleted = append(s.deleted, user+":"+id)
	}
	return nil
}

func TestCleanupSlskdTransfersScopedToQueuedIDs(t *testing.T) {
	cli := &spyCleanupSlskd{fakeSlskdClient: &fakeSlskdClient{}}
	cleanupSlskdTransfers(context.Background(), cli, "peer1", []string{"tx-1", "", "tx-2"})
	if len(cli.deleted) != 2 || cli.deleted[0] != "peer1:tx-1" || cli.deleted[1] != "peer1:tx-2" {
		t.Fatalf("unexpected deleted transfers: %+v", cli.deleted)
	}
}

type denyBudget struct{}

func (denyBudget) Wait(context.Context, string) error {
	return nil
}

func (denyBudget) ReserveSlot(context.Context, string, time.Duration) (bool, time.Time, error) {
	return false, time.Now().Add(time.Minute), nil
}

func (denyBudget) RecordResponse(context.Context, string, int, string, time.Duration) {}

func TestAcoustIDClientReuseAndBudget(t *testing.T) {
	w := &Worker{
		cfg: Config{AcoustIDAPIKey: "test-key"},
		st:  openWorkerStubStore(t, &workerStubState{}),
	}
	c1 := w.acoustIDClient(context.Background())
	c2 := w.acoustIDClient(context.Background())
	if c1 == nil || c1 != c2 {
		t.Fatalf("expected reused AcoustIDClient instance, got c1=%p c2=%p", c1, c2)
	}
	if c1.Budget == nil {
		t.Fatal("expected ProviderBudget attached to AcoustIDClient")
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c1.BaseURL = srv.URL
	c1.HTTPClient = srv.Client()
	c1.Budget = denyBudget{}
	c1.Spacing = time.Millisecond
	if _, err := c1.LookupFingerprint(context.Background(), 120, "AQADtest"); err == nil {
		t.Fatal("expected budget denial error from LookupFingerprint")
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits when budget denied, got %d", hits.Load())
	}
}

func TestFetchCoverArtShortCircuitsOn5xx(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	w := &Worker{
		cfg: Config{CoverArtBaseURL: srv.URL},
	}
	rel := domain.Release{
		MBID:             "11111111-1111-4111-8111-111111111111",
		ReleaseGroupMBID: "22222222-2222-4222-8222-222222222222",
	}
	if _, _, err := w.fetchCoverArt(context.Background(), rel); err == nil {
		t.Fatal("expected error from 502 cover art response")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected fetchCoverArt to break after first 5xx (1 hit), got %d hits", hits.Load())
	}
}

func TestRecordCandidateFailureSinglePeerPenalty(t *testing.T) {
	var failureStepCalls int
	var quarIncArg int64
	state := &workerStubState{
		onQuery: func(query string, args []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "slskd_peer_reputation") {
				failureStepCalls++
				if len(args) >= 3 {
					if v, ok := args[2].Value.(int64); ok {
						quarIncArg = v
					}
				}
				return []string{"failure_streak"}, [][]driver.Value{{int64(1)}}, nil
			}
			return []string{"id"}, nil, nil
		},
	}
	w := &Worker{st: openWorkerStubStore(t, state)}
	w.recordCandidateFailure(context.Background(), 42, "badpeer", "rel-mbid", errors.New("bad audio"), true)
	if failureStepCalls != 1 {
		t.Fatalf("RecordPeerFailureStep calls = %d, want 1", failureStepCalls)
	}
	if quarIncArg != 1 {
		t.Fatalf("quarInc = %d, want 1", quarIncArg)
	}
}

type mbPausedRecordingClient struct {
	errMBClient
}

func (mbPausedRecordingClient) GetRecording(context.Context, string) (domain.TrackManifest, error) {
	return domain.TrackManifest{}, mb.ErrUpstreamPaused
}

func TestHandleRecordingAcquireMBBreakerDoesNotMarkWantedFailed(t *testing.T) {
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var markedFailed bool
	state := &workerStubState{
		onExec: func(query string, args []driver.NamedValue) (sql.Result, error) {
			if strings.Contains(query, "UPDATE wanted") && len(args) > 0 && args[0].Value == string(domain.WantedStatusFailed) {
				markedFailed = true
			}
			return driver.RowsAffected(1), nil
		},
	}
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	w := NewWorker(
		Config{MusicRoot: musicDir, StagingRoot: stagingDir, MinFreeDiskBytes: -1},
		openWorkerStubStore(t, state),
		nil,
		mbPausedRecordingClient{},
		&fakeSlskdClient{},
		nil,
		tagger.New(guard, nil),
		guard,
		nil,
		nil,
		nil,
	)
	err := w.handleRecordingAcquire(context.Background(), RecordingAcquirePayload{
		WantedID:      42,
		RecordingMBID: "11111111-1111-4111-8111-111111111111",
	})
	if !errors.Is(err, mb.ErrUpstreamPaused) {
		t.Fatalf("expected ErrUpstreamPaused, got %v", err)
	}
	if markedFailed {
		t.Fatal("handleRecordingAcquire must not mark wanted item failed on MB breaker error")
	}
}
