// Package charset はメールに現れる文字コードを UTF-8 に変換する。
//
// 方針：
//   - Shift_JIS 系はすべて CP932（Windows-31J）として扱い、機種依存文字を落とさない。
//     x/text の japanese.ShiftJIS は WHATWG 仕様で、実体は CP932 相当。
//   - ISO-2022-JP / EUC-JP も x/text（WHATWG の jis0208 表＝NEC 13区・IBM 拡張を含む）で変換する。
//   - 宣言がない・宣言と中身が食い違うときは推定してフォールバックする。
package charset

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/ianaindex"
	"golang.org/x/text/encoding/japanese"
)

// Decode は label で宣言された文字コードの b を UTF-8 に変換する。
// label が空・未知・明らかに誤りの場合は推定する。結果は常に正しい UTF-8 になる。
func Decode(b []byte, label string) string {
	if len(b) == 0 {
		return ""
	}
	label = canonicalLabel(label)

	switch label {
	case "", "us-ascii", "ascii", "unknown-8bit", "x-unknown", "8bit", "default":
		return Guess(b)
	case "utf-8", "utf8":
		if utf8.Valid(b) {
			return string(b)
		}
		return Guess(b)
	case "iso-2022-jp":
		// 宣言が JIS でも 8bit の生バイトが入っていたら、実体は別の文字コード。
		if hasHighBytes(b) {
			return Guess(b)
		}
		return decodeWith(japanese.ISO2022JP, b)
	case "shift_jis", "euc-jp":
		// 日本語の SJIS / EUC のバイト列が偶然 UTF-8 として正しくなることはまずない。
		// UTF-8 として正しければ、宣言違い（UTF-8 の本文や RFC 6532 の生ヘッダ）とみなす。
		if hasHighBytes(b) && utf8.Valid(b) {
			return string(b)
		}
		if label == "shift_jis" {
			return decodeWith(japanese.ShiftJIS, b)
		}
		return decodeWith(japanese.EUCJP, b)
	}

	enc := lookup(label)
	if enc == nil {
		return Guess(b)
	}
	// 1バイト系の宣言（iso-8859-1 など）で中身が UTF-8 / 日本語というケースが多い。
	if utf8.Valid(b) && hasHighBytes(b) && isSingleByteLabel(label) {
		return string(b)
	}
	return decodeWith(enc, b)
}

// canonicalLabel は宣言された文字コード名を、扱いを決めるための名前にそろえる。
func canonicalLabel(label string) string {
	l := strings.ToLower(strings.TrimSpace(label))
	l = strings.Trim(l, `"'`)
	switch l {
	case "shift_jis", "shift-jis", "sjis", "x-sjis", "s-jis", "shiftjis", "ms_kanji", "csshiftjis",
		"windows-31j", "cp932", "ms932", "x-ms-cp932", "ibm-943", "windows-932", "cswindows31j":
		return "shift_jis"
	case "iso-2022-jp", "iso2022jp", "csiso2022jp", "iso-2022-jp-1", "iso-2022-jp-2", "iso-2022-jp-3",
		"iso-2022-jp-ms", "iso-2022-jp-2004", "cp50220", "cp50221", "cp50222", "x-iso-2022-jp", "jis":
		return "iso-2022-jp"
	case "euc-jp", "eucjp", "x-euc-jp", "cseucpkdfmtjapanese", "x-eucjp", "euc-jp-ms", "eucjp-ms", "cp51932", "euc-jis-2004":
		return "euc-jp"
	case "utf-8", "utf8", "unicode-1-1-utf-8", "x-unicode20utf8":
		return "utf-8"
	}
	return l
}

func lookup(label string) encoding.Encoding {
	if e, err := htmlindex.Get(label); err == nil && e != nil {
		return e
	}
	if e, err := ianaindex.MIME.Encoding(label); err == nil && e != nil {
		return e
	}
	if e, err := ianaindex.IANA.Encoding(label); err == nil && e != nil {
		return e
	}
	return nil
}

