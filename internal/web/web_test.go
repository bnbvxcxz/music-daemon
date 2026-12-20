package web

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func TestWebQueueArtistsReviewAndPathGuardDuplicates(t *testing.T) {
	root := t.TempDir()
	musicRoot := filepath.Join(root, "music")
	vgOstRoot := filepath.Join(root, "vg-ost")
	if err := os.MkdirAll(musicRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vgOstRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	writableDup := filepath.Join(musicRoot, "dup.mp3")
	writableDup2 := filepath.Join(musicRoot, "dup2.mp3")
	writableDup3 := filepath.Join(musicRoot, "dup3.mp3")
	for _, p := range []string{writableDup, writableDup2, writableDup3} {
		if err := os.WriteFile(p, []byte("mp3"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	readOnlyTrack := filepath.Join(vgOstRoot, "ost.flac")
	if err := os.WriteFile(readOnlyTrack, []byte("flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkInMusic := filepath.Join(musicRoot, "sneaky-link.flac")
	if err := os.Symlink(readOnlyTrack, symlinkInMusic); err != nil {
		t.Fatal(err)
	}

	guard := tagger.NewPathGuard([]string{musicRoot}, []string{vgOstRoot})
	fb := &fakeWebBackend{
		wanted: []WantedRow{
			{
				ID:            1,
				Kind:          domain.WantedKindRelease,
				ReleaseMBID:   "11111111-1111-4111-8111-111111111111",
				ArtistName:    "Test Artist",
				Title:         "Test Album",
				Status:        domain.WantedStatusFailed,
				SlskdUsername: "badpeer",
				LastError:     "transfer stalled",
			},
			{
				ID:            2,
				Kind:          domain.WantedKindRecording,
				RecordingMBID: "22222222-2222-4222-8222-222222222222",
				ArtistName:    "Loosie Artist",
				Title:         "Loosie Song",
				Status:        domain.WantedStatusPending,
			},
		},
		artists: []ArtistRow{
			{MBID: "33333333-3333-4333-8333-333333333333", Name: "Tracked Artist", Monitored: true, Rule: DefaultMonitoringRule()},
		},
		dups: []scanner.DuplicateGroup{
			{
				Key:      "rec:ost",
				Keep:     scanner.ScannedTrack{Path: readOnlyTrack, TrackTitle: "Boss Theme", ReadOnly: true},
				KeepTier: judge.TierFLACStandard,
				Duplicates: []scanner.DuplicateCopy{
					{Track: scanner.ScannedTrack{Path: writableDup, TrackTitle: "Boss Theme"}, Tier: judge.TierMP3128, Removable: true},
					{Track: scanner.ScannedTrack{Path: writableDup2, TrackTitle: "Boss Theme"}, Tier: judge.TierMP3128, Removable: true},
					{Track: scanner.ScannedTrack{Path: writableDup3, TrackTitle: "Boss Theme"}, Tier: judge.TierMP3128, Removable: true},
				},
			},
		},
		guard: guard,
	}

	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. GET / checks the Home dashboard, and GET /activity checks scoped HTMX polling and Queue Active badge.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	homeBody := rec.Body.String()
	for _, want := range []string{"Home", "Recently Added", "Active Queue", `id="global-search"`, `class="status-footer"`} {
		if !strings.Contains(homeBody, want) {
			t.Fatalf("missing %q in GET /", want)
		}
	}

	actRec := httptest.NewRecorder()
	h.ServeHTTP(actRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/activity", nil))
	if actRec.Code != http.StatusOK {
		t.Fatalf("GET /activity status = %d", actRec.Code)
	}
	body := actRec.Body.String()
	for _, want := range []string{`id="queue-rows"`, `every 3s [document.visibilityState === 'visible']`, "Queue Active", `id="global-search"`, `class="status-footer"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in GET /activity", want)
		}
	}

	// 2. All main pages render 200 OK.
	for _, path := range []string{
		"/search?q=synth",
		"/artists/calendar",
		"/artists?view=grid",
		"/artists/mbz/33333333-3333-4333-8333-333333333333",
		"/releases/mbz/11111111-1111-4111-8111-111111111111",
		"/duplicates",
		"/review",
		"/settings",
		"/healthz",
	} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		if r.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d (%s)", path, r.Code, r.Body.String())
		}
	}

	// 3. POST /queue/pause & /queue/resume.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/pause", nil))
	if !fb.paused {
		t.Fatalf("expected queue paused")
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/resume", nil))
	if fb.paused {
		t.Fatalf("expected queue resumed")
	}

	// 4. POST /duplicates/delete and /duplicates/bulk-delete.
	form := url.Values{"path": {writableDup}}
	delReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/duplicates/delete", strings.NewReader(form.Encode()))
	delReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	delRec := httptest.NewRecorder()
	h.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on writable delete, got %d", delRec.Code)
	}

	bulkForm := url.Values{"paths": {writableDup2, writableDup3}}
	bulkReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/duplicates/bulk-delete", strings.NewReader(bulkForm.Encode()))
	bulkReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	bulkRec := httptest.NewRecorder()
	h.ServeHTTP(bulkRec, bulkReq)
	if bulkRec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect on bulk delete, got %d", bulkRec.Code)
	}

	// 5. Protected /vg-ost and symlink MUST return 403 Forbidden.
	for _, protected := range []string{readOnlyTrack, symlinkInMusic} {
		bf := url.Values{"paths": {protected}}
		breq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/duplicates/bulk-delete", strings.NewReader(bf.Encode()))
		breq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		brr := httptest.NewRecorder()
		h.ServeHTTP(brr, breq)
		if brr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for bulk %s, got %d", protected, brr.Code)
		}
		if _, err := os.Stat(readOnlyTrack); err != nil {
			t.Fatalf("protected /vg-ost file must remain untouched: %v", err)
		}
	}

	// 6. Backup export & JSON restore round-trip.
	bRec := httptest.NewRecorder()
	h.ServeHTTP(bRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings/backup", nil))
	if bRec.Code != http.StatusOK {
		t.Fatalf("GET /settings/backup status = %d", bRec.Code)
	}
	rReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/restore", bytes.NewReader(bRec.Body.Bytes()))
	rReq.Header.Set("Content-Type", "application/json")
	rRec := httptest.NewRecorder()
	h.ServeHTTP(rRec, rReq)
	if rRec.Code != http.StatusOK {
		t.Fatalf("POST /settings/restore status = %d (%s)", rRec.Code, rRec.Body.String())
	}
}

func TestStoreBackendNonBlockingLatencyUnderSlowUpstream(t *testing.T) {
	b := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	slow := &slowCatalogFetcher{delay: 1500 * time.Millisecond}
	b.SetCatalogFetcher(slow)

	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Even with a 1.5s slow upstream, GET /search and GET /artists/mbz/{mbid} must render in <50ms.
	for _, path := range []string{
		"/search?q=slow+artist",
		"/artists/mbz/11111111-1111-4111-8111-111111111111",
	} {
		start := time.Now()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		elapsed := time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d", path, rec.Code)
		}
		if elapsed > 50*time.Millisecond {
			t.Fatalf("GET %s took %v (> 50ms non-blocking budget)", path, elapsed)
		}
	}
}

func TestMonitoringRulesAndQualityLadder(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	album := domain.ReleaseGroup{Title: "LP", PrimaryType: "Album", FirstReleaseDate: "2025-01-01"}
	future := domain.ReleaseGroup{Title: "Next", PrimaryType: "Album", FirstReleaseDate: "2027-01-01"}
	live := domain.ReleaseGroup{Title: "Live", PrimaryType: "Album", SecondaryTypes: []string{"Live"}, FirstReleaseDate: "2025-05-01"}

	if ShouldMonitorReleaseGroup(MonitoringRule{Scope: "none"}, album, now) {
		t.Fatal("scope=none must not monitor")
	}
	if ShouldMonitorReleaseGroup(MonitoringRule{Scope: "future"}, album, now) || !ShouldMonitorReleaseGroup(MonitoringRule{Scope: "future"}, future, now) {
		t.Fatal("scope=future mismatch")
	}
	if ShouldMonitorReleaseGroup(MonitoringRule{Scope: "albums"}, live, now) || !ShouldMonitorReleaseGroup(MonitoringRule{Scope: "albums"}, album, now) {
		t.Fatal("scope=albums mismatch")
	}

	prof := QualityProfileForRule(MonitoringRule{QualityProfile: "320_or_better", CutoffTier: string(judge.TierMP3320)})
	if !MeetsQualityCutoff(judge.TierFLACStandard, prof) || !MeetsQualityCutoff(judge.TierMP3320, prof) {
		t.Fatal("FLAC and MP3-320 must satisfy 320_or_better cutoff")
	}
	if MeetsQualityCutoff(judge.TierMP3128, prof) {
		t.Fatal("MP3-128 must not satisfy 320_or_better cutoff")
	}
}

type slowCatalogFetcher struct {
	delay time.Duration
}

func (s *slowCatalogFetcher) SearchCatalog(ctx context.Context, q string) (mb.CatalogSearchResult, error) {
	select {
	case <-time.After(s.delay):
		return mb.CatalogSearchResult{Query: q}, nil
	case <-ctx.Done():
		return mb.CatalogSearchResult{}, ctx.Err()
	}
}

func (s *slowCatalogFetcher) GetArtistProfile(ctx context.Context, mbid string) (mb.ArtistProfile, error) {
	select {
	case <-time.After(s.delay):
		return mb.ArtistProfile{MBID: mbid, Name: "Slow Artist"}, nil
	case <-ctx.Done():
		return mb.ArtistProfile{}, ctx.Err()
	}
}

func (s *slowCatalogFetcher) GetRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (s *slowCatalogFetcher) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	return nil, nil
}

func (s *slowCatalogFetcher) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (s *slowCatalogFetcher) SearchReleases(context.Context, string, int) ([]domain.Release, error) {
	return nil, nil
}

func (s *slowCatalogFetcher) SearchRecordings(context.Context, string, int) ([]mb.RecordingSearchHit, error) {
	return nil, nil
}

func (s *slowCatalogFetcher) SearchArtistsByTag(context.Context, string, int, int) (domain.TagArtistSearchResult, error) {
	return domain.TagArtistSearchResult{}, nil
}

type fakeWebBackend struct {
	nopExtendedServices
	wanted  []WantedRow
	artists []ArtistRow
	dups    []scanner.DuplicateGroup
	paused  bool
	guard   *tagger.PathGuard
	auth    AuthRecord
	dlCfg   DownloaderConfig
}

type roWebBackend struct{ *fakeWebBackend }

func (roWebBackend) RootsWritableStatus(context.Context) (bool, string) {
	return false, "no writable roots"
}

func (f *fakeWebBackend) ListWanted(_ context.Context, statusFilter string) ([]WantedRow, error) {
	if statusFilter == "" {
		return f.wanted, nil
	}
	var out []WantedRow
	for _, w := range f.wanted {
		if string(w.Status) == statusFilter {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeWebBackend) AddWanted(context.Context, domain.WantedKind, string, string, string) (int64, error) {
	return 3, nil
}

func (f *fakeWebBackend) AddReleaseWanted(context.Context, string, string, string, string) (int64, error) {
	return 3, nil
}
func (f *fakeWebBackend) OverrideReleaseMBID(context.Context, int64, string) error { return nil }
func (f *fakeWebBackend) BlacklistPeerAndRetry(context.Context, int64) error       { return nil }
func (f *fakeWebBackend) GrabViaYtdlp(context.Context, int64) error                { return nil }
func (f *fakeWebBackend) IsQueuePaused(context.Context) (bool, error)              { return f.paused, nil }

func (f *fakeWebBackend) SetQueuePaused(_ context.Context, paused bool) error {
	f.paused = paused
	return nil
}

func (f *fakeWebBackend) FooterStatus(context.Context) FooterStatus {
	return FooterStatus{QueuePaused: f.paused, PendingJobs: len(f.wanted)}
}
func (f *fakeWebBackend) ListArtists(context.Context) ([]ArtistRow, error) { return f.artists, nil }
func (f *fakeWebBackend) AddArtist(context.Context, string, string) error  { return nil }
func (f *fakeWebBackend) AddArtistWithRule(context.Context, string, string, MonitoringRule) error {
	return nil
}

func (f *fakeWebBackend) ImportArtistList(_ context.Context, entries []ArtistListEntry, _ MonitoringRule) (ArtistListImportResult, error) {
	return ArtistListImportResult{Added: len(entries)}, nil
}

func (f *fakeWebBackend) ToggleArtist(context.Context, string) error { return nil }

func (f *fakeWebBackend) UpdateArtistRule(context.Context, string, MonitoringRule) error { return nil }

func (f *fakeWebBackend) BulkUpdateArtistRules(context.Context, []string, MonitoringRule) error {
	return nil
}
func (f *fakeWebBackend) TriggerArtistCheck(context.Context, string) error { return nil }
func (f *fakeWebBackend) GetArtistDetail(_ context.Context, mbid string) (ArtistDetailView, error) {
	return ArtistDetailView{
		Artist:       ArtistRow{MBID: mbid, Name: "Tracked Artist", Monitored: true, Rule: DefaultMonitoringRule()},
		Profile:      mb.ArtistProfile{MBID: mbid, Name: "Tracked Artist"},
		Status:       "ready",
		ShowRemoteMB: true,
	}, nil
}

func (f *fakeWebBackend) GetLocalArtistDetail(_ context.Context, name string, showRemote bool) (ArtistDetailView, error) {
	return ArtistDetailView{
		Artist:       ArtistRow{Name: name},
		Status:       "local",
		IsLocalOnly:  true,
		ShowRemoteMB: showRemote,
	}, nil
}

func (f *fakeWebBackend) ResolveArtistCover(context.Context, string, string) (string, []byte, string) {
	return "", nil, ""
}

func (f *fakeWebBackend) SaveArtistCover(context.Context, string, string, []byte, string) error {
	return nil
}
func (f *fakeWebBackend) RefreshArtistDetail(context.Context, string) error { return nil }
func (f *fakeWebBackend) GetReleaseCalendar(context.Context) ([]ReleaseCalendarItem, error) {
	return nil, nil
}

func (f *fakeWebBackend) GetSearch(_ context.Context, q string) (SearchView, error) {
	return SearchView{Query: q, Status: "ready"}, nil
}
func (f *fakeWebBackend) RefreshSearch(context.Context, string) error { return nil }
func (f *fakeWebBackend) GetLocalAlbumDetail(_ context.Context, id int64) (ReleaseDetailView, error) {
	return ReleaseDetailView{
		Release:      domain.Release{Title: "Local Album", ArtistCredit: "Local Artist"},
		LocalAlbum:   true,
		FirstTrackID: id,
		CoverURL:     fmt.Sprintf("/covers/track/%d", id),
	}, nil
}
func (f *fakeWebBackend) RefreshReleaseDetail(context.Context, string) error { return nil }
func (f *fakeWebBackend) ResolveTrackCover(context.Context, int64) (string, []byte, string) {
	return "", nil, ""
}

func (f *fakeWebBackend) GetReleaseDetail(_ context.Context, mbid string) (ReleaseDetailView, error) {
	return ReleaseDetailView{Release: domain.Release{MBID: mbid, Title: "Test Album"}}, nil
}

func (f *fakeWebBackend) GetReleaseGroupDetail(_ context.Context, rgMBID, selectedReleaseMBID string) (ReleaseDetailView, error) {
	relMBID := domain.FirstNonEmpty(selectedReleaseMBID, "11111111-1111-4111-8111-111111111111")
	return ReleaseDetailView{
		Release:            domain.Release{MBID: relMBID, ReleaseGroupMBID: rgMBID, Title: "Test Album"},
		ReleaseGroupMBID:   rgMBID,
		IsReleaseGroupView: true,
	}, nil
}

func (f *fakeWebBackend) UpdateAlbumTags(context.Context, string, AlbumTagUpdate) error { return nil }

func (f *fakeWebBackend) UpdateAlbumCover(context.Context, string, []byte, string, bool) error {
	return nil
}

func (f *fakeWebBackend) UpdateLocalAlbumTags(context.Context, int64, AlbumTagUpdate) error {
	return nil
}

func (f *fakeWebBackend) UpdateLocalAlbumCover(context.Context, int64, []byte, string, bool) error {
	return nil
}

func (f *fakeWebBackend) MatchAlbum(context.Context, string, string) error { return nil }

func (f *fakeWebBackend) UpdateTrackTags(context.Context, int64, TrackTagUpdate) error { return nil }

func (f *fakeWebBackend) UpdateTrackCover(context.Context, int64, []byte, string) error { return nil }

func (f *fakeWebBackend) MatchTrack(context.Context, int64, string, string, string) error { return nil }

func (f *fakeWebBackend) SearchMatchCandidates(context.Context, string, string) ([]domain.Release, []mb.RecordingSearchHit, error) {
	return nil, nil, nil
}

func (f *fakeWebBackend) ListDuplicates(context.Context) ([]scanner.DuplicateGroup, error) {
	return f.dups, nil
}

func (f *fakeWebBackend) RescanDuplicates(context.Context) ([]scanner.DuplicateGroup, error) {
	return f.dups, nil
}

func (f *fakeWebBackend) DeleteDuplicate(_ context.Context, target string) error {
	resolved, err := f.guard.AssertWritablePath(target)
	if err != nil {
		return err
	}
	return os.Remove(resolved)
}

func (f *fakeWebBackend) DeleteDuplicatesBulk(_ context.Context, paths []string) (int, error) {
	resolved := make([]string, 0, len(paths))
	for _, p := range paths {
		r, err := f.guard.AssertWritablePath(p)
		if err != nil {
			return 0, err
		}
		resolved = append(resolved, r)
	}
	for _, r := range resolved {
		if err := os.Remove(r); err != nil {
			return 0, err
		}
	}
	return len(resolved), nil
}

func (f *fakeWebBackend) GetSettings(context.Context) (SettingsView, error) {
	return SettingsView{
		CoverArt:      coverart.DefaultConfig(),
		PathRules:     tagger.DefaultPathRulesConfig(),
		DefaultRule:   DefaultMonitoringRule(),
		Downloaders:   NormalizeDownloaderConfig(f.dlCfg),
		UpgradePolicy: DefaultUpgradePolicy(),
	}, nil
}

func (f *fakeWebBackend) SavePathRules(context.Context, tagger.PathRulesConfig, MonitoringRule) error {
	return nil
}

func (f *fakeWebBackend) PreviewOrganize(context.Context) (tagger.OrganizePlan, error) {
	return tagger.OrganizePlan{}, nil
}
func (f *fakeWebBackend) ExecuteOrganize(context.Context) (int, error) { return 0, nil }
func (f *fakeWebBackend) ExportBackup(context.Context) (BackupSnapshot, error) {
	return BackupSnapshot{Version: 1, Artists: f.artists, Wanted: f.wanted}, nil
}

func (f *fakeWebBackend) ImportBackup(_ context.Context, snap BackupSnapshot) error {
	var raw []byte
	raw, _ = json.Marshal(snap)
	if len(raw) == 0 {
		return os.ErrInvalid
	}
	return nil
}

func (f *fakeWebBackend) RecordUIActivity(time.Time) {}
func (f *fakeWebBackend) GetStats(_ context.Context, smartView string) (StatsView, error) {
	return StatsView{
		Stats: worker.LibraryStats{
			Artists:         1,
			ReleaseGroups:   1,
			Releases:        1,
			Tracks:          12,
			TotalBytes:      120 * 1024 * 1024,
			TotalDurationMS: 3600 * 1000,
			ByFormat:        []worker.StatBucket{{Label: "FLAC", Count: 10}, {Label: "MP3", Count: 2}},
		},
		SmartView: smartView,
		Tracks: []TrackRow{
			{ID: 1, Title: "Boss Theme", ArtistCredit: "Composer", QualityLabel: "FLAC", Owned: true},
		},
	}, nil
}

func (f *fakeWebBackend) ExportPlaylistM3U(context.Context, string) (string, error) {
	return "#EXTM3U\n#EXTINF:180,Composer - Boss Theme\n/music/boss.flac\n", nil
}

func (f *fakeWebBackend) ExportInventoryCSV(context.Context) (string, error) {
	return "id,path,artist,title,quality\n1,/music/boss.flac,Composer,Boss Theme,FLAC\n", nil
}

func (f *fakeWebBackend) ListAudit(context.Context, string) ([]worker.AuditEntry, error) {
	return []worker.AuditEntry{
		{ID: 1, Action: "tag_update", Target: "/music/boss.flac", UndoKind: "tag_rollback", CreatedAt: time.Now().UTC()},
	}, nil
}
func (f *fakeWebBackend) UndoAudit(context.Context, int64) error { return nil }
func (f *fakeWebBackend) GenerateReleaseSeed(_ context.Context, _ string) (worker.TracklistSeed, error) {
	return worker.TracklistSeed{
		AlbumTitle:    "Test Album",
		AlbumArtist:   "Test Artist",
		TracklistText: "1. Intro (03:00)",
		SeedURL:       "https://musicbrainz.org/release/add",
	}, nil
}
func (f *fakeWebBackend) SwitchReleaseEdition(context.Context, string, string) error { return nil }
func (f *fakeWebBackend) SaveExtendedSettings(context.Context, worker.SleepConfig, worker.HygieneConfig, worker.ReleasePreferences) error {
	return nil
}
func (f *fakeWebBackend) ToggleSleepMode(context.Context, bool) error        { return nil }
func (f *fakeWebBackend) TriggerReplayGainPass(context.Context) (int, error) { return 0, nil }

func TestHTTPHTMXSmokeAllRoutesAndPartials(t *testing.T) {
	t.Setenv("MOCK_DOWNLOADERS", "true")
	root := t.TempDir()
	guard := tagger.NewPathGuard([]string{filepath.Join(root, "music")}, []string{filepath.Join(root, "vg-ost")})
	fb := &fakeWebBackend{
		wanted: []WantedRow{
			{ID: 1, Kind: domain.WantedKindRelease, ReleaseMBID: "11111111-1111-4111-8111-111111111111", ArtistName: "A", Title: "B", Status: domain.WantedStatusPending},
		},
		artists: []ArtistRow{
			{MBID: "33333333-3333-4333-8333-333333333333", Name: "Tracked Artist", Monitored: true, Rule: DefaultMonitoringRule()},
		},
		guard: guard,
	}

	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	getRoutes := []string{
		"/",
		"/library",
		"/library?tab=albums&sort=ctime&dir=desc",
		"/library?tab=alb_artists&sort=last_added",
		"/library?tab=tracks&sort=year",
		"/library?tab=genres",
		"/logs",
		"/activity?tab=missing",
		"/activity?tab=cutoff",
		"/queue/rows",
		"/search?q=test",
		"/search/results?q=test",
		"/artists/calendar",
		"/artists",
		"/artists/mbz/33333333-3333-4333-8333-333333333333",
		"/artists/mbz/33333333-3333-4333-8333-333333333333/discography",
		"/releases/mbz/11111111-1111-4111-8111-111111111111",
		"/duplicates",
		"/review",
		"/stats",
		"/stats?view=missing_mbid",
		"/export/playlist.m3u",
		"/export/library.csv",
		"/quarantine",
		"/audit",
		"/settings",
		"/artists/mbz/33333333-3333-4333-8333-333333333333?view=list",
		"/settings/backup",
		"/healthz",
	}
	for _, route := range getRoutes {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+route, nil)
		if err != nil {
			t.Fatalf("GET %s req: %v", route, err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", route, err)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, body = %s", route, resp.StatusCode, buf.String())
		}
		if route == "/" && !strings.Contains(buf.String(), `href="/static/app.css?v=`) {
			t.Fatalf("GET / missing versioned /static/app.css?v= link")
		}
		if strings.Contains(buf.String(), "html/template:") {
			t.Fatalf("GET %s contains template error: %s", route, buf.String())
		}
	}

	// Verify grid default vs list view toggle and contextual settings modal
	reqGrid, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/artists", nil)
	respGrid, err := http.DefaultClient.Do(reqGrid)
	if err != nil {
		t.Fatal(err)
	}
	var gBuf bytes.Buffer
	_, _ = gBuf.ReadFrom(respGrid.Body)
	_ = respGrid.Body.Close()
	if !strings.Contains(gBuf.String(), `class="grid"`) {
		t.Fatalf("expected default view on /artists to be grid")
	}
	DefaultLogBuffer().Clear()
	_, _ = DefaultLogBuffer().Write([]byte("2026/12/11 19:53:16 library scan started\n2026/12/11 19:53:17 ERROR scan failed: test\n"))
	reqLogs, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/logs?level=ERROR", nil)
	respLogs, err := http.DefaultClient.Do(reqLogs)
	if err != nil {
		t.Fatal(err)
	}
	var mBuf bytes.Buffer
	_, _ = mBuf.ReadFrom(respLogs.Body)
	_ = respLogs.Body.Close()
	if respLogs.StatusCode != http.StatusOK || !strings.Contains(mBuf.String(), "scan failed: test") || strings.Contains(mBuf.String(), "library scan started") {
		t.Fatalf("expected filtered ERROR log on /logs, got: %s", mBuf.String())
	}

	postForms := []struct {
		path string
		vals url.Values
	}{
		{"/audit/1/undo", url.Values{}},
		{"/releases/11111111-1111-4111-8111-111111111111/seed", url.Values{}},
		{"/settings/sleep", url.Values{"manual_sleep": {"1"}}},
		{"/settings/test-connection", url.Values{}},
		{"/releases/11111111-1111-4111-8111-111111111111/lyrics", url.Values{}},
		{"/stats/queue-upgrades", url.Values{}},
		{"/settings/extended", url.Values{
			"sleep_enabled":       {"1"},
			"sleep_start":         {"22:00"},
			"sleep_end":           {"06:00"},
			"idle_grace_minutes":  {"15"},
			"preferred_countries": {"JP, US"},
			"preferred_media":     {"CD, Digital Media"},
		}},
	}
	for _, pf := range postForms {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+pf.path, strings.NewReader(pf.vals.Encode()))
		if err != nil {
			t.Fatalf("POST %s req: %v", pf.path, err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", pf.path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 400 {
			t.Fatalf("POST %s status = %d", pf.path, resp.StatusCode)
		}
	}
}

func (f *fakeWebBackend) DeleteRelease(context.Context, string) (int, error)  { return 0, nil }
func (f *fakeWebBackend) BackfillReleaseLyrics(context.Context, string) error { return nil }
func (f *fakeWebBackend) QueueQualityUpgrades(context.Context) (int, error)   { return 0, nil }
func (f *fakeWebBackend) ListQuarantine(context.Context) ([]QuarantineItem, error) {
	return []QuarantineItem{{Name: "bad.mp3", Path: "/staging/quarantine/bad.mp3", SizeBytes: 128}}, nil
}
func (f *fakeWebBackend) PurgeQuarantine(context.Context, string) error { return nil }
func (f *fakeWebBackend) RetryQuarantine(context.Context, string) error { return nil }

func (f *fakeWebBackend) GetLibrary(_ context.Context, q LibraryQuery) (LibraryView, error) {
	q = app.NormalizeSortQuery(q)
	return LibraryView{
		Query:       q,
		AlbumCount:  1,
		ArtistCount: 1,
		TrackCount:  1,
		GenreCount:  1,
		Albums:      []LibraryAlbumRow{{AlbumArtist: "Artist", Title: "Album", Year: 2024, TrackCount: 1}},
		Artists:     []LibraryArtistRow{{Name: "Artist", AlbumCount: 1, TrackCount: 1}},
		Tracks:      []LibraryTrackRow{{TrackRow: TrackRow{ID: 1, Title: "Song", ArtistCredit: "Artist", QualityLabel: "FLAC"}, AlbumArtist: "Artist", AlbumTitle: "Album", Year: 2024, LastAdded: "2026-12-11 00:00", CTime: "2026-12-11 00:00"}},
		Genres:      []LibraryGenreRow{{Name: "Electronic", AlbumCount: 1, TrackCount: 1}},
	}, nil
}
func (f *fakeWebBackend) TriggerLibraryScan(context.Context) error { return nil }
func (f *fakeWebBackend) GetActivity(_ context.Context, tab, filter string) (ActivityView, error) {
	if tab == "" {
		tab = "queue"
	}
	q := strings.ToLower(strings.TrimSpace(filter))
	var items []WantedRow
	for _, it := range f.wanted {
		if tab == "queue" && it.Status == domain.WantedStatusImported {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(it.ArtistName+" "+it.Title+" "+it.LastError), q) {
			continue
		}
		items = append(items, it)
	}
	return ActivityView{
		Tab:          tab,
		Filter:       filter,
		Paused:       f.paused,
		QueueCount:   len(items),
		HistoryCount: 1,
		MissingCount: 1,
		CutoffCount:  1,
		Items:        items,
		Missing:      []MissingItemRow{{ReleaseGroupMBID: "11111111-1111-4111-8111-111111111111", ArtistName: "A", Title: "Missing Album", Reason: "Monitored release group not in library"}},
		CutoffUnmet:  []LibraryTrackRow{{TrackRow: TrackRow{Title: "Low Bitrate", ArtistCredit: "A", QualityLabel: "MP3_128"}, AlbumTitle: "B"}},
	}, nil
}

func (f *fakeWebBackend) GetDuplicatesView(context.Context) (DuplicatesView, error) {
	return DuplicatesView{Groups: f.dups}, nil
}

func (f *fakeWebBackend) TriggerDuplicatesRescan(context.Context) error { return nil }

func (f *fakeWebBackend) SaveDownloaderConfig(_ context.Context, cfg DownloaderConfig) error {
	f.dlCfg = NormalizeDownloaderConfig(cfg)
	return nil
}

func (f *fakeWebBackend) SaveUpgradePolicy(context.Context, UpgradePolicy) error { return nil }

func (f *fakeWebBackend) GetHome(ctx context.Context) (HomeView, error) {
	return HomeView{Footer: f.FooterStatus(ctx)}, nil
}
func (f *fakeWebBackend) SaveDirectoryConfig(context.Context, DirectoryConfig) error { return nil }
func (f *fakeWebBackend) IsInitialSetupDone(context.Context) bool                    { return false }
func (f *fakeWebBackend) MarkInitialSetupDone(context.Context) error                 { return nil }

func (f *fakeWebBackend) ResolveCover(context.Context, string) (string, []byte, string) {
	return "", []byte("GIF89a"), ".gif"
}

func TestStoreBackendNilTagBackendAndTrackSort(t *testing.T) {
	root := t.TempDir()
	guard := tagger.NewPathGuard([]string{root}, nil)
	sb := NewStoreBackend(context.Background(), (*store.Store)(nil), nil, nil, guard)

	// UpdateAlbumTags must not panic when tagBackend is nil
	if err := sb.UpdateAlbumTags(context.Background(), "11111111-1111-4111-8111-111111111111", AlbumTagUpdate{Title: "X"}); err != nil {
		t.Fatalf("expected nil error when no paths found, got %v", err)
	}

	// GetReleaseDetail merges & sorts tracks by DiscNumber, TrackNumber
	sb.SetCatalogFetcher(&stubCatalogFetcher{
		rel: domain.Release{
			MBID:  "11111111-1111-4111-8111-111111111111",
			Title: "Test",
			Tracks: []domain.TrackManifest{
				{DiscNumber: 1, Position: 2, Title: "Second"},
				{DiscNumber: 1, Position: 1, Title: "First"},
			},
		},
	})
	det, err := sb.GetReleaseDetail(context.Background(), "11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for det.Syncing && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		det, err = sb.GetReleaseDetail(context.Background(), "11111111-1111-4111-8111-111111111111")
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(det.Tracks) != 2 || det.Tracks[0].TrackNumber != 1 || det.Tracks[1].TrackNumber != 2 {
		t.Fatalf("expected sorted tracks [1, 2], got %+v", det.Tracks)
	}
}

type stubCatalogFetcher struct {
	rel domain.Release
}

func (s *stubCatalogFetcher) SearchCatalog(context.Context, string) (mb.CatalogSearchResult, error) {
	return mb.CatalogSearchResult{}, nil
}

func (s *stubCatalogFetcher) GetArtistProfile(context.Context, string) (mb.ArtistProfile, error) {
	return mb.ArtistProfile{}, nil
}

func (s *stubCatalogFetcher) GetRelease(context.Context, string) (domain.Release, error) {
	return s.rel, nil
}

func (s *stubCatalogFetcher) GetReleaseGroupReleases(context.Context, string) ([]domain.Release, error) {
	return nil, nil
}

func (s *stubCatalogFetcher) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return s.rel, nil
}

func (s *stubCatalogFetcher) SearchReleases(context.Context, string, int) ([]domain.Release, error) {
	return nil, nil
}

func (s *stubCatalogFetcher) SearchRecordings(context.Context, string, int) ([]mb.RecordingSearchHit, error) {
	return nil, nil
}

func (f *fakeWebBackend) LoadAuth(context.Context) (AuthRecord, error) { return f.auth, nil }
func (f *fakeWebBackend) SaveAuth(_ context.Context, rec AuthRecord) error {
	f.auth = rec
	return nil
}

func TestSetupWizardLoginLogoutAndCSRFSafety(t *testing.T) {
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	fb := &fakeWebBackend{guard: guard}
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.EnableAuth(context.Background(), "", ""); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Unauthenticated / redirects to /setup when setup not complete.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("expected redirect to /setup, got %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// 2. /healthz stays accessible before setup.
	hRec := httptest.NewRecorder()
	h.ServeHTTP(hRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil))
	if hRec.Code != http.StatusOK {
		t.Fatalf("/healthz status = %d", hRec.Code)
	}

	// 3. Complete setup via POST /setup.
	form := url.Values{
		"username":         {"admin"},
		"password":         {"supersecret123"},
		"confirm_password": {"supersecret123"},
		"music_root":       {t.TempDir()},
		"staging_root":     {t.TempDir()},
	}
	sReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	sReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sRec := httptest.NewRecorder()
	h.ServeHTTP(sRec, sReq)
	if sRec.Code != http.StatusSeeOther || sRec.Header().Get("Location") != "/" {
		t.Fatalf("POST /setup = %d (%s)", sRec.Code, sRec.Body.String())
	}
	cookies := sRec.Result().Cookies()
	if len(cookies) == 0 || !cookies[0].HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", cookies)
	}

	// 4. Subsequent POST /setup is forbidden (403) even when authenticated.
	sReq2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	sReq2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	sReq2.AddCookie(cookies[0])
	sRec2 := httptest.NewRecorder()
	h.ServeHTTP(sRec2, sReq2)
	if sRec2.Code != http.StatusForbidden {
		t.Fatalf("repeat POST /setup = %d, want 403", sRec2.Code)
	}

	// 5. Authenticated GET / succeeds.
	okReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	okReq.AddCookie(cookies[0])
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("authenticated GET / = %d", okRec.Code)
	}

	// 6. Cross-origin POST rejected with 403.
	csrfReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/pause", nil)
	csrfReq.Host = "localhost:8080"
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfReq.AddCookie(cookies[0])
	csrfRec := httptest.NewRecorder()
	h.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST = %d, want 403", csrfRec.Code)
	}

	// 7. Wrong password rejected with 401; valid login succeeds.
	badLogin := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"wrong"}}.Encode()))
	badLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badLogin)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login = %d, want 401", badRec.Code)
	}

	goodLogin := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"supersecret123"}}.Encode()))
	goodLogin.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	goodRec := httptest.NewRecorder()
	h.ServeHTTP(goodRec, goodLogin)
	if goodRec.Code != http.StatusSeeOther || goodRec.Header().Get("Location") != "/" {
		t.Fatalf("good login = %d", goodRec.Code)
	}
}

