package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type releaseCreditBackend struct {
	fakeWebBackend
	detail ReleaseDetailView
}

func (b *releaseCreditBackend) GetReleaseDetail(context.Context, string) (ReleaseDetailView, error) {
	return b.detail, nil
}

func (b *releaseCreditBackend) GetReleaseGroupDetail(context.Context, string, string) (ReleaseDetailView, error) {
	return b.detail, nil
}

func TestSplitArtistCreditPartsFallbackAndStructured(t *testing.T) {
	parts := splitArtistCreditParts("Talib Kweli & Madlib feat. Consequence", "11111111-1111-4111-8111-111111111111", nil)
	if len(parts) != 3 {
		t.Fatalf("len(parts) = %d, want 3: %#v", len(parts), parts)
	}
	if parts[0].Name != "Talib Kweli" || parts[0].ArtistMBID != "11111111-1111-4111-8111-111111111111" || parts[0].JoinPhrase != " & " {
		t.Fatalf("parts[0] = %#v", parts[0])
	}
	if parts[1].Name != "Madlib" || parts[1].ArtistMBID != "" || parts[1].JoinPhrase != " feat. " {
		t.Fatalf("parts[1] = %#v", parts[1])
	}
	if parts[2].Name != "Consequence" || parts[2].ArtistMBID != "" || parts[2].JoinPhrase != "" {
		t.Fatalf("parts[2] = %#v", parts[2])
	}

	first := firstArtistCreditPart("Talib Kweli & Madlib", "11111111-1111-4111-8111-111111111111", nil)
	if first.Name != "Talib Kweli" || first.ArtistMBID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("firstArtistCreditPart = %#v", first)
	}
}

func TestReleaseDetailSplitsArtistLinksAndFixesBackButton(t *testing.T) {
	const talibID = "11111111-1111-4111-8111-111111111111"
	const relID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	be := &releaseCreditBackend{
		detail: ReleaseDetailView{
			Release: domain.Release{
				MBID:         relID,
				Title:        "Liberation",
				ArtistCredit: "Talib Kweli & Madlib feat. Consequence",
				ArtistMBIDs:  []string{talibID},
			},
			Tracks: []TrackRow{
				{
					DiscNumber:   1,
					TrackNumber:  1,
					Title:        "The Show",
					ArtistCredit: "Talib Kweli & Madlib feat. Consequence",
					Owned:        true,
					ID:           101,
				},
			},
		},
	}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/releases/mbz/"+relID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<a class="btn" href="/artists/mbz/` + talibID + `">← Talib Kweli</a>`,
		`href="/artists/mbz/` + talibID + `"`,
		`>Talib Kweli</a> &amp; <a`,
		`>Madlib</a> feat. <a`,
		`>Consequence</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in release detail HTML", want)
		}
	}
}
