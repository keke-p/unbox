package index

import (
	"sort"
	"strings"
)

// 3文字未満の検索語（「円」「見積」など）は trigram で引けない。
// そこで、各メールに現れる「1文字」と「連続する2文字」を重複なしで集め、
// ASCII のトークンに変換して別の FTS5 表（grams）に入れる。
//
//	1文字  → "u" + コードポイントの base36（4桁固定）   例: 円 → "u0xn6"
//	2文字  → "b" + 1文字目 + 2文字目（各4桁）
//
// 検索はトークンの完全一致なので、本文を走査せずに正確な結果が得られる。
// 空白を含む組は入れない（正規化後の検索語の先頭・末尾に空白は来ないため）。

const gramWidth = 4 // 36^4 = 1,679,616 > U+10FFFF

func encRune(b *strings.Builder, r rune) {
	var buf [gramWidth]byte
	v := int(r)
	for i := gramWidth - 1; i >= 0; i-- {
		d := v % 36
		if d < 10 {
			buf[i] = byte('0' + d)
		} else {
			buf[i] = byte('a' + d - 10)
		}
		v /= 36
	}
	b.Write(buf[:])
}

// gramToken は 1〜2 文字の正規化済み検索語をトークンにする。
func gramToken(term string) string {
	rs := []rune(term)
	var b strings.Builder
	switch len(rs) {
	case 1:
		b.WriteByte('u')
		encRune(&b, rs[0])
	case 2:
		b.WriteByte('b')
		encRune(&b, rs[0])
		encRune(&b, rs[1])
	default:
		return ""
	}
	return b.String()
}

// gramTokens は正規化済みテキストの 1文字・2文字グラムを、重複なしの空白区切りトークン列にする。
// 並びを固定しておく（同じ入力から同じ出力）。
func gramTokens(s string) string {
	if s == "" {
		return ""
	}
	uni := map[rune]struct{}{}
	bi := map[[2]rune]struct{}{}
	prev := rune(-1)
	for _, r := range s {
		if r == ' ' {
			prev = -1
			continue
		}
		uni[r] = struct{}{}
		if prev >= 0 {
			bi[[2]rune{prev, r}] = struct{}{}
		}
		prev = r
	}
	us := make([]rune, 0, len(uni))
	for r := range uni {
		us = append(us, r)
	}
	sort.Slice(us, func(i, j int) bool { return us[i] < us[j] })
	bs := make([][2]rune, 0, len(bi))
	for p := range bi {
		bs = append(bs, p)
	}
	sort.Slice(bs, func(i, j int) bool {
		if bs[i][0] != bs[j][0] {
			return bs[i][0] < bs[j][0]
		}
		return bs[i][1] < bs[j][1]
	})

	var b strings.Builder
	b.Grow((len(us)*(1+gramWidth) + len(bs)*(1+2*gramWidth)) + len(us) + len(bs))
	for _, r := range us {
		b.WriteByte('u')
		encRune(&b, r)
		b.WriteByte(' ')
	}
	for _, p := range bs {
		b.WriteByte('b')
		encRune(&b, p[0])
		encRune(&b, p[1])
		b.WriteByte(' ')
	}
	return b.String()
}
