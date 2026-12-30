package domain

import "testing"

func TestFoldSearchText(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Björk", "bjork"},
		{"Tiësto", "tiesto"},
		{"WĒNQUÁN", "wenquan"},
		{"R.E.M.", "rem"},
		{"Don't Stop", "dont stop"},
		{"Sigur Rós - Ágætis byrjun", "sigur ros agætis byrjun"},
		{"神曲ぶちage↑mix Zero", "神曲ぶちage mix zero"},
		{"ぱぴぷぺぽ がぎぐげご", "ぱぴぷぺぽ がぎぐげご"},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := FoldSearchText(tc.in); got != tc.want {
			t.Fatalf("FoldSearchText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