func TestReverseProxyAndAuthErgonomics(t *testing.T) {
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	fb := &fakeWebBackend{guard: guard}
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.EnableAuth(context.Background(), "admin", "bootstrap123"); err != nil {
		t.Fatalf("EnableAuth bootstrap: %v", err)
	}
	h := srv.Handler()

	// 1. Unauthenticated HTMX request gets 401 + HX-Redirect: /login.
	hxReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists", nil)
	hxReq.Header.Set("HX-Request", "true")
	hxRec := httptest.NewRecorder()
	h.ServeHTTP(hxRec, hxReq)
	if hxRec.Code != http.StatusUnauthorized || hxRec.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("unauth HTMX = %d, HX-Redirect=%q", hxRec.Code, hxRec.Header().Get("HX-Redirect"))
	}

	// 2. Login behind reverse proxy (X-Forwarded-Proto: https + X-Forwarded-Host) sets Secure cookie and passes CSRF.
	loginBody := url.Values{"username": {"admin"}, "password": {"bootstrap123"}}.Encode()
	loginReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/login", strings.NewReader(loginBody))
	loginReq.RemoteAddr = "127.0.0.1:1234"
	loginReq.Host = "127.0.0.1:8080"
	loginReq.Header.Set("Origin", "https://music.example.com")
	loginReq.Header.Set("X-Forwarded-Host", "music.example.com, internal-proxy")
	loginReq.Header.Set("X-Forwarded-Proto", "https")
	loginReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusSeeOther || loginRec.Header().Get("Location") != "/" {
		t.Fatalf("proxied login = %d (%s)", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 || !cookies[0].Secure || !cookies[0].HttpOnly {
		t.Fatalf("expected Secure+HttpOnly cookie behind https proxy, got %+v", cookies)
	}

	// 3. Authenticated POST behind reverse proxy with matching X-Forwarded-Host succeeds.
	postReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/pause", nil)
	postReq.RemoteAddr = "127.0.0.1:1234"
	postReq.Host = "127.0.0.1:8080"
	postReq.Header.Set("Origin", "https://music.example.com")
	postReq.Header.Set("X-Forwarded-Host", "music.example.com")
	postReq.AddCookie(cookies[0])
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusSeeOther && postRec.Code != http.StatusOK {
		t.Fatalf("proxied POST /queue/pause = %d, want 303 or 200", postRec.Code)
	}

	// 4. Logout clears session.
	outReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/logout", nil)
	outReq.RemoteAddr = "127.0.0.1:1234"
	outReq.Host = "127.0.0.1:8080"
	outReq.Header.Set("Origin", "https://music.example.com")
	outReq.Header.Set("X-Forwarded-Host", "music.example.com")
	outReq.AddCookie(cookies[0])
	outRec := httptest.NewRecorder()
	h.ServeHTTP(outRec, outReq)
	if outRec.Code != http.StatusSeeOther || outRec.Header().Get("Location") != "/login" {
		t.Fatalf("logout = %d, Location=%q", outRec.Code, outRec.Header().Get("Location"))
	}
}

func TestLibraryTabsSortAndAuthDisabledSetup(t *testing.T) {
	guard := tagger.NewPathGuard([]string{t.TempDir()}, nil)
	fb := &fakeWebBackend{guard: guard}
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatal(err)
	}
	srv.EnableSetupPrompt()
	h := srv.Handler()

	// When AUTH_DISABLED=true (EnableAuth not called) and setupPrompt enabled, GET / redirects to /setup.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup" {
		t.Fatalf("expected redirect to /setup when auth disabled & setup incomplete, got %d (%s)", rec.Code, rec.Header().Get("Location"))
	}

	// GET /setup notes AUTH_DISABLED=true and prompts for directories without password inputs.
	sRec := httptest.NewRecorder()
	h.ServeHTTP(sRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/setup", nil))
	if sRec.Code != http.StatusOK {
		t.Fatalf("GET /setup = %d", sRec.Code)
	}
	sBody := sRec.Body.String()
	if !strings.Contains(sBody, "AUTH_DISABLED=true") || !strings.Contains(sBody, `name="music_root"`) {
		t.Fatalf("expected AUTH_DISABLED=true notice and music_root input in /setup")
	}
	if strings.Contains(sBody, `name="password"`) {
		t.Fatalf("did not expect password input when AUTH_DISABLED=true")
	}

	// StoreBackend sorting test for ctime, last_added, alb_artist, album, title, year.
	albums := []LibraryAlbumRow{
		{Title: "Zeta", AlbumArtist: "Beta", Year: 2020, LastAdded: "2026-01-01", CTime: "2025-01-01"},
		{Title: "Alpha", AlbumArtist: "Gamma", Year: 2024, LastAdded: "2026-02-01", CTime: "2024-01-01"},
	}
	app.SortLibraryAlbums(albums, "ctime", "desc")
	if albums[0].Title != "Zeta" {
		t.Fatalf("expected Zeta first on ctime desc, got %s", albums[0].Title)
	}
	app.SortLibraryAlbums(albums, "last_added", "desc")
	if albums[0].Title != "Alpha" {
		t.Fatalf("expected Alpha first on last_added desc, got %s", albums[0].Title)
	}
	app.SortLibraryAlbums(albums, "year", "asc")
	if albums[0].Year != 2020 {
		t.Fatalf("expected 2020 first on year asc, got %d", albums[0].Year)
	}
}

