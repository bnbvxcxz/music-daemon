package matcher

import (
	"context"
	"reflect"
	"testing"
)

func TestArtistNamesEquivalentAndAliases(t *testing.T) {
	eqCases := [][2]string{
		{"Hako Yamasaki(山崎ハコ)", "Hako Yamasaki"},
		{"Hako Yamasaki(山崎ハコ)", "山崎ハコ"},
		{"ミドリ (Midori)", "Midori"},
		{"ミドリ (Midori)", "ミドリ"},
		{"Kojima Mayumi", "mayumi kojima"},
		{"Pens+", "PENs+"},
		{"advantage Lucy", "Advantage Lucy"},
		{"ＰＥＮｓ＋", "Pens+"},
		{"Jang Pil-Soon", "Jang Pil Soon"},
	}
	for _, tc := range eqCases {
		if !ArtistNamesEquivalent(tc[0], tc[1]) {
			t.Fatalf("expected %q and %q to be equivalent", tc[0], tc[1])
		}
	}

	idx := NewArtistIdentityIndex([]ArtistAliasRecord{
		{CanonicalName: "Akiko Yano", MBID: "mbid-akiko", Aliases: []string{"矢野顕子"}},
		{CanonicalName: "Jang Pil-Soon", MBID: "mbid-jang", Aliases: []string{"장필순"}},
		{CanonicalName: "Pens+", MBID: "mbid-pens"},
		{CanonicalName: "Advantage Lucy", MBID: ""},
	})
	for _, probe := range []struct {
		in   string
		want string
		mbid string
	}{
		{"矢野顕子", "Akiko Yano", "mbid-akiko"},
		{"Akiko Yano", "Akiko Yano", "mbid-akiko"},
		{"장필순", "Jang Pil-Soon", "mbid-jang"},
		{"PENs+", "Pens+", "mbid-pens"},
		{"advantage Lucy", "Advantage Lucy", ""},
	} {
		gotName, gotMBID, ok := idx.Resolve(probe.in)
		if !ok || gotName != probe.want || gotMBID != probe.mbid {
			t.Fatalf("Resolve(%q) = (%q, %q, %v), want (%q, %q, true)", probe.in, gotName, gotMBID, ok, probe.want, probe.mbid)
		}
	}
}

func TestSplitCreditedArtistsTruthHierarchy(t *testing.T) {
	ctx := context.Background()
	idx := NewArtistIdentityIndex([]ArtistAliasRecord{
		{CanonicalName: "t+pazolite"},
		{CanonicalName: "Pens+"},
		{CanonicalName: "yes, mama ok_"},
		{CanonicalName: "CUBE Co., Ltd"},
		{CanonicalName: "Takeshi Inomata & Sound Limited"},
		{CanonicalName: "Haruomi Hosono"},
		{CanonicalName: "Tatsuro Yamashita"},
		{CanonicalName: "Shiina Ringo"},
		{CanonicalName: "Hikaru Utada"},
	})

	// 1. Structured MB credits or multi-value tags win first.
	if got := SplitCreditedArtists(ctx, "Ignored", []string{"Artist One", "Artist Two"}, nil, idx); !reflect.DeepEqual(got, []string{"Artist One", "Artist Two"}) {
		t.Fatalf("multi-tag split = %v", got)
	}
	if got := SplitCreditedArtists(ctx, "Ignored", nil, []string{"A", "B"}, idx); !reflect.DeepEqual(got, []string{"A", "B"}) {
		t.Fatalf("structured credit split = %v", got)
	}

	// 2. Unambiguous separators always split.
	if got := SplitCreditedArtists(ctx, "Shiina Ringo feat. Hikaru Utada; Midori", nil, nil, idx); !reflect.DeepEqual(got, []string{"Shiina Ringo", "Hikaru Utada", "Midori"}) {
		t.Fatalf("unambiguous split = %v", got)
	}

	// 3. Verified single artists with ambiguous punctuation MUST remain unsplit (NO flat allowlist!).
	for _, single := range []string{"t+pazolite", "PENs+", "yes, mama ok_", "CUBE Co., Ltd", "Takeshi Inomata & Sound Limited"} {
		got := SplitCreditedArtists(ctx, single, nil, nil, idx)
		if len(got) != 1 {
			t.Fatalf("expected single artist %q to remain unsplit, got %v", single, got)
		}
	}

	// 4. Ambiguous separator splits only when unsplit is unknown AND both parts resolve.
	if got := SplitCreditedArtists(ctx, "Haruomi Hosono & Tatsuro Yamashita", nil, nil, idx); !reflect.DeepEqual(got, []string{"Haruomi Hosono", "Tatsuro Yamashita"}) {
		t.Fatalf("verified duo split = %v", got)
	}
}
