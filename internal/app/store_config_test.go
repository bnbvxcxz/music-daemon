package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func TestLoadDirectoryConfig_ClearedReadOnlyRootsAuthoritative(t *testing.T) {
	guard := tagger.NewPathGuard([]string{"/music", "/staging"}, []string{"/music-ro"})
	b := NewStoreBackend(context.Background(), nil, nil, nil, guard)
	b.SetDirectoryConfig(DirectoryConfig{
		MusicRoot:     "/music",
		StagingRoot:   "/staging",
		ReadOnlyRoots: []string{"/music-ro"},
	})

	savedJSON, err := json.Marshal(DirectoryConfig{
		MusicRoot:     "/music",
		StagingRoot:   "/staging",
		ReadOnlyRoots: []string{},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := b.loadDirectoryConfigWithStates(context.Background(), map[string]string{
		store.StateKeyDirectoryConfig: string(savedJSON),
	})
	if len(got.ReadOnlyRoots) != 0 {
		t.Fatalf("expected cleared ReadOnlyRoots to remain empty, got %v", got.ReadOnlyRoots)
	}

	// When no directory_config exists in DB, guard roots act as fallback.
	gotFallback := b.loadDirectoryConfigWithStates(context.Background(), map[string]string{})
	if len(gotFallback.ReadOnlyRoots) != 1 || gotFallback.ReadOnlyRoots[0] != "/music-ro" {
		t.Fatalf("expected guard fallback ReadOnlyRoots [/music-ro], got %v", gotFallback.ReadOnlyRoots)
	}
}

func TestLoadDownloaderAndCoverArtConfig_ClearedFieldsAuthoritative(t *testing.T) {
	b := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	b.SetDownloaderConfig(DownloaderConfig{
		SlskdURL:       "http://env-slskd:5030",
		AcoustIDAPIKey: "env-key",
		EnabledSources: map[string]bool{"slskd": true},
	})

	savedDL, _ := json.Marshal(DownloaderConfig{
		SlskdURL:       "",
		AcoustIDAPIKey: "",
		EnabledSources: map[string]bool{"slskd": false},
		Priority:       []string{"ytdlp", "slskd"},
	})
	gotDL := b.loadDownloaderConfigWithStates(context.Background(), map[string]string{
		store.StateKeyDownloaderConfig: string(savedDL),
	})
	if gotDL.SlskdURL != "" || gotDL.AcoustIDAPIKey != "" {
		t.Fatalf("expected cleared downloader fields to stay empty, got url=%q key=%q", gotDL.SlskdURL, gotDL.AcoustIDAPIKey)
	}
	if gotDL.IsSourceEnabled("slskd") {
		t.Fatalf("expected slskd disabled when saved false")
	}

	b.SetCoverArtConfig(coverart.Config{FanartTVAPIKey: "env-fanart", DeezerARL: "env-arl"})
	savedCA, _ := json.Marshal(coverart.Config{FanartTVAPIKey: "", DeezerARL: ""})
	gotCA := b.getCoverArtConfigWithStates(context.Background(), map[string]string{
		"coverart_config": string(savedCA),
	})
	if gotCA.FanartTVAPIKey != "" || gotCA.DeezerARL != "" {
		t.Fatalf("expected cleared coverart secrets to stay empty, got fanart=%q deezer=%q", gotCA.FanartTVAPIKey, gotCA.DeezerARL)
	}
}

func TestFooterStatusClearsNoDownloaderBannerImmediatelyOnSave(t *testing.T) {
	ctx := context.Background()
	b := NewStoreBackend(ctx, nil, nil, nil, nil)
	b.SetDownloaderConfig(DownloaderConfig{
		SlskdURL:       "http://slskd:5030",
		EnabledSources: map[string]bool{"slskd": false, "ytdlp": false},
		Priority:       []string{"slskd", "ytdlp"},
	})
	if !b.FooterStatus(ctx).NoDownloaderConfigured {
		t.Fatal("expected NoDownloaderConfigured=true when both downloaders are disabled")
	}
	if err := b.SaveDownloaderConfig(ctx, DownloaderConfig{
		SlskdURL:       "http://slskd:5030",
		EnabledSources: map[string]bool{"slskd": true, "ytdlp": false},
		Priority:       []string{"slskd", "ytdlp"},
	}); err != nil {
		t.Fatalf("SaveDownloaderConfig: %v", err)
	}
	if b.FooterStatus(ctx).NoDownloaderConfigured {
		t.Fatal("expected NoDownloaderConfigured=false immediately after re-enabling downloader")
	}
}

func TestSaveExtendedSettingsRejectsLoopbackWebhookURL(t *testing.T) {
	ctx := context.Background()
	b := NewStoreBackend(ctx, nil, nil, nil, nil)
	for _, badURL := range []string{
		"http://127.0.0.1:9000/hook",
		"http://192.168.1.1/hook",
		"ftp://example.com/hook",
	} {
		err := b.SaveExtendedSettings(ctx, worker.SleepConfig{WebhookURL: badURL}, worker.HygieneConfig{}, worker.ReleasePreferences{})
		if err == nil {
			t.Fatalf("expected SaveExtendedSettings(%q) to reject invalid/private webhook URL", badURL)
		}
	}
}

func TestSaveDownloaderConfigHardening(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	musicRoot := filepath.Join(tmp, "music")
	stagingRoot := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(musicRoot, 0o755)
	_ = os.MkdirAll(stagingRoot, 0o755)

	guard := tagger.NewPathGuard([]string{musicRoot, stagingRoot}, nil)
	b := NewStoreBackend(ctx, nil, nil, nil, guard)
	_ = b.SaveDirectoryConfig(ctx, DirectoryConfig{MusicRoot: musicRoot, StagingRoot: stagingRoot})

	// 1. Binary inside UploadRoot must be rejected.
	uploadBin := filepath.Join(b.UploadRoot(ctx), "yt-dlp")
	_ = os.MkdirAll(filepath.Dir(uploadBin), 0o755)
	_ = os.WriteFile(uploadBin, []byte("#!/bin/sh\n"), 0o755)
	if err := b.SaveDownloaderConfig(ctx, DownloaderConfig{YtdlpBin: uploadBin}); err == nil {
		t.Fatal("expected yt-dlp binary inside UploadRoot to be rejected")
	}

	// 2. Non-http(s) URL schemes must be rejected.
	if err := b.SaveDownloaderConfig(ctx, DownloaderConfig{SlskdURL: "ftp://slskd:5030"}); err == nil {
		t.Fatal("expected ftp:// SlskdURL to be rejected")
	}
	if err := b.SaveDownloaderConfig(ctx, DownloaderConfig{SubsonicURL: "file:///etc/passwd"}); err == nil {
		t.Fatal("expected file:// SubsonicURL to be rejected")
	}
	if err := b.SaveDownloaderConfig(ctx, DownloaderConfig{ListenBrainzURL: "javascript:alert(1)"}); err == nil {
		t.Fatal("expected javascript: ListenBrainzURL to be rejected")
	}

	// 3. Cookies inside StagingRoot must be rejected.
	badCookies := filepath.Join(stagingRoot, "cookies.txt")
	_ = os.WriteFile(badCookies, []byte("cookies"), 0o600)
	if err := b.SaveDownloaderConfig(ctx, DownloaderConfig{YtdlpCookies: badCookies}); err == nil {
		t.Fatal("expected YtdlpCookies inside stagingRoot to be rejected")
	}
}

func TestValidateDirectoryConfigRejectsSlashAndOverlaps(t *testing.T) {
	tmp := t.TempDir()
	music := filepath.Join(tmp, "music")
	nested := filepath.Join(music, "staging")
	ro := filepath.Join(music, "ro")
	_ = os.MkdirAll(nested, 0o755)
	_ = os.MkdirAll(ro, 0o755)

	if err := ValidateDirectoryConfig(DirectoryConfig{MusicRoot: "/", StagingRoot: nested}); err == nil {
		t.Fatal("expected '/' music_root to be rejected")
	}
	if err := ValidateDirectoryConfig(DirectoryConfig{MusicRoot: music, StagingRoot: nested}); err == nil {
		t.Fatal("expected overlapping music_root and staging_root to be rejected")
	}
	staging := filepath.Join(tmp, "staging")
	_ = os.MkdirAll(staging, 0o755)
	if err := ValidateDirectoryConfig(DirectoryConfig{MusicRoot: music, StagingRoot: staging, ReadOnlyRoots: []string{ro}}); err == nil {
		t.Fatal("expected overlapping read-only root to be rejected")
	}
	if err := ValidateDirectoryConfig(DirectoryConfig{MusicRoot: music, StagingRoot: staging}); err != nil {
		t.Fatalf("expected non-overlapping roots to succeed, got %v", err)
	}
}

func TestLockUploadSessionAndArchiveBudget(t *testing.T) {
	unlock := LockUploadSession("sess-1")
	if len(uploadSessionLocks) != 1 {
		t.Fatalf("expected 1 active session lock, got %d", len(uploadSessionLocks))
	}
	unlock()
	if len(uploadSessionLocks) != 0 {
		t.Fatalf("expected 0 active session locks after unlock, got %d", len(uploadSessionLocks))
	}

	b := &archiveBudget{remainingBytes: 100, remainingEntries: 2}
	if err := ExtractTarSafeWithBudget(filepath.Join(t.TempDir(), "missing.tar"), t.TempDir(), false, b); err == nil {
		t.Fatal("expected missing tar error")
	}
}
