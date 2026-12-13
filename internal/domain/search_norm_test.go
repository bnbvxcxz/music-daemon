package domain

import "testing"

func TestFoldSearchText(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Björk", "bjork"},
		{"Tiësto", "tiesto"},
		{"R.E.M.", "rem"},
		{"Don't Stop", "dont stop"},
		{"Sigur Rós - Ágætis byrjun", "sigur ros agætis byrjun"},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := FoldSearchText(tc.in); got != tc.want {
			t.Fatalf("FoldSearchText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
