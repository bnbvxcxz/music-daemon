package domain

import (
	"errors"
	"testing"
)

func TestValidateMBID(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{
			name: "lowercase valid",
			in:   "89ad4ac3-39f7-470e-963a-56509c546377",
			want: "89ad4ac3-39f7-470e-963a-56509c546377",
		},
		{
			name: "uppercase and whitespace normalized",
			in:   "  89AD4AC3-39F7-470E-963A-56509C546377 \n",
			want: "89ad4ac3-39f7-470e-963a-56509c546377",
		},
		{
			name:    "missing hyphens",
			in:      "89ad4ac339f7470e963a56509c546377",
			wantErr: true,
		},
		{
			name:    "non-hex character",
			in:      "89ad4ac3-39f7-470e-963a-56509c54637z",
			wantErr: true,
		},
		{
			name:    "empty",
			in:      "",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateMBID(tc.in)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidMBID) {
					t.Fatalf("ValidateMBID(%q) error = %v, want %v", tc.in, err, ErrInvalidMBID)
				}
				if IsValidMBID(tc.in) {
					t.Fatalf("IsValidMBID(%q) = true, want false", tc.in)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateMBID(%q) unexpected error: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("ValidateMBID(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if !IsValidMBID(tc.in) {
				t.Fatalf("IsValidMBID(%q) = false, want true", tc.in)
			}
		})
	}
}

func TestFormatArtistCredit(t *testing.T) {
	if got := FormatArtistCredit(nil); got != "" {
		t.Fatalf("FormatArtistCredit(nil) = %q, want empty", got)
	}

	parts := []ArtistCreditPart{
		{ArtistMBID: "a", Name: "Masayoshi Soken", JoinPhrase: " feat. "},
		{ArtistMBID: "b", Name: "Amanda Achen", JoinPhrase: ""},
	}
	if got := FormatArtistCredit(parts); got != "Masayoshi Soken feat. Amanda Achen" {
		t.Fatalf("FormatArtistCredit = %q", got)
	}
}

func TestParseTypedMBID(t *testing.T) {
	rgID := "11111111-1111-4111-8111-111111111111"
	relID := "22222222-2222-4222-8222-222222222222"
	artID := "33333333-3333-4333-8333-333333333333"
	recID := "44444444-4444-4444-8444-444444444444"

	cases := []struct {
		in      string
		kind    MBIDKind
		mbid    string
		urlPath string
	}{
		{"https://musicbrainz.org/release-group/" + rgID + "?foo=bar", MBIDKindReleaseGroup, rgID, "/release-groups/mbz/" + rgID},
		{"https://musicbrainz.org/release/" + relID, MBIDKindRelease, relID, "/releases/mbz/" + relID},
		{"artist:" + artID, MBIDKindArtist, artID, "/artists/mbz/" + artID},
		{"rg:" + rgID, MBIDKindReleaseGroup, rgID, "/release-groups/mbz/" + rgID},
		{"recording:" + recID, MBIDKindRecording, recID, ""},
	}
	for _, tc := range cases {
		got, ok := ParseTypedMBID(tc.in)
		if !ok || got.Kind != tc.kind || got.MBID != tc.mbid {
			t.Fatalf("ParseTypedMBID(%q) = (%+v, %v), want (%s, %s)", tc.in, got, ok, tc.kind, tc.mbid)
		}
		if got.URLPath() != tc.urlPath {
			t.Fatalf("URLPath() = %q, want %q", got.URLPath(), tc.urlPath)
		}
	}
	if _, ok := ParseTypedMBID("not-an-mbid"); ok {
		t.Fatal("expected false for invalid input")
	}
}

func TestCanTransitionWanted(t *testing.T) {
	if !CanTransitionWanted(WantedStatusPending, WantedStatusSearching) {
		t.Fatal("pending -> searching should be allowed")
	}
	if !CanTransitionWanted(WantedStatusStaged, WantedStatusImported) {
		t.Fatal("staged -> imported should be allowed")
	}
	if CanTransitionWanted(WantedStatusImported, WantedStatusPending) {
		t.Fatal("imported -> pending should not be allowed")
	}
	if CanTransitionWanted(WantedStatusCanceled, WantedStatusImported) {
		t.Fatal("canceled -> imported should not be allowed")
	}
	if CanTransitionWanted(WantedStatusPending, WantedStatus("bogus")) {
		t.Fatal("transition to bogus status should not be allowed")
	}
}
