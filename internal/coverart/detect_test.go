// Package coverart tests covering Chunk E image magic byte detection.
package coverart

import "testing"

func TestDetectImageExt(t *testing.T) {
	if got := DetectImageExt([]byte{0xFF, 0xD8, 0xFF, 0xE0}, ""); got != ".jpg" {
		t.Fatalf("JPEG magic = %q, want .jpg", got)
	}
	if got := DetectImageExt([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, ""); got != ".png" {
		t.Fatalf("PNG magic = %q, want .png", got)
	}
	if got := DetectImageExt([]byte("RIFF\x00\x00\x00\x00WEBP"), ""); got != ".webp" {
		t.Fatalf("WebP magic = %q, want .webp", got)
	}
	if got := DetectImageExt([]byte("unknown"), "image/png"); got != ".png" {
		t.Fatalf("Content-Type fallback = %q, want .png", got)
	}
}
