// Package normalize は索引時と検索時の両方にかける文字列の正規化を提供する。
//
// 索引と検索で必ず同じ Options を使うこと。Options を変えたら全件の再索引が必要になる
// （index パッケージは Options.Version() を DB に保存して不一致を検出する）。
package normalize

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Options は正規化の挙動を切り替える。
type Options struct {
	// FoldKana が true なら、カタカナをひらがなに寄せる（アマゾン と あまぞん を同一視）。
	FoldKana bool
}

// algorithmVersion は正規化の処理内容を変えたら上げる。
const algorithmVersion = "3"

// Version は索引の互換性判定に使う識別子を返す。
func (o Options) Version() string {
	v := "v" + algorithmVersion
	if o.FoldKana {
		v += "+kana"
	}
	return v
}

// String は s を正規化する。
//
//   - Unicode NFKC（全角英数・半角カナ・合字・丸数字などを統一）
//   - 小文字化
//   - 空白類（全角スペース・タブ・改行を含む）の連続を半角スペース1つにまとめる
//   - ただし、日本語の文字どうしに挟まれた改行は取り除く（ハードラップで語が分断されるのを防ぐ）
//   - 制御文字・ゼロ幅文字の除去
//   - （FoldKana のとき）カタカナ→ひらがな
func (o Options) String(s string) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	s = norm.NFKC.String(s)

	var b strings.Builder
	b.Grow(len(s))

	// 直前に出力した非空白文字と、保留中の空白の情報
	var prev rune = -1
	pendingSpace := false
	pendingNewline := false

	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || r == '\v' || r == '\f':
			pendingNewline = true
			continue
		case unicode.IsSpace(r):
			pendingSpace = true
			continue
		case isInvisible(r):
			continue
		}

		r = unicode.ToLower(r)
		if o.FoldKana {
			r = foldKana(r)
		}

		if prev >= 0 && (pendingSpace || pendingNewline) {
			// 改行（前後の字下げを含む）で区切られた日本語どうしは連結する。それ以外は空白1つ。
			if !(pendingNewline && isCJK(prev) && isCJK(r)) {
				b.WriteByte(' ')
			}
		}
		pendingSpace, pendingNewline = false, false
		b.WriteRune(r)
		prev = r
	}
	return b.String()
}

// isInvisible は索引に不要な制御文字・ゼロ幅文字を判定する。
func isInvisible(r rune) bool {
	switch r {
	case '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff', '\u00ad':
		return true
	}
	return unicode.IsControl(r)
}

// foldKana はカタカナ（ァ〜ヶ）を対応するひらがなに変換する。
// NFKC 後なので半角カナはすでに全角になっている。ヷ〜ヺ や 長音記号はそのまま。
func foldKana(r rune) rune {
	if r >= 'ァ' && r <= 'ヶ' {
		return r - ('ァ' - 'ぁ')
	}
	if r == 'ヽ' || r == 'ヾ' {
		return r - ('ヽ' - 'ゝ')
	}
	return r
}

// isCJK は日本語（漢字・かな・全角記号）として扱う文字かを返す。
// 改行を挟んで連結するかどうかの判定に使う。
func isCJK(r rune) bool {
	switch {
	case r >= 0x3000 && r <= 0x30FF: // CJK 記号・句読点、ひらがな、カタカナ
		return true
	case r >= 0x31F0 && r <= 0x31FF: // カタカナ拡張
		return true
	case r >= 0x3400 && r <= 0x4DBF: // CJK 統合漢字拡張A
		return true
	case r >= 0x4E00 && r <= 0x9FFF: // CJK 統合漢字
		return true
	case r >= 0xF900 && r <= 0xFAFF: // CJK 互換漢字
		return true
	case r >= 0xFF01 && r <= 0xFF60: // 全角形（NFKC 後はほぼ残らない）
		return true
	case r >= 0x20000 && r <= 0x3FFFF: // 拡張B以降
		return true
	}
	return false
}

// RuneLen は正規化済み文字列の文字数を返す（trigram で引けるかの判定用）。
func RuneLen(s string) int { return utf8.RuneCountInString(s) }
