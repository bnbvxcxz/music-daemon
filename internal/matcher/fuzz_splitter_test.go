package matcher

import (
	"context"
	"testing"
)

func FuzzSplitAndCrossScript(f *testing.F) {
	f.Add("Artist A feat. Artist B & Artist C")
	f.Add("ハイスイノナサ / ＦｕｌｌＷｉｄｔｈ　Ａｒｔｉｓｔ！")
	f.Add("米津玄師 × 菅田将暉")
	f.Add("")

	idx := NewArtistIdentityIndex(nil)
	idx.Register("Artist A", "11111111-1111-4111-8111-111111111111")
	ctx := context.Background()

	f.Fuzz(func(_ *testing.T, input string) {
		if len(input) > 4096 {
			return
		}
		_ = CrossScriptArtistKey(input)
		_ = NormalizeText(input)
		_ = SplitCreditedArtists(ctx, input, nil, nil, idx)
	})
}
