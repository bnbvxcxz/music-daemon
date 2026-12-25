package ytdlp

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestValidateBinaryPath(t *testing.T) {
	safeDir := t.TempDir()
	writableDir := t.TempDir()

	validExe := filepath.Join(safeDir, "yt-dlp")
	if err := os.WriteFile(validExe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	nonExe := filepath.Join(safeDir, "nonexe")
	if err := os.WriteFile(nonExe, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wrongName := filepath.Join(safeDir, "sh")
	if err := os.WriteFile(wrongName, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	insideWritable := filepath.Join(writableDir, "yt-dlp")
	if err := os.WriteFile(insideWritable, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(safeDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dirNamedYtdlp := filepath.Join(subDir, "yt-dlp")
	if err := os.MkdirAll(dirNamedYtdlp, 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "empty defaults to yt-dlp", raw: "", want: "yt-dlp"},
		{name: "bare yt-dlp allowed", raw: "yt-dlp", want: "yt-dlp"},
		{name: "valid absolute executable outside writable", raw: validExe, want: validExe},
		{name: "relative path rejected", raw: "./yt-dlp", wantErr: true},
		{name: "wrong basename rejected", raw: wrongName, wantErr: true},
		{name: "non-executable rejected", raw: filepath.Join(safeDir, "yt-dlp-noexec"), wantErr: true},
		{name: "inside writable dir rejected", raw: insideWritable, wantErr: true},
		{name: "directory named yt-dlp rejected", raw: dirNamedYtdlp, wantErr: true},
	}
	noExecYtdlp := filepath.Join(safeDir, "yt-dlp-noexec")
	_ = os.WriteFile(noExecYtdlp, []byte("x"), 0o644)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateBinaryPath(tc.raw, writableDir)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidBinary) {
					t.Fatalf("ValidateBinaryPath(%q) err = %v, want ErrInvalidBinary", tc.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateBinaryPath(%q) unexpected err: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ValidateBinaryPath(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	// Symlink into writable dir must be rejected.
	symlinkInside := filepath.Join(safeDir, "yt-dlp")
	_ = os.Remove(symlinkInside)
	if err := os.Symlink(insideWritable, symlinkInside); err == nil {
		if _, err := ValidateBinaryPath(symlinkInside, writableDir); !errors.Is(err, ErrInvalidBinary) {
			t.Fatalf("expected symlink into writable dir to be rejected, got %v", err)
		}
	}

	// Cookies validation: regular file outside writable allowed, inside writable or dir rejected.
	cookiesOK := filepath.Join(safeDir, "cookies.txt")
	_ = os.WriteFile(cookiesOK, []byte("# Netscape"), 0o600)
	if got, err := ValidateCookiesPath(cookiesOK, writableDir); err != nil || got != cookiesOK {
		t.Fatalf("ValidateCookiesPath(valid) = (%q, %v)", got, err)
	}
	cookiesWritable := filepath.Join(writableDir, "cookies.txt")
	_ = os.WriteFile(cookiesWritable, []byte("# Netscape"), 0o600)
	if _, err := ValidateCookiesPath(cookiesWritable, writableDir); err == nil {
		t.Fatal("expected cookies inside writable dir to be rejected")
	}
	if _, err := ValidateCookiesPath(safeDir, writableDir); err == nil {
		t.Fatal("expected directory as cookies path to be rejected")
	}
}
