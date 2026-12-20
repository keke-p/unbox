package charset

import (
	"testing"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
)

func enc(t *testing.T, e encoding.Encoding, s string) []byte {
	t.Helper()
	b, err := e.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatalf("encode %q: %v", s, err)
	}
	return b
}

func TestDecodeDeclared(t *testing.T) {
	text := "株式会社テスト ①②③ ㈱ ～ 請求書"
	cases := []struct {
		name  string
		b     []byte
		label string
	}{
		{"sjis", enc(t, japanese.ShiftJIS, text), "Shift_JIS"},
		{"cp932", enc(t, japanese.ShiftJIS, text), "windows-31j"},
		{"euc", enc(t, japanese.EUCJP, text), "EUC-JP"},
		{"jis", enc(t, japanese.ISO2022JP, text), "ISO-2022-JP"},
		{"utf8", []byte(text), "UTF-8"},
	}
	for _, c := range cases {
		if got := Decode(c.b, c.label); got != text {
			t.Errorf("%s: got %q", c.name, got)
		}
	}
}

func TestGuess(t *testing.T) {
	text := "こんにちは。お知らせです。請求書を送付いたします。"
	cases := []struct {
		name  string
		b     []byte
		label string
	}{
		{"sjis-undeclared", enc(t, japanese.ShiftJIS, text), ""},
		{"euc-undeclared", enc(t, japanese.EUCJP, text), ""},
		{"jis-undeclared", enc(t, japanese.ISO2022JP, text), ""},
		{"utf8-declared-jis", []byte(text), "iso-2022-jp"},               // 宣言違い
		{"sjis-declared-utf8", enc(t, japanese.ShiftJIS, text), "utf-8"}, // 宣言違い
		{"sjis-declared-ascii", enc(t, japanese.ShiftJIS, text), "us-ascii"},
		{"utf8-declared-latin1", []byte(text), "iso-8859-1"},
		{"unknown-label", []byte(text), "x-no-such-charset"},
	}
	for _, c := range cases {
		if got := Decode(c.b, c.label); got != text {
			t.Errorf("%s: got %q", c.name, got)
		}
	}
}

func TestGuessMostlyASCIIWithSJIS(t *testing.T) {
	text := "Dear customer, your invoice number 12345 is attached. Regards, 山田"
	if got := Decode(enc(t, japanese.ShiftJIS, text), ""); got != text {
		t.Errorf("got %q", got)
	}
}

func TestLatin1(t *testing.T) {
	if got := Decode([]byte("caf\xe9"), "iso-8859-1"); got != "café" {
		t.Errorf("got %q", got)
	}
}

func TestUTF8DeclaredSJIS(t *testing.T) {
	// RFC 6532 の生 UTF-8 ヘッダを、本文の charset（Shift_JIS）をヒントにデコードするケース
	for _, s := range []string{"重要なご連絡", "請求書", "ｱﾏｿﾞﾝ"} {
		for _, label := range []string{"Shift_JIS", "EUC-JP"} {
			if got := Decode([]byte(s), label); got != s {
				t.Errorf("Decode(%q, %s) = %q", s, label, got)
			}
		}
	}
}
