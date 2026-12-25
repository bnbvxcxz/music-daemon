package ytdlp

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestYtdlpBinaryCLICompatibility(t *testing.T) {
	bin, err := exec.LookPath("yt-dlp")
	if err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatalf("yt-dlp binary not installed in CI: %v", err)
		}
		t.Skipf("yt-dlp binary not installed, skipping real-binary contract test: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. Validate --version succeeds and returns a non-empty version string.
	verOut, err := exec.CommandContext(ctx, bin, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("yt-dlp --version failed: %v (%s)", err, string(verOut))
	}
	if strings.TrimSpace(string(verOut)) == "" {
		t.Fatal("yt-dlp --version returned empty output")
	}

	// 2. Validate --help lists all flags relied upon by Client.Search and Client.Download.
	helpOut, err := exec.CommandContext(ctx, bin, "--help").CombinedOutput()
	if err != nil {
		t.Fatalf("yt-dlp --help failed: %v (%s)", err, string(helpOut))
	}
	helpText := string(helpOut)
	requiredFlags := []string{
		"--dump-json",
		"--no-progress",
		"--skip-download",
		"--no-warnings",
		"--audio-format",
		"--audio-quality",
		"--embed-metadata",
		"--no-playlist",
		"--print",
		"--cookies",
	}
	for _, flag := range requiredFlags {
		if !strings.Contains(helpText, flag) {
			t.Fatalf("yt-dlp --help missing required flag %q", flag)
		}
	}

	// 3. Validate flag acceptance without hitting network (--simulate --skip-download --dump-json --ignore-config --version).
	flagOut, err := exec.CommandContext(ctx, bin, "--ignore-config", "--simulate", "--skip-download", "--dump-json", "--no-progress", "--no-warnings", "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("yt-dlp flag acceptance check failed: %v (%s)", err, string(flagOut))
	}
}