func isSingleByteLabel(label string) bool {
	return strings.HasPrefix(label, "iso-8859") || strings.HasPrefix(label, "windows-125") ||
		strings.HasPrefix(label, "latin") || label == "cp1252" || label == "koi8-r"
}

func hasHighBytes(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return true
		}
	}
	return false
}

func decodeWith(enc encoding.Encoding, b []byte) string {
	s, _ := tryDecode(enc, b)
	return s
}

// tryDecode は変換結果と、置換文字（U+FFFD）になった数を返す。
func tryDecode(enc encoding.Encoding, b []byte) (string, int) {
	out, err := enc.NewDecoder().Bytes(b)
	if err != nil {
		// x/text のデコーダは通常エラーを返さず置換文字にするが、念のため。
		out = bytes.ToValidUTF8(out, []byte("\uFFFD"))
	}
	if !utf8.Valid(out) {
		out = bytes.ToValidUTF8(out, []byte("\uFFFD"))
	}
	bad := bytes.Count(out, []byte("\uFFFD")) - bytes.Count(b, []byte("\uFFFD"))
	if bad < 0 {
		bad = 0
	}
	return string(out), bad
}

// Guess は文字コードが分からないバイト列を推定して UTF-8 にする。
//
// 順に：UTF-8 として正しければ UTF-8 → ESC シーケンスがあれば ISO-2022-JP →
// ほぼ UTF-8（マルチバイト文字を含み、壊れたバイトがごく少数）なら UTF-8 →
// CP932 と EUC-JP の両方で変換し、変換エラーが少なく日本語らしい方 → どちらもダメなら Windows-1252。
func Guess(b []byte) string {
	if bytes.Contains(b, []byte("\x1b$B")) || bytes.Contains(b, []byte("\x1b$@")) || bytes.Contains(b, []byte("\x1b(I")) {
		if s, bad := tryDecode(japanese.ISO2022JP, b); bad == 0 || !hasHighBytes(b) {
			return s
		}
	}
	if utf8.Valid(b) {
		return string(b)
	}
	u8Bad, u8Multi := utf8Stats(b)
	if u8Multi > 0 && u8Bad <= 1+len(b)/2000 && u8Bad*4 < u8Multi {
		return strings.ToValidUTF8(string(b), "\uFFFD")
	}

	sj, sjBad := tryDecode(japanese.ShiftJIS, b)
	eu, euBad := tryDecode(japanese.EUCJP, b)
	sjScore := japaneseScore(sj) - 4*sjBad
	euScore := japaneseScore(eu) - 4*euBad

	best, bestBad, bestScore := sj, sjBad, sjScore
	if euScore > sjScore {
		best, bestBad, bestScore = eu, euBad, euScore
	}
	if bestBad == 0 || bestScore > 0 {
		return best
	}
	if u8Multi > u8Bad {
		return strings.ToValidUTF8(string(b), "\uFFFD")
	}
	return decodeWith(lookup("windows-1252"), b)
}

// utf8Stats は UTF-8 として読んだときの、壊れたバイトの数と正しいマルチバイト文字の数を返す。
func utf8Stats(b []byte) (bad, multi int) {
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size <= 1 {
			bad++
			i++
			continue
		}
		if size > 1 {
			multi++
		}
		i += size
	}
	return
}

// japaneseScore はひらがな・カタカナ・常用的な漢字の数から日本語らしさを数える。
// 半角カナや外字領域・まれな文字は減点する（SJIS と EUC の取り違えで出やすい）。
func japaneseScore(s string) int {
	score := 0
	for _, r := range s {
		switch {
		case r >= 'ぁ' && r <= 'ん':
			score += 2
		case r >= 'ァ' && r <= 'ヶ', r == 'ー', r == '、', r == '。', r == '「', r == '」':
			score += 2
		case r >= 0x4E00 && r <= 0x9FFF:
			score++
		case r >= 0xFF61 && r <= 0xFF9F: // 半角カナ
			score--
		case r >= 0xE000 && r <= 0xF8FF: // 私用領域
			score -= 2
		}
	}
	return score
}