func TestOrderedQualityCapAndUpgradeDefaults(t *testing.T) {
	prof := QualityProfileForRule(MonitoringRule{
		QualityProfile: "lossless_preferred",
		MaxTier:        string(judge.TierFLACStandard),
	})
	if judge.IsTierEligible(judge.TierFLACHiRes, prof) {
		t.Fatal("expected 24-bit flac-hires to be excluded when MaxTier is flac-standard")
	}
	if !judge.IsTierEligible(judge.TierFLACStandard, prof) {
		t.Fatal("expected 16-bit flac-standard to remain eligible")
	}
	pol := DefaultUpgradePolicy()
	if pol.Enabled {
		t.Fatal("expected DefaultUpgradePolicy().Enabled to be false by default")
	}
	if !pol.SkipReadOnly || !pol.RequireReleaseMBID || pol.MaxPerRun <= 0 {
		t.Fatalf("unexpected upgrade policy defaults: %+v", pol)
	}
}

func TestNavidromeTestConnectionsAndScanTrigger(t *testing.T) {
	var pingCalls, scanCalls atomic.Int32
	navSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		if q.Get("u") != "nav" || q.Get("t") == "" || q.Get("s") == "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status": "failed",
					"error":  map[string]any{"code": 10, "message": "Required parameter is missing"},
				},
			})
			return
		}
		switch r.URL.Path {
		case "/rest/ping":
			pingCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{"status": "ok"},
			})
		case "/rest/getScanStatus":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status":     "ok",
					"scanStatus": map[string]any{"scanning": false, "count": 420, "folderCount": 35},
				},
			})
		case "/rest/startScan":
			scanCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"subsonic-response": map[string]any{
					"status":     "ok",
					"scanStatus": map[string]any{"scanning": true, "count": 420, "folderCount": 35},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer navSrv.Close()

	root := t.TempDir()
	guard := tagger.NewPathGuard([]string{root}, nil)
	sb := NewStoreBackend(context.Background(), (*store.Store)(nil), nil, nil, guard)
	sb.SetDownloaderConfig(DownloaderConfig{
		SubsonicURL:  navSrv.URL,
		SubsonicUser: "nav",
		SubsonicPass: "pw123",
	})

	checks := sb.TestConnections(context.Background())
	var found bool
	for _, c := range checks {
		if c.Name == "service:opensubsonic" {
			found = true
			if !c.OK {
				t.Fatalf("expected opensubsonic check OK, got %+v", c)
			}
			if !strings.Contains(c.Detail, "420 tracks / 35 folders") {
				t.Fatalf("expected track/folder summary in detail, got %q", c.Detail)
			}
		}
	}
	if !found || pingCalls.Load() != 1 {
		t.Fatalf("expected authenticated ping call, found=%v pings=%d", found, pingCalls.Load())
	}

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/subsonic/scan", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /settings/subsonic/scan, got %d (%s)", rec.Code, rec.Body.String())
	}
	if scanCalls.Load() != 1 || !strings.Contains(rec.Body.String(), "Navidrome Scan scanning") {
		t.Fatalf("unexpected scan response: calls=%d body=%s", scanCalls.Load(), rec.Body.String())
	}
}

