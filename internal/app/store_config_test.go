package app

import (
	"context"
	"encoding/json"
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
