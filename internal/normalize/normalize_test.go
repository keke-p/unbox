package normalize

import "testing"

func TestString(t *testing.T) {
	o := Options{}
	cases := []struct{ in, want string }{
		{"ｱﾏｿﾞﾝ", "アマゾン"},
		{"ＡＢＣ", "abc"},
		{"ABC", "abc"},
		{"①㈱", "1(株)"},
		{"請求\n書", "請求書"},                 // 日本語どうしの改行は連結
		{"請求\r\n  書", "請求書"},             // 行頭の字下げ付きでも連結
		{"請求　書", "請求 書"},                 // 全角スペースは空白として残す
		{"hello\nworld", "hello world"},  // 英語は空白に
		{"見積\nabc", "見積 abc"},            // 日本語と英字の間は空白
		{"  a \t\t b  ", "a b"},          // 前後の空白は落とす
		{"zero\u200bwidth", "zerowidth"}, // ゼロ幅文字は除く
		{"Ｉｎｖｏｉｃｅ", "invoice"},
	}
	for _, c := range cases {
		if got := o.String(c.in); got != c.want {
			t.Errorf("String(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFoldKana(t *testing.T) {
	o := Options{FoldKana: true}
	if got, want := o.String("アマゾン"), o.String("あまぞん"); got != want {
		t.Errorf("FoldKana: %q != %q", got, want)
	}
	if got, want := o.String("ｱﾏｿﾞﾝ"), "あまぞん"; got != want {
		t.Errorf("FoldKana halfwidth: %q != %q", got, want)
	}
	if o.Version() == (Options{}).Version() {
		t.Error("Version must differ by FoldKana")
	}
}