type nopExtendedServices struct{}

func (nopExtendedServices) MergeAlbums(context.Context, []int64, string, string, string) (int, error) {
	return 0, nil
}

func (nopExtendedServices) MergeAlbumsEx(context.Context, []int64, string, string, string, bool) (int, error) {
	return 0, nil
}

func (nopExtendedServices) MergePreview(context.Context, []int64, string) (MergePreview, error) {
	return MergePreview{}, nil
}

func (nopExtendedServices) ProposeAlbumCovers(context.Context, string, int64) []CoverCandidate {
	return nil
}

func (nopExtendedServices) ListLocalDirectoryImages(context.Context, string, int64) []string {
	return nil
}

func (nopExtendedServices) ResolveLocalDirectoryImage(context.Context, string, int64, string) (string, error) {
	return "", nil
}

func (nopExtendedServices) SaveTrackLyrics(context.Context, int64, string, string) error { return nil }

func (nopExtendedServices) ToggleTrackCutoffLock(context.Context, int64) (bool, error) {
	return false, nil
}

func (nopExtendedServices) ToggleTrackIgnoreMBMatching(context.Context, int64) (bool, error) {
	return false, nil
}

func (nopExtendedServices) ToggleLocalAlbumIgnoreMBMatching(context.Context, int64) (bool, error) {
	return false, nil
}

func (nopExtendedServices) BatchAlbumAction(context.Context, []int64, string) (int, error) {
	return 0, nil
}

func (nopExtendedServices) BatchTrackAction(context.Context, []int64, string, BatchTrackPatch) (int, error) {
	return 0, nil
}
func (nopExtendedServices) DeleteTrack(context.Context, int64) error { return nil }
func (nopExtendedServices) ExportMultiM3U(context.Context, []int64, []int64) (string, error) {
	return "", nil
}

func (nopExtendedServices) InspectTrack(context.Context, int64) (FileInspectInfo, error) {
	return FileInspectInfo{}, nil
}

func (nopExtendedServices) GetLibraryHealth(context.Context) (LibraryHealthView, error) {
	return LibraryHealthView{}, nil
}

func (nopExtendedServices) GetLibraryHealthTab(context.Context, string, int, int) (LibraryHealthView, error) {
	return LibraryHealthView{}, nil
}

func (nopExtendedServices) RetryHealthJob(context.Context, int64) error {
	return nil
}

func (nopExtendedServices) DismissHealthJob(context.Context, int64) error {
	return nil
}

func (nopExtendedServices) ClearHealthJobs(context.Context) (int64, error) {
	return 0, nil
}

func (nopExtendedServices) MatchLocalAlbum(context.Context, int64, string) error {
	return nil
}

func (nopExtendedServices) UnmatchAlbum(context.Context, string) (int, error) { return 0, nil }
func (nopExtendedServices) SplitTracksToAlbum(context.Context, []int64, string, string) (int, error) {
	return 0, nil
}

func (nopExtendedServices) GrabMissingReleaseTracks(context.Context, string) (int, error) {
	return 0, nil
}

func (nopExtendedServices) ReplaceTrack(context.Context, int64, TrackReplaceInput) (string, error) {
	return "", nil
}

func (nopExtendedServices) ReassignReleaseTracks(context.Context, string, []TrackAssignment) (int, error) {
	return 0, nil
}

func (nopExtendedServices) SearchReplaceCandidates(context.Context, int64) ([]ReplaceCandidate, error) {
	return nil, nil
}

func (nopExtendedServices) SearchAlbumReplaceCandidates(context.Context, string, int64, string) ([]AlbumReplaceCandidate, error) {
	return nil, nil
}

func (nopExtendedServices) ReplaceAlbum(context.Context, string, int64, AlbumReplaceInput) (string, error) {
	return "", nil
}

func (nopExtendedServices) DeleteArtist(context.Context, string) error { return nil }
func (nopExtendedServices) GetLabelDetail(context.Context, string) (LabelView, error) {
	return LabelView{}, nil
}

func (nopExtendedServices) RefreshLabelDetail(context.Context, string) error { return nil }

