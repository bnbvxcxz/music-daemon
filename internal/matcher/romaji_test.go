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
	if got := CrossScriptArtistKey("전자양"); got != "jeonjayang" {
		t.Fatalf("CrossScriptArtistKey(전자양) = %q, want jeonjayang", got)
	}
	if got := CrossScriptArtistKey("장필순"); got != "jangpilsoon" && got != "jangpilsun" {
		t.Fatalf("CrossScriptArtistKey(장필순) = %q", got)
	}
}
