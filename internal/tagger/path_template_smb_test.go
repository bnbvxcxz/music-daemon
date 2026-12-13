// Package tagger tests covering Chunk D SMB/Windows path template validation.
package tagger

import "testing"

func TestValidatePathTemplateSMBChars(t *testing.T) {
	bad := []string{
		"{{AlbumArtist}}/{{Album}}:{{Year}}/{{TrackNum}} - {{Title}}",
		"{{AlbumArtist}}/{{Album}}?/{{TrackNum}} - {{Title}}",
		"{{AlbumArtist}}/{{Album}}|live/{{TrackNum}} - {{Title}}",
		"{{AlbumArtist}}/{{Album}}*/{{TrackNum}} - {{Title}}",
	}
	for _, tmpl := range bad {
		if err := ValidatePathTemplate(tmpl, true, false); err == nil {
			t.Fatalf("expected ValidatePathTemplate(%q) to fail", tmpl)
		}
	}
	good := "{{AlbumArtist}}/{{Album}} ({{Year}})/{{TrackNum}} - {{Title}}"
	if err := ValidatePathTemplate(good, true, false); err != nil {
		t.Fatalf("expected ValidatePathTemplate(%q) to pass: %v", good, err)
	}
}
