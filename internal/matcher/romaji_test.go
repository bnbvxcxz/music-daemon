package matcher

import "testing"

func TestCrossScriptArtistKey(t *testing.T) {
	k1 := CrossScriptArtistKey("ハイスイノナサ")
	k2 := CrossScriptArtistKey("haisuinonasa")
	if k1 == "" || k1 != k2 {
		t.Fatalf("CrossScriptArtistKey mismatch: %q vs %q", k1, k2)
	}
	if got := CrossScriptArtistKey("ＦｕｌｌＷｉｄｔｈ　Ａｒｔｉｓｔ！"); got != "fullwidthartist" {
		t.Fatalf("CrossScriptArtistKey NFKC = %q, want fullwidthartist", got)
	}
}