func (nopExtendedServices) DeleteWanted(context.Context, int64) error { return nil }

func (nopExtendedServices) ClearWanted(context.Context, string) (int, error) { return 0, nil }
func (nopExtendedServices) GrabAllMissing(context.Context) (int, error)      { return 0, nil }

func (nopExtendedServices) RetryFailedWanted(context.Context) (int, error) { return 0, nil }

func (nopExtendedServices) ForceImportQuarantine(context.Context, string, string) error { return nil }

func (nopExtendedServices) ListImportLists(context.Context) ([]ImportListRow, error) { return nil, nil }

func (nopExtendedServices) AddImportList(context.Context, string, string, string) error { return nil }

func (nopExtendedServices) DeleteImportList(context.Context, int64) error { return nil }

func (nopExtendedServices) SyncImportListNow(context.Context, int64) (int, error) { return 0, nil }

func (nopExtendedServices) PingDB(context.Context) error { return nil }

func (nopExtendedServices) RootsWritableStatus(context.Context) (bool, string) { return true, "" }

func (nopExtendedServices) TestConnections(context.Context) []HealthCheckItem { return nil }
func (nopExtendedServices) RefreshSlskdShares(context.Context) error          { return nil }

func (nopExtendedServices) TriggerSubsonicScan(context.Context) (subsonic.ScanStatus, error) {
	return subsonic.ScanStatus{}, nil
}

func (nopExtendedServices) GetSubsonicStatus(context.Context) (subsonic.ScanStatus, error) {
	return subsonic.ScanStatus{}, nil
}

func (nopExtendedServices) PushPlaylistToNavidrome(context.Context, string, []int64, []int64) (int, error) {
	return 0, nil
}
func (nopExtendedServices) SyncSubsonicStarred(context.Context) (int, error) { return 0, nil }

func (nopExtendedServices) ListAuditFiltered(context.Context, string, string) ([]worker.AuditEntry, []string, error) {
	return nil, nil, nil
}

func (nopExtendedServices) ListAuditPage(context.Context, string, string, int, int64) ([]worker.AuditEntry, []string, int, int64, error) {
	return nil, nil, 0, 0, nil
}

func (nopExtendedServices) RevertAuditByActor(context.Context, string) (worker.ActorRevertSummary, error) {
	return worker.ActorRevertSummary{}, nil
}

func (nopExtendedServices) GetCoverArtConfig(context.Context) coverart.Config {
	return coverart.Config{}
}

func (nopExtendedServices) SaveCoverArtConfig(context.Context, coverart.Config) error { return nil }

func (nopExtendedServices) GetLyricsConfig(context.Context) lyrics.Config {
	return lyrics.DefaultConfig()
}

func (nopExtendedServices) SaveLyricsConfig(context.Context, lyrics.Config) error { return nil }

func (nopExtendedServices) ListUsers(context.Context) ([]UserRow, error)             { return nil, nil }
func (nopExtendedServices) CreateUser(context.Context, string, string, string) error { return nil }
func (nopExtendedServices) DeleteUser(context.Context, int64) error                  { return nil }
func (nopExtendedServices) VerifyUserPassword(context.Context, string, string) (string, bool) {
	return "", false
}

func (nopExtendedServices) FetchRemoteCover(context.Context, string) ([]byte, string) { return nil, "" }

func (nopExtendedServices) TrackStreamPath(context.Context, int64) (string, DownloaderConfig, string, error) {
	return "", DownloaderConfig{}, "", nil
}
func (nopExtendedServices) QuarantineStreamPath(string) (string, error) { return "", nil }
func (nopExtendedServices) SetNowPlaying(bool)                          {}
func (nopExtendedServices) TrackSpectrogramPNG(context.Context, int64) ([]byte, error) {
	return nil, nil
}

func (nopExtendedServices) CheckTrackTranscode(context.Context, int64) (TranscodeCheckResult, error) {
	return TranscodeCheckResult{}, nil
}
func (nopExtendedServices) UploadRoot(context.Context) string                       { return "" }
func (nopExtendedServices) SaveUploadSession(context.Context, *UploadSession) error { return nil }
func (nopExtendedServices) LoadUploadSession(context.Context, string) (*UploadSession, error) {
	return nil, nil
}
func (nopExtendedServices) CleanupExpiredUploadSessions(context.Context) int      { return 0 }
func (nopExtendedServices) ListUploadSessions(context.Context) []UploadSession    { return nil }
func (nopExtendedServices) RunUploadExtract(string)                               {}
func (nopExtendedServices) ResolveUploadTrackPath(string, string) string          { return "" }
func (nopExtendedServices) RunUploadImport(string, UploadImportRequest)           {}
func (nopExtendedServices) AcoustIDClient(context.Context) *worker.AcoustIDClient { return nil }

func (nopExtendedServices) FingerprintQuarantine(context.Context, string) ([]worker.AcoustIDMatch, error) {
	return nil, nil
}

func (nopExtendedServices) FingerprintTrack(context.Context, int64) ([]worker.AcoustIDMatch, error) {
	return nil, nil
}

func (nopExtendedServices) FingerprintAlbumTracks(context.Context, []int64) ([]worker.AcoustIDMatch, error) {
	return nil, nil
}

func (nopExtendedServices) IsAdminUser(context.Context, string) bool { return false }

func (nopExtendedServices) GetUserPreferences(context.Context, string) (UserPreferences, error) {
	return UserPreferences{}, nil
}

func (nopExtendedServices) SaveUserPreferences(context.Context, string, UserPreferences) error {
	return nil
}

func TestWebPanicsRoutingAndBackupFixes(t *testing.T) {
	ctx := context.Background()

	// 1. UpdateTrackTags with nil tagBackend returns error instead of panicking.
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	if err := sb.UpdateTrackTags(ctx, 1, TrackTagUpdate{Title: "X"}); err == nil {
		t.Fatal("expected error when tagBackend is nil")
	}

	// 2. MergeUnifiedArtists / enrichLocalArtistHit stores slice idx, not len(byMBID).
	merged := app.MergeUnifiedArtists(&SearchView{
		LocalArtists: []LibraryArtistRow{{Name: "Beta"}, {Name: "Alpha"}},
		Result: mb.CatalogSearchResult{Artists: []mb.ArtistSearchHit{
			{MBID: "11111111-1111-4111-8111-111111111111", Name: "Alpha", Country: "US"},
			{MBID: "11111111-1111-4111-8111-111111111111", Name: "Alpha", Type: "Group"},
		}},
	})
	if len(merged) != 2 || merged[1].Type != "Group" {
		t.Fatalf("unexpected merged artists: %+v", merged)
	}

	// 3. SaveDirectoryConfig triggers onDirectoryChange and omits StagingRoot from scanner roots.
	musicDir := t.TempDir()
	stagingDir := t.TempDir()
	scn := scanner.New(scanner.RootConfig{}, nil)
	guard := tagger.NewPathGuard([]string{musicDir}, nil)
	sb2 := NewStoreBackend(context.Background(), nil, nil, scn, guard)
	var cbDirs DirectoryConfig
	sb2.SetOnDirectoryChange(func(dc DirectoryConfig) { cbDirs = dc })
	if err := sb2.SaveDirectoryConfig(ctx, DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir}); err != nil {
		t.Fatalf("SaveDirectoryConfig: %v", err)
	}
	if cbDirs.MusicRoot != musicDir || cbDirs.StagingRoot != stagingDir {
		t.Fatalf("onDirectoryChange not called with new dirs: %+v", cbDirs)
	}
	if gotRoots := scn.Roots().WritableRoots; len(gotRoots) != 1 || gotRoots[0] != musicDir {
		t.Fatalf("expected scanner WritableRoots=[%s], got %v", musicDir, gotRoots)
	}

	// 4. ImportBackup restores Wanted items.
	fb := &fakeWebBackend{}
	sb3 := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	if err := sb3.ImportBackup(ctx, BackupSnapshot{
		Wanted: []WantedRow{{Kind: domain.WantedKindRelease, ArtistName: "A", Title: "B", Status: domain.WantedStatusPending}},
	}); err == nil {
		t.Fatal("expected AddWanted error when DB is nil (verifying Wanted restoration runs)")
	}

	// 5. /queue/rows?filter=foo filters, /activity uses /activity links & below_cutoff M3U, backup links have hx-boost=false.
	fb.wanted = []WantedRow{
		{ID: 1, Kind: domain.WantedKindRelease, ArtistName: "Alpha", Title: "Active", Status: domain.WantedStatusPending},
		{ID: 2, Kind: domain.WantedKindRelease, ArtistName: "Beta", Title: "Done", Status: domain.WantedStatusImported},
	}
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/queue/rows?filter=Alpha", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Active") || strings.Contains(rec.Body.String(), "Done") {
		t.Fatalf("GET /queue/rows?filter=Alpha unexpected body: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/activity?tab=cutoff", nil))
	body := rec.Body.String()
	if strings.Contains(body, `href="/?tab=`) || strings.Contains(body, `action="/"`) || !strings.Contains(body, `view=below_cutoff`) {
		t.Fatalf("activity page still contains broken /?tab= or needs_upgrade links")
	}

	for _, p := range []string{"/settings?tab=backup", "/stats"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, p, nil))
		if !strings.Contains(rec.Body.String(), `hx-boost="false" href="/settings/backup"`) {
			t.Fatalf("GET %s missing hx-boost=\"false\" on /settings/backup link", p)
		}
	}

	// 6. ShouldMonitorReleaseGroup future date handles year-only current year.
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	if !ShouldMonitorReleaseGroup(MonitoringRule{Scope: "future"}, domain.ReleaseGroup{FirstReleaseDate: "2026"}, now) {
		t.Fatal("expected 2026 year-only date to match future scope in 2026")
	}
}

