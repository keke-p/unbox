package mailparse

import (
	"bytes"
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var metaCharset = regexp.MustCompile(`(?i)<meta[^>]+charset\s*=\s*["']?\s*([A-Za-z0-9_\-:.]+)`)

// sniffHTMLCharset は HTML 内の <meta charset> / http-equiv の宣言を返す。
func sniffHTMLCharset(b []byte) string {
	head := b
	if len(head) > 4096 {
		head = head[:4096]
	}
	if m := metaCharset.FindSubmatch(head); m != nil {
		return string(m[1])
	}
	return ""
}

// skipContent は中身をテキストとして扱わない要素。
var skipContent = map[atom.Atom]bool{
	atom.Script: true, atom.Style: true, atom.Head: true, atom.Title: true,
	atom.Noscript: true, atom.Template: true, atom.Object: true, atom.Iframe: true,
}

// blockElements は前後で改行を入れる要素。
var blockElements = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.Br: true, atom.Tr: true, atom.Li: true,
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true,
	atom.Table: true, atom.Ul: true, atom.Ol: true, atom.Blockquote: true, atom.Pre: true,
	atom.Hr: true, atom.Section: true, atom.Article: true, atom.Header: true, atom.Footer: true,
	atom.Dt: true, atom.Dd: true, atom.Dl: true, atom.Center: true, atom.Address: true,
	atom.Form: true, atom.Fieldset: true, atom.Body: true, atom.Html: true,
}

// cellElements は前後に空白を入れる要素（表のセルなど、隣のテキストとくっつかないように）。
var cellElements = map[atom.Atom]bool{
	atom.Td: true, atom.Th: true,
}

// altElements は alt 属性の文字を本文に入れる要素。
var altElements = map[atom.Atom]bool{
	atom.Img: true, atom.Area: true, atom.Input: true,
}

// attrValue は今のタグの属性 key の値（文字実体参照はデコード済み）を返す。
func attrValue(z *html.Tokenizer, key string) string {
	for {
		k, v, more := z.TagAttr()
		if string(k) == key {
			return string(v)
		}
		if !more {
			return ""
		}
	}
}

// HTMLToText は HTML からテキストを取り出す。タグ・スクリプト・スタイル・コメントは除く。
// 画像などの alt 属性の文字は本文に入れる。
// 文字実体参照はデコードする。入力は UTF-8 に変換済みであること。
func HTMLToText(src string) string {
	z := html.NewTokenizer(strings.NewReader(src))
	var b bytes.Buffer
	skipDepth := 0
	var skipStack []atom.Atom
	newline := func() {
		if b.Len() > 0 && b.Bytes()[b.Len()-1] != '\n' {
			b.WriteByte('\n')
		}
	}
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return strings.TrimSpace(b.String())
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			a := atom.Lookup(name)
			if a == atom.Body {
				// </head> が無い壊れた HTML でも本文を落とさない
				skipDepth, skipStack = 0, skipStack[:0]
			}
			if skipContent[a] && tt == html.StartTagToken {
				skipDepth++
				skipStack = append(skipStack, a)
				continue
			}
			if blockElements[a] {
				newline()
			} else if cellElements[a] {
				b.WriteByte(' ')
			}
			// 画像の代わりの文字（alt）は本文として扱う。画像だけでできたメールマガジンでは、
			// 価格や案内がここにしかないことが多い。
			if hasAttr && skipDepth == 0 && altElements[a] {
				if alt := strings.TrimSpace(attrValue(z, "alt")); alt != "" {
					b.WriteByte(' ')
					b.WriteString(alt)
					b.WriteByte(' ')
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			a := atom.Lookup(name)
			if skipDepth > 0 && len(skipStack) > 0 && skipStack[len(skipStack)-1] == a {
				skipStack = skipStack[:len(skipStack)-1]
				skipDepth--
				continue
			}
			if blockElements[a] {
				newline()
			} else if cellElements[a] {
				b.WriteByte(' ')
			}
		case html.TextToken:
			if skipDepth > 0 {
				continue
			}
			b.Write(z.Text())
		}
	}
}