func TestStatsQueueReleaseDeleteAndTemplateWiring(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	stagingDir := filepath.Join(tmp, "staging")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}

	relMBID := "11111111-1111-1111-1111-111111111111"
	rgMBID := "22222222-2222-2222-2222-222222222222"
	lockedPath := filepath.Join(musicDir, "Locked.mp3")
	upgradePath := filepath.Join(musicDir, "Upgrade.mp3")
	rgOnlyPath := filepath.Join(musicDir, "RGOnly.flac")
	for _, p := range []string{lockedPath, upgradePath, rgOnlyPath} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	trackCols := []string{"id", "path", "release_mbid", "recording_mbid", "artist_credit", "album_title", "track_title", "disc_number", "track_number", "duration_ms", "read_only", "ignore_cutoff", "starred", "lyric_status", "lyric_checked_at", "search_norm", "created_at", "format", "bitrate_kbps", "bit_depth", "sample_rate", "size_bytes", "genres", "release_group_mbid", "release_track_mbid", "album_artist", "year", "ctime", "ignore_mb_matching"}
	state := &stubSQLState{
		onQuery: func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			switch {
			case strings.Contains(q, "daemon_state"):
				return []string{"value"}, nil, nil
			case strings.Contains(q, "SELECT") && strings.Contains(q, "COUNT(*)") && strings.Contains(q, "artists"):
				return []string{"artists", "rgs", "rels"}, [][]driver.Value{{int64(1), int64(1), int64(1)}}, nil
			case strings.Contains(q, "release_group_mbid = $1") && strings.Contains(q, "SELECT lt.path"):
				return []string{"path"}, [][]driver.Value{{rgOnlyPath}}, nil
			case strings.Contains(q, "release_mbid = $1") && strings.Contains(q, "SELECT lt.path"):
				return []string{"path"}, nil, nil
			case strings.Contains(q, "SELECT COUNT(*)") && strings.Contains(q, "FROM library_tracks lt"):
				return []string{"count"}, [][]driver.Value{{int64(1)}}, nil
			case strings.Contains(q, "FROM library_tracks lt"):
				now := time.Now().UTC().Add(-48 * time.Hour)
				return trackCols, [][]driver.Value{
					{int64(1), lockedPath, relMBID, "", "Artist L", "Locked Album", "Locked Track", int64(1), int64(1), int64(1000), false, true, false, "", nil, "", now, "mp3", int64(128), int64(0), int64(0), int64(1), "", rgMBID, "", "Artist L", int64(2024), now, false},
					{int64(2), upgradePath, relMBID, "", "Artist U", "Real Album Name", "Track Name", int64(1), int64(1), int64(1000), false, false, false, "", nil, "", now, "mp3", int64(128), int64(0), int64(0), int64(1), "", "", "", "Artist U", int64(2024), now, false},
				}, nil
			default:
				return []string{"ok"}, nil, nil
			}
		},
	}
	st := openStubStore(t, state)
	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	sb := NewStoreBackend(context.Background(), st, nil, nil, guard)
	_ = sb.SaveDirectoryConfig(ctx, DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})

	// 1. GetStats excludes IgnoreCutoff tracks from below_cutoff smart view.
	stats, err := sb.GetStats(ctx, "below_cutoff")
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if len(stats.Tracks) != 1 || stats.Tracks[0].ID != 2 || stats.Tracks[0].AlbumTitle != "Real Album Name" {
		t.Fatalf("expected only unlocked Upgrade track with AlbumTitle, got %+v", stats.Tracks)
	}

	// 2. DeleteRelease falls back to ListPathsByReleaseGroupMBID when ListPathsByReleaseMBID returns empty.
	stRG := openStubStore(t, &stubSQLState{
		onQuery: func(q string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(q, "INSERT INTO audit_log") {
				return []string{"id"}, [][]driver.Value{{int64(1)}}, nil
			}
			if strings.Contains(q, "SELECT release_group_mbid FROM releases") {
				return []string{"release_group_mbid"}, [][]driver.Value{{rgMBID}}, nil
			}
			if strings.Contains(q, "release_mbid = $1") {
				return []string{"path"}, nil, nil
			}
			if strings.Contains(q, "release_group_mbid = $1") {
				return []string{"path"}, [][]driver.Value{{rgOnlyPath}}, nil
			}
			return []string{"ok"}, nil, nil
		},
	})
	sbRG := NewStoreBackend(context.Background(), stRG, nil, nil, guard)
	removed, err := sbRG.DeleteRelease(ctx, relMBID)
	if err != nil || removed != 1 {
		t.Fatalf("DeleteRelease RG fallback: removed=%d err=%v", removed, err)
	}
	if _, sErr := os.Stat(rgOnlyPath); !os.IsNotExist(sErr) {
		t.Fatalf("expected RG fallback file removed")
	}

	// 3. Template wiring & ReadOnlyMode search propagation.
	fb := roWebBackend{&fakeWebBackend{
		artists: []ArtistRow{{MBID: "11111111-1111-1111-1111-111111111111", Name: "Alpha", TrackCount: 1}},
	}}
	roGuard := tagger.NewPathGuard(nil, nil) // missing writable roots -> RootsReadOnlyMode = true
	srv, err := NewServer(fb, roGuard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/search?q=alpha&type=artist", []string{`id="search-results"`}},
		{"/library?view=folders&folder=Artist%2FAlbum", []string{`name="group_rg_submitted"`}},
		{"/artists/mbz/11111111-1111-1111-1111-111111111111", []string{`name="monitoring_submitted"`}},
		{"/artists", []string{`footer-upload-pill`, `src="/static/core.js?v=`, `src="/static/upload.js?v=`}},
		{"/artists/calendar", []string{`md_artists_prefs`}},
		{"/import", []string{`function initImportPage()`, `document.readyState === "loading"`, `window.refreshUploadSessionsTable = refreshUploadSessionsTable;`, `id="upload-sessions-container"`}},
		{"/settings", []string{`var fsTargetInputId`, `var ALL_TIERS`}},
		{"/review", []string{`__mdReviewIdentifyWired`}},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d", tc.path, rec.Code)
		}
		body := rec.Body.String()
		for _, w := range tc.want {
			if !strings.Contains(body, w) {
				t.Fatalf("GET %s missing %q", tc.path, w)
			}
		}
	}
	recSearch := httptest.NewRecorder()
	h.ServeHTTP(recSearch, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search", nil))
	if !strings.Contains(recSearch.Body.String(), "Setup Required") {
		t.Fatalf("expected setup banner on GET /search in read-only mode")
	}
	recImport := httptest.NewRecorder()
	h.ServeHTTP(recImport, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/import", nil))
	if strings.Contains(recImport.Body.String(), "cancelUpload") {
		t.Fatalf("GET /import unexpectedly contains undefined cancelUpload reference")
	}
	if !strings.Contains(recImport.Body.String(), "window.__mdUploadState") {
		t.Fatalf("GET /import missing cross-page upload persistence")
	}
	recJS := httptest.NewRecorder()
	h.ServeHTTP(recJS, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/upload.js", nil))
	for _, jsWant := range []string{"s.received_bytes", "beforeunload", "upload-float-popup"} {
		if !strings.Contains(recJS.Body.String(), jsWant) {
			t.Fatalf("GET /static/upload.js missing %q", jsWant)
		}
	}
	recPlayerJS := httptest.NewRecorder()
	h.ServeHTTP(recPlayerJS, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/player.js", nil))
	if !strings.Contains(recPlayerJS.Body.String(), ".play-preview-btn[data-src]") {
		t.Fatalf("GET /static/player.js missing play-preview-btn")
	}
	recSettingsDL := httptest.NewRecorder()
	h.ServeHTTP(recSettingsDL, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	if !strings.Contains(recSettingsDL.Body.String(), `id="dl-priority-list"`) ||
		!strings.Contains(recSettingsDL.Body.String(), `id="cov-priority-list"`) ||
		!strings.Contains(recSettingsDL.Body.String(), `slskd API Key (optional)`) {
		t.Fatalf("GET /settings?tab=downloaders missing balanced downloader/cover list layout or optional slskd API key label")
	}
}

func TestSearchPartialUnsetHistoryEltArtistLinksAndOverflowMenu(t *testing.T) {
	alphaMBID := "11111111-1111-1111-1111-111111111111"
	cachedMBID := "22222222-2222-2222-2222-222222222222"
	searchBe := &lookupSearchTestBackend{
		fakeWebBackend: &fakeWebBackend{
			artists: []ArtistRow{{MBID: alphaMBID, Name: "Alpha", TrackCount: 1}},
		},
		cachedArtists: map[string]string{"Cached Band": cachedMBID},
	}
	srv, err := NewServer(searchBe, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. layout.html preserves audio across back/forward via hx-history-elt & handles Alt-click.
	recLib := httptest.NewRecorder()
	h.ServeHTTP(recLib, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library", nil))
	libBody := recLib.Body.String()
	if !strings.Contains(libBody, `id="main-content" class="main-content" hx-history-elt`) {
		t.Fatalf("GET /library missing hx-history-elt")
	}
	recStaticJS := httptest.NewRecorder()
	h.ServeHTTP(recStaticJS, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil))
	for _, want := range []string{`htmx:historyRestore`, `a.md-artist-link[data-artist]`} {
		if !strings.Contains(recStaticJS.Body.String(), want) {
			t.Fatalf("GET /static/core.js missing %q", want)
		}
	}

	// 2. Async polling partials explicitly unset hx-select & target this so #main-content is never wiped blank.
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/search?scope=remote&q=uncached", []string{`id="search-results"`, `hx-target="this" hx-select="unset"`}},
		{"/queue", []string{`id="queue-rows"`, `hx-target="this" hx-select="unset"`}},
		{"/logs", []string{`id="log-rows"`, `hx-target="this" hx-select="unset"`}},
		{"/albums/local/7", []string{`class="md-artist-link"`, `aria-label="More album actions"`, `hx-select="unset"`}},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d", tc.path, rec.Code)
		}
		b := rec.Body.String()
		for _, w := range tc.want {
			if !strings.Contains(b, w) {
				t.Fatalf("GET %s missing %q", tc.path, w)
			}
		}
	}

	// 3. GET /artists/lookup resolves local artist, cached MB hit without duplicate search, and uncached search with RefreshSearch.
	recLocal := httptest.NewRecorder()
	h.ServeHTTP(recLocal, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/lookup?q=alpha", nil))
	if recLocal.Code != http.StatusSeeOther || recLocal.Header().Get("Location") != "/artists/mbz/"+alphaMBID {
		t.Fatalf("GET /artists/lookup?q=alpha -> (%d, %q)", recLocal.Code, recLocal.Header().Get("Location"))
	}

	recCached := httptest.NewRecorder()
	h.ServeHTTP(recCached, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/lookup?q=Cached+Band", nil))
	if recCached.Code != http.StatusSeeOther || recCached.Header().Get("Location") != "/artists/mbz/"+cachedMBID {
		t.Fatalf("GET /artists/lookup?q=Cached+Band -> (%d, %q)", recCached.Code, recCached.Header().Get("Location"))
	}
	if len(searchBe.refreshed) != 0 {
		t.Fatalf("expected 0 RefreshSearch calls on cached hit, got %v", searchBe.refreshed)
	}

	recRemote := httptest.NewRecorder()
	h.ServeHTTP(recRemote, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/artists/lookup?q=Unknown+Artist", nil))
	if recRemote.Code != http.StatusSeeOther || recRemote.Header().Get("Location") != "/search?scope=remote&q=Unknown+Artist" {
		t.Fatalf("GET /artists/lookup?q=Unknown+Artist -> (%d, %q)", recRemote.Code, recRemote.Header().Get("Location"))
	}
	if len(searchBe.refreshed) != 1 || searchBe.refreshed[0] != "Unknown Artist" {
		t.Fatalf("expected RefreshSearch([\"Unknown Artist\"]), got %v", searchBe.refreshed)
	}

	// 4. GET /review no longer duplicates the Missing Release MBID table (which lives in /maintenance/health),
	// and loading states render md-spinner indicators.
	recRev := httptest.NewRecorder()
	h.ServeHTTP(recRev, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/review", nil))
	if recRev.Code != http.StatusOK || strings.Contains(recRev.Body.String(), "Local Tracks Missing MusicBrainz ID") {
		t.Fatalf("GET /review should not duplicate Missing Release MBID table: status=%d", recRev.Code)
	}
	recSpin := httptest.NewRecorder()
	h.ServeHTTP(recSpin, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/search?scope=remote&q=uncached", nil))
	if !strings.Contains(recSpin.Body.String(), `class="md-spinner"`) {
		t.Fatalf("GET /search loading state missing md-spinner")
	}
}

type lookupSearchTestBackend struct {
	*fakeWebBackend
	cachedArtists map[string]string
	refreshed     []string
	missingTracks []TrackRow
}

func (b *lookupSearchTestBackend) GetStats(ctx context.Context, smartView string) (StatsView, error) {
	if smartView == "missing_mbid" {
		return StatsView{SmartView: smartView, Tracks: b.missingTracks}, nil
	}
	return b.fakeWebBackend.GetStats(ctx, smartView)
}

func (b *lookupSearchTestBackend) GetSearch(_ context.Context, q string) (SearchView, error) {
	if mbid, ok := b.cachedArtists[q]; ok {
		return SearchView{
			Query:  q,
			Status: "ready",
			Result: mb.CatalogSearchResult{
				Artists: []mb.ArtistSearchHit{{Name: q, MBID: mbid}},
			},
			UnifiedArtists: []UnifiedArtistHit{{Name: q, MBID: mbid}},
		}, nil
	}
	if q == "uncached" {
		return SearchView{Query: q, Status: "loading"}, nil
	}
	return SearchView{Query: q, Status: "idle"}, nil
}

func (b *lookupSearchTestBackend) RefreshSearch(_ context.Context, q string) error {
	b.refreshed = append(b.refreshed, q)
	return nil
}

func TestCoverRewriteLightboxLinksPlayerAndNavigation(t *testing.T) {
	relMBID := "8ec55b8a-620f-4556-885b-a42d440b6518"
	props := []CoverCandidate{
		{Provider: "local", URL: "file:///music/cover.jpg", Thumb: "file:///music/cover.jpg", Label: "Local Sidecar cover.jpg"},
		{Provider: "caa", URL: "https://coverartarchive.org/release/x/front", Thumb: "https://coverartarchive.org/release/x/front-500"},
	}
	app.RewriteLocalCoverProposals(props, relMBID, 0)
	if props[0].URL != "/covers/"+relMBID || props[0].Thumb != "/covers/"+relMBID {
		t.Fatalf("expected local proposal rewritten to /covers/%s, got %+v", relMBID, props[0])
	}
	if props[1].URL != "https://coverartarchive.org/release/x/front" {
		t.Fatalf("expected remote URL untouched, got %+v", props[1])
	}

	b := &fakeWebBackend{guard: tagger.NewPathGuard([]string{t.TempDir()}, nil)}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Release page: clickable cover lightbox + Match-to-MB auto-search modal.
	recRel := httptest.NewRecorder()
	h.ServeHTTP(recRel, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+relMBID, nil))
	relBody := recRel.Body.String()
	for _, want := range []string{
		`data-ui-action="player-cover-lightbox"`,
		`data-ui-action="match-album-modal"`,
		`id="match-album-q"`,
		"mdSearchMusicBrainz",
	} {
		if !strings.Contains(relBody, want) {
			t.Fatalf("release detail missing %q", want)
		}
	}

	// Layout: boosted header/footer, scroll-to-top swap, player volume + clickable links + RG toggle.
	for _, want := range []string{
		`header class="topbar" hx-boost="true"`,
		`id="status-footer" class="status-footer"`,
		`outerHTML show:window:top`,
		`id="player-cover-img"`,
		`id="player-volume"`,
		`data-ui-action="player-mute"`,
		`data-ui-action="player-rg"`,
		`id="player-artist-link"`,
		`id="player-album-link"`,
	} {
		if !strings.Contains(relBody, want) {
			t.Fatalf("layout HTML missing %q", want)
		}
	}

	// Tracks tab links album title column cleanly.
	recLib := httptest.NewRecorder()
	h.ServeHTTP(recLib, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=tracks", nil))
	libBody := recLib.Body.String()
	if recLib.Code != http.StatusOK || !strings.Contains(libBody, `/albums/local/`) && !strings.Contains(libBody, `/releases/`) {
		t.Fatalf("library tracks tab missing clickable album links: code=%d", recLib.Code)
	}
}

func TestArtistListImportFormatsAndHandler(t *testing.T) {
	raw := `# comment line
Advantage Lucy
Boards of Canada, 69158f97-4c07-4c4e-baf8-4e4ab1ed666e
69158f97-4c07-4c4e-baf8-4e4ab1ed666e | Duplicate Artist
// another comment
Portishead	8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11
`
	entries := ParseArtistListInput([]byte(raw))
	if len(entries) != 3 {
		t.Fatalf("ParseArtistListInput txt got %d entries, want 3: %+v", len(entries), entries)
	}
	if entries[0].Name != "Advantage Lucy" || entries[1].MBID != "69158f97-4c07-4c4e-baf8-4e4ab1ed666e" || entries[2].MBID != "8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11" {
		t.Fatalf("unexpected parsed entries: %+v", entries)
	}

	jsonEntries := ParseArtistListInput([]byte(`["Cocteau Twins", {"name":"Slowdive","mbid":"671413a6-61c0-4a83-948f-29608f1b5290"}]`))
	if len(jsonEntries) != 2 || jsonEntries[1].Name != "Slowdive" {
		t.Fatalf("unexpected JSON parsed entries: %+v", jsonEntries)
	}

	b := &fakeWebBackend{guard: tagger.NewPathGuard([]string{t.TempDir()}, nil)}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("artist_file", "artists.csv")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("name,mbid\nSlowdive,671413a6-61c0-4a83-948f-29608f1b5290\n"))
	_ = mw.WriteField("scope", "albums")
	_ = mw.WriteField("quality_profile", "flac_only")
	_ = mw.Close()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/artists/import-file", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "/artists?imported=1") {
		t.Fatalf("POST /artists/import-file -> (%d, %q)", rec.Code, rec.Header().Get("Location"))
	}
}

func TestSettingsDownloadersPriorityAndModalHandlers(t *testing.T) {
	b := &fakeWebBackend{guard: tagger.NewPathGuard([]string{t.TempDir()}, nil)}
	srv, err := NewServer(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	recDL := httptest.NewRecorder()
	h.ServeHTTP(recDL, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=downloaders", nil))
	dlHTML := recDL.Body.String()
	for _, want := range []string{`id="dl-priority-list"`, `id="dl-cfg-modal"`, `id="cov-priority-list"`, `id="cov-cfg-modal"`} {
		if !strings.Contains(dlHTML, want) {
			t.Fatalf("downloaders tab missing %q", want)
		}
	}

	// Section save keeps other provider settings untouched, and source controls update priority.
	form1 := url.Values{
		"section":                   {"slskd"},
		"slskd_url":                 {"http://slskd:5030"},
		"slskd_download_root":       {"/downloads"},
		"slskd_local_download_root": {"/downloads"},
	}
	req1 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/downloaders", strings.NewReader(form1.Encode()))
	req1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusSeeOther {
		t.Fatalf("section slskd save status = %d", rec1.Code)
	}
	if b.dlCfg.SlskdURL != "http://slskd:5030" {
		t.Fatalf("expected slskd_url saved, got %+v", b.dlCfg)
	}

	form2 := url.Values{
		"section":             {"controls"},
		"has_source_controls": {"1"},
		"src_ytdlp":           {"1"},
		"src_subsonic":        {"1"},
		"downloader_priority": {"ytdlp,slskd"},
	}
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/downloaders", strings.NewReader(form2.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusSeeOther {
		t.Fatalf("priority save status = %d", rec2.Code)
	}
	if b.dlCfg.SlskdURL != "http://slskd:5030" || b.dlCfg.IsSourceEnabled("slskd") || len(b.dlCfg.Priority) < 2 || b.dlCfg.Priority[0] != "ytdlp" {
		t.Fatalf("unexpected normalized downloader cfg after priority save: %+v", b.dlCfg)
	}

	// Upgrades tab shows policy + manual run button.
	recUp := httptest.NewRecorder()
	h.ServeHTTP(recUp, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=upgrades", nil))
	if recUp.Code != http.StatusOK || !strings.Contains(recUp.Body.String(), "Anti-Leech Protection") || !strings.Contains(recUp.Body.String(), "Run Upgrade Pass Now") {
		t.Fatalf("upgrades tab missing expected UX elements (code=%d)", recUp.Code)
	}

	// Duplicates page renders separate Within-Release vs Cross-Release tabs.
	recD1 := httptest.NewRecorder()
	h.ServeHTTP(recD1, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/duplicates", nil))
	recD2 := httptest.NewRecorder()
	h.ServeHTTP(recD2, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/duplicates?tab=cross", nil))
	if !strings.Contains(recD1.Body.String(), "Within-Release Duplicates") || !strings.Contains(recD2.Body.String(), "Cross-Release Shared Recordings") {
		t.Fatalf("duplicates tabs missing within/cross-release split")
	}

	// Downloaders tab exposes ListenBrainz endpoint modal & Schedule tab exposes per-release/cross-release toggles.
	recSched := httptest.NewRecorder()
	h.ServeHTTP(recSched, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=schedule", nil))
	if !strings.Contains(dlHTML, `name="listenbrainz_url"`) ||
		!strings.Contains(recSched.Body.String(), `name="per_release_dedupe"`) ||
		!strings.Contains(recSched.Body.String(), `name="cross_release_copy"`) {
		t.Fatalf("missing ListenBrainz URL or per-release/cross-release policy toggles")
	}

	// Release detail exposes direct MusicBrainz release link (#2686).
	recRelMB := httptest.NewRecorder()
	h.ServeHTTP(recRelMB, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/11111111-1111-4111-8111-111111111111", nil))
	if !strings.Contains(recRelMB.Body.String(), `https://musicbrainz.org/release/11111111-1111-4111-8111-111111111111`) {
		t.Fatalf("release detail missing external MusicBrainz release link")
	}
}

type matchFallbackCatalog struct {
	stubCatalogFetcher
	calls []string
}

func (m *matchFallbackCatalog) SearchReleases(_ context.Context, q string, _ int) ([]domain.Release, error) {
	m.calls = append(m.calls, q)
	if strings.Contains(q, `release:`) {
		return nil, fmt.Errorf("mb rate limited")
	}
	return []domain.Release{{
		MBID:         "22222222-2222-4222-8222-222222222222",
		Title:        "Citrus",
		ArtistCredit: "Advantage Lucy",
		TrackCount:   8,
	}}, nil
}

type fingerprintTestBackend struct {
	*fakeWebBackend
	recs     []mb.RecordingSearchHit
	matches  []worker.AcoustIDMatch
	gotTID   int64
	gotAlbum []int64
}

func (f *fingerprintTestBackend) SearchMatchCandidates(_ context.Context, kind, _ string) ([]domain.Release, []mb.RecordingSearchHit, error) {
	if kind == "recording" {
		return nil, f.recs, nil
	}
	return nil, nil, nil
}

func (f *fingerprintTestBackend) GetReleaseDetail(_ context.Context, _ string) (ReleaseDetailView, error) {
	return ReleaseDetailView{
		Release: domain.Release{
			MBID:         "33333333-3333-4333-8333-333333333333",
			Title:        "Citrus",
			ArtistCredit: "Advantage Lucy",
		},
		Tracks: []TrackRow{{ID: 42, DiscNumber: 1, TrackNumber: 1, Title: "Citrus", Owned: true}},
	}, nil
}

func (f *fingerprintTestBackend) GetReleaseGroupDetail(ctx context.Context, rgMBID, _ string) (ReleaseDetailView, error) {
	det, _ := f.GetReleaseDetail(ctx, rgMBID)
	det.ReleaseGroupMBID = rgMBID
	det.IsReleaseGroupView = true
	return det, nil
}

func (f *fingerprintTestBackend) FingerprintTrack(_ context.Context, trackID int64) ([]worker.AcoustIDMatch, error) {
	f.gotTID = trackID
	return f.matches, nil
}

func (f *fingerprintTestBackend) FingerprintAlbumTracks(_ context.Context, trackIDs []int64) ([]worker.AcoustIDMatch, error) {
	f.gotAlbum = append([]int64(nil), trackIDs...)
	return f.matches, nil
}

func TestAcoustIDMatchUIRoutesAndLayoutUX(t *testing.T) {
	// 1. StoreBackend.SearchMatchCandidates caches results and falls back from fielded Lucene to relaxed query.
	cat := &matchFallbackCatalog{}
	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetCatalogFetcher(cat)
	rels, _, err := sb.SearchMatchCandidates(context.Background(), "release", `release:"Citrus" AND artist:"Advantage Lucy"`)
	if err != nil || len(rels) != 1 || rels[0].MBID != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("expected relaxed query fallback hit, got rels=%+v err=%v", rels, err)
	}
	if len(cat.calls) != 2 || cat.calls[1] != "Citrus Advantage Lucy" {
		t.Fatalf("expected fielded then relaxed call, got %+v", cat.calls)
	}
	// Second identical search hits TTL cache cleanly.
	_, _, _ = sb.SearchMatchCandidates(context.Background(), "release", `release:"Citrus" AND artist:"Advantage Lucy"`)
	if len(cat.calls) != 2 {
		t.Fatalf("expected cached search on second lookup, got %d calls", len(cat.calls))
	}

	// 2. HTTP routes: styled recording match cards + POST /tracks/{id}/fingerprint + POST /albums/fingerprint.
	tmp := t.TempDir()
	guard := tagger.NewPathGuard([]string{tmp}, nil)
	fb := &fingerprintTestBackend{
		fakeWebBackend: &fakeWebBackend{guard: guard},
		recs: []mb.RecordingSearchHit{{
			MBID:       "44444444-4444-4444-8444-444444444444",
			Title:      "シトラス",
			ArtistName: "Advantage Lucy",
			DurationMS: 245000,
			Score:      98,
		}},
		matches: []worker.AcoustIDMatch{{
			Score:         0.97,
			RecordingMBID: "44444444-4444-4444-8444-444444444444",
			Title:         "シトラス",
			Artist:        "Advantage Lucy",
			Album:         "Citrus",
			ReleaseMBID:   "33333333-3333-4333-8333-333333333333",
			ReleaseTitle:  "Citrus",
			TrackCount:    8,
		}},
	}
	srv, err := NewServer(fb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	recSearch := httptest.NewRecorder()
	h.ServeHTTP(recSearch, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/match/search?kind=recording&q=Citrus", nil))
	if recSearch.Code != http.StatusOK || !strings.Contains(recSearch.Body.String(), "mb-release-card") || !strings.Contains(recSearch.Body.String(), "mb-select-btn") {
		t.Fatalf("expected styled recording match cards with Use MBID button, got code=%d body=%s", recSearch.Code, recSearch.Body.String())
	}

	recTrk := httptest.NewRecorder()
	h.ServeHTTP(recTrk, httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/tracks/42/fingerprint", nil))
	if recTrk.Code != http.StatusOK || fb.gotTID != 42 || !strings.Contains(recTrk.Body.String(), "44444444-4444-4444-8444-444444444444") {
		t.Fatalf("POST /tracks/42/fingerprint failed: code=%d gotTID=%d body=%s", recTrk.Code, fb.gotTID, recTrk.Body.String())
	}

	albForm := url.Values{"track_ids": {"42", "43"}}
	reqAlb := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/albums/fingerprint", strings.NewReader(albForm.Encode()))
	reqAlb.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recAlb := httptest.NewRecorder()
	h.ServeHTTP(recAlb, reqAlb)
	if recAlb.Code != http.StatusOK || len(fb.gotAlbum) != 2 || !strings.Contains(recAlb.Body.String(), "33333333-3333-4333-8333-333333333333") {
		t.Fatalf("POST /albums/fingerprint failed: code=%d gotAlbum=%v body=%s", recAlb.Code, fb.gotAlbum, recAlb.Body.String())
	}

	// 3. Layout & Release Detail include AcoustID buttons, Escape modal close, col-check click wiring, and responsive Grid player bar.
	recPage := httptest.NewRecorder()
	h.ServeHTTP(recPage, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/33333333-3333-4333-8333-333333333333", nil))
	if recPage.Code != http.StatusOK {
		t.Fatalf("GET release detail = %d", recPage.Code)
	}
	pageHTML := recPage.Body.String()
	for _, want := range []string{
		`data-ui-action="fingerprint-edit-track"`,
		`data-ui-action="fingerprint-match-album"`,
		"<span>Music</span>",
		"/static/app.css",
		"/static/core.js",
		"/static/search.js",
		"/static/modals_tags.js",
		"/static/modals_match.js",
		"/static/modals_context.js",
	} {
		if !strings.Contains(pageHTML, want) {
			t.Fatalf("rendered page missing expected UX/resilience snippet %q", want)
		}
	}
	recCSS := httptest.NewRecorder()
	h.ServeHTTP(recCSS, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/app.css", nil))
	for _, want := range []string{
		"display: grid; grid-template-columns:",
		"@media (max-width: 1024px)",
		"@media (max-width: 820px)",
		"text-overflow: ellipsis;",
	} {
		if !strings.Contains(recCSS.Body.String(), want) {
			t.Fatalf("/static/app.css missing expected CSS snippet %q", want)
		}
	}
	recSearchJS := httptest.NewRecorder()
	h.ServeHTTP(recSearchJS, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/search.js", nil))
	for _, want := range []string{"Retry Search", "fetchWithRetry", "mdMatchLock"} {
		if !strings.Contains(recSearchJS.Body.String(), want) {
			t.Fatalf("/static/search.js missing expected JS snippet %q", want)
		}
	}
	recCoreJS := httptest.NewRecorder()
	h.ServeHTTP(recCoreJS, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil))
	for _, want := range []string{"td.col-check, th.col-check", `el.id === "slskd-leech-banner"`, "details.menu[open]", "OverlayManager"} {
		if !strings.Contains(recCoreJS.Body.String(), want) {
			t.Fatalf("/static/core.js missing expected JS snippet %q", want)
		}
	}

	// 4. /library tab order goes Artists -> Albums -> Genres -> Tracks -> Folders.
	recLib := httptest.NewRecorder()
	h.ServeHTTP(recLib, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library", nil))
	if recLib.Code != http.StatusOK {
		t.Fatalf("GET /library = %d", recLib.Code)
	}
	libHTML := recLib.Body.String()
	idxArt := strings.Index(libHTML, `tab=artists`)
	idxAlb := strings.Index(libHTML, `tab=albums`)
	idxGen := strings.Index(libHTML, `tab=genres`)
	idxTrk := strings.Index(libHTML, `tab=tracks`)
	idxFld := strings.Index(libHTML, `tab=folders`)
	if idxArt <= 0 || idxArt >= idxAlb || idxAlb >= idxGen || idxGen >= idxTrk || idxTrk >= idxFld {
		t.Fatalf("unexpected library tab order: artists=%d albums=%d genres=%d tracks=%d folders=%d", idxArt, idxAlb, idxGen, idxTrk, idxFld)
	}
}

func TestLibraryArtistsTabLinksWithoutMBID(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=artists&artist_mode=album_artists", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /library?tab=artists -> %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/artists/local?name=Artist"`) {
		t.Fatalf("expected album artist profile link without MBID, got body snippet: %s", body)
	}

	recTracks := httptest.NewRecorder()
	h.ServeHTTP(recTracks, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=artists&artist_mode=track_artists", nil))
	if recTracks.Code != http.StatusOK {
		t.Fatalf("GET /library?tab=artists&artist_mode=track_artists -> %d", recTracks.Code)
	}
	bodyTracks := recTracks.Body.String()
	if !strings.Contains(bodyTracks, `href="/artists/local?name=Artist"`) {
		t.Fatalf("expected track artist profile link without MBID, got body snippet: %s", bodyTracks)
	}
}

func TestModalsSmartRedirectsSidebarAndThemeAssets(t *testing.T) {
	tmp := t.TempDir()
	guard := tagger.NewPathGuard([]string{tmp}, nil)
	srv, err := NewServer(&fakeWebBackend{guard: guard}, guard)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. Replace-track modal is present globally (e.g., on /library?tab=tracks) and sidebar/theme pre-paint scripts run before <aside class="sidebar">.
	libRec := httptest.NewRecorder()
	h.ServeHTTP(libRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/library?tab=tracks", nil))
	if libRec.Code != http.StatusOK {
		t.Fatalf("GET /library?tab=tracks = %d", libRec.Code)
	}
	libBody := libRec.Body.String()
	for _, want := range []string{
		`id="replace-track-modal"`,
		`id="replace-track-redirect-reacquire"`,
		`id="replace-track-redirect-upload"`,
		`id="cover-modal-redirect"`,
		`id="theme-mode-toggle"`,
		`md_sidebar_collapsed`,
		`md_theme_mode`,
	} {
		if !strings.Contains(libBody, want) {
			t.Fatalf("/library?tab=tracks missing %q", want)
		}
	}
	if strings.Index(libBody, "md_sidebar_collapsed") > strings.Index(libBody, `<aside class="sidebar">`) {
		t.Fatal("sidebar collapse inline pre-paint script must execute before <aside class=\"sidebar\">")
	}

	// 2. Smart redirect handlers preserve redirect target and avoid redirecting back into a deleted release.
	const mbid = "11111111-1111-4111-8111-111111111111"
	postRedirect := func(targetURL, formVals string) string {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, targetURL, strings.NewReader(formVals))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST %s = %d: %s", targetURL, rec.Code, rec.Body.String())
		}
		return rec.Header().Get("Location")
	}

	if loc := postRedirect("/releases/"+mbid+"/lyrics", "redirect=%2Flibrary%3Ftab%3Dalbums"); !strings.HasPrefix(loc, "/library?tab=albums") {
		t.Fatalf("lyrics redirect = %q, want /library?tab=albums...", loc)
	}
	if loc := postRedirect("/releases/"+mbid+"/refresh", "redirect=%2Fartists%2F"+mbid); !strings.HasPrefix(loc, "/artists/"+mbid) {
		t.Fatalf("refresh redirect = %q, want /artists/%s...", loc, mbid)
	}
	if loc := postRedirect("/releases/"+mbid+"/unmatch", "redirect=%2Flibrary%3Ftab%3Dtracks"); !strings.HasPrefix(loc, "/library?tab=tracks") {
		t.Fatalf("unmatch redirect = %q, want /library?tab=tracks...", loc)
	}
	if loc := postRedirect("/releases/"+mbid+"/delete", "redirect=%2Freleases%2F"+mbid); !strings.HasPrefix(loc, "/library?tab=albums") {
		t.Fatalf("delete self-redirect fallback = %q, want /library?tab=albums...", loc)
	}
	if loc := postRedirect("/library/tracks/split", "track_ids=1&new_title=Split&redirect=%2Fsearch%3Fq%3Dtest"); !strings.HasPrefix(loc, "/search?q=test") {
		t.Fatalf("split redirect = %q, want /search?q=test...", loc)
	}

	// 3. Appearance settings tab & CSS/JS theme/context-menu assets.
	appRec := httptest.NewRecorder()
	h.ServeHTTP(appRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings?tab=appearance", nil))
	if appRec.Code != http.StatusOK {
		t.Fatalf("GET /settings?tab=appearance = %d", appRec.Code)
	}
	appBody := appRec.Body.String()
	for _, want := range []string{`data-mode="system"`, `data-preset="default"`, `id="theme-json-file"`, `id="theme-export-btn"`, `id="theme-reset-btn"`} {
		if !strings.Contains(appBody, want) {
			t.Fatalf("/settings?tab=appearance missing %q", want)
		}
	}
	if strings.Contains(appBody, `multi-scrobbler`) {
		t.Fatal("/settings?tab=appearance unexpectedly contains removed multi-scrobbler preset")
	}

	cssRec := httptest.NewRecorder()
	h.ServeHTTP(cssRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/app.css", nil))
	for _, want := range []string{`[data-theme="default-light"]`, `prefers-reduced-motion: reduce`, `--ease-snappy`, `.flash-toast`, `.upload-float-pill`} {
		if !strings.Contains(cssRec.Body.String(), want) {
			t.Fatalf("/static/app.css missing %q", want)
		}
	}

	coreRec := httptest.NewRecorder()
	h.ServeHTTP(coreRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/static/core.js", nil))
	if !strings.Contains(coreRec.Body.String(), `validateThemeVars`) {
		t.Fatal("/static/core.js missing validateThemeVars")
	}
	var jsBuf strings.Builder
	for _, path := range []string{"/static/modals_tags.js", "/static/modals_match.js", "/static/modals_context.js"} {
		jsRec := httptest.NewRecorder()
		h.ServeHTTP(jsRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		jsBuf.WriteString(jsRec.Body.String())
	}
	jsBody := jsBuf.String()
	for _, want := range []string{`Open Artist`, `Open Album`, `if (!ro && coverAction)`, `replace-track-redirect-reacquire`, `/artists/mbz/`, `/releases/mbz/`} {
		if !strings.Contains(jsBody, want) {
			t.Fatalf("modals_*.js missing %q", want)
		}
	}
	if strings.Contains(jsBody, `Open the album page to replace this track file.`) {
		t.Fatal("modals_*.js still contains old replace-track page-specific alert")
	}
}

func TestEmptyAndNonExistentLibraryStates(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	for _, path := range []string{
		"/library?tab=albums",
		"/library?tab=artists",
		"/library?tab=tracks",
		"/library?tab=genres",
		"/library?tab=genres&genre=NonExistent",
		"/artists",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
	}

	for _, tc := range []struct {
		path string
		want int
	}{
		{"/albums/local/999999", http.StatusOK},
		{"/artists/local?name=NonExistentArtist", http.StatusOK},
		{"/artists/mbz/00000000-0000-4000-8000-000000000000", http.StatusOK},
		{"/releases/mbz/00000000-0000-4000-8000-000000000000", http.StatusOK},
		{"/release-groups/mbz/00000000-0000-4000-8000-000000000000", http.StatusOK},
		{"/tracks/999999/inspect", http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, tc.path, nil))
		if rec.Code >= http.StatusInternalServerError {
			t.Fatalf("GET %s returned 5xx (%d): %s", tc.path, rec.Code, rec.Body.String())
		}
		if rec.Code != tc.want {
			t.Fatalf("GET %s = %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
}
