// Package mailview はメールを画面に出すための形にする。
//
// HTML メールは次の順で安全にする（SPEC 7章）：
//  1. x/net/html で解析し、画像の参照を書き換える。cid: の添付画像は data: URI に埋め込み、
//     外部の画像（http/https）は取り除いて数える（自宅の IP をトラッカーに漏らさないため）。
//  2. bluemonday でサニタイズする（スクリプト・イベント属性・フォームなどを除く）。
//  3. 画面側で、sandbox 付きの iframe と厳しい CSP（外部リソース禁止）の下で表示する。
//
// 埋め込みを data: URI にするのは、sandbox の iframe（不透明なオリジン）からのリクエストには
// SameSite の Cookie が付かず、認証付きの URL から画像を読めないため。iframe から外へは何も取りに行かない。
package mailview

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"mime"
	"strings"
	"time"

	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"unbox/internal/mailparse"
)

// 埋め込む画像の上限
const (
	maxInlineImage = 5 << 20
	maxInlineTotal = 20 << 20
)

// Attachment は添付ファイル1つ。Index は mailparse.Message.Parts の添字。
type Attachment struct {
	Index int
	Name  string
	Type  string
	Size  int
}

// View は画面に出す情報。
type View struct {
	Subject     string
	From        string
	To          string
	Cc          string
	ReplyTo     string
	Date        time.Time
	Text        string // テキスト表示用の本文
	HasHTML     bool
	Attachments []Attachment
	Msg         *mailparse.Message
}

// Build は生のメールから View を作る。
func Build(raw []byte) *View {
	m := mailparse.Parse(raw)
	v := &View{
		Subject: m.Subject,
		From:    m.From,
		To:      m.To,
		Cc:      m.Cc,
		ReplyTo: mailparse.DecodeHeader(m.Header.GetBytes("Reply-To"), ""),
		Date:    m.Date,
		Msg:     m,
	}
	var texts []string
	for _, p := range m.Parts {
		if p.IsText && p.ContentType == "text/html" {
			v.HasHTML = true
		}
		if p.IsText && p.ContentType != "text/html" {
			texts = append(texts, strings.TrimRight(p.Text, "\r\n "))
		}
	}
	if len(texts) == 0 {
		texts = m.HTMLText
	}
	v.Text = strings.ReplaceAll(strings.Join(texts, "\n\n――――――――\n\n"), "\r\n", "\n")

	for i, p := range m.Parts {
		if !p.IsAttach {
			continue
		}
		name := p.Filename
		if name == "" {
			name = fmt.Sprintf("attachment-%d%s", i+1, extFor(p.ContentType))
		}
		v.Attachments = append(v.Attachments, Attachment{Index: i, Name: name, Type: p.ContentType, Size: len(p.Data)})
	}
	return v
}

func extFor(ct string) string {
	if exts, _ := mime.ExtensionsByType(ct); len(exts) > 0 {
		return exts[0]
	}
	return ""
}

// Part は添字の添付ファイルを返す。添付でなければ nil。
func (v *View) Part(index int) *mailparse.Part {
	if index < 0 || index >= len(v.Msg.Parts) || !v.Msg.Parts[index].IsAttach {
		return nil
	}
	return v.Msg.Parts[index]
}

// SafeHTML は表示用に安全にした HTML 本文と、ブロックした外部画像の数を返す。HTML が無ければ空。
func (v *View) SafeHTML() (string, int) { return v.SafeHTMLWith(false) }

// SafeHTMLWith は SafeHTML と同じ。remoteImages が true なら、外部の画像（http/https）を残す。
// 利用者がそのメールで明示的に解除したときだけ使う（画像はブラウザが直接取りに行き、送信者に閲覧と IP が伝わる）。
func (v *View) SafeHTMLWith(remoteImages bool) (string, int) {
	var src strings.Builder
	cids := map[string]*mailparse.Part{}
	for _, p := range v.Msg.Parts {
		if p.IsText && p.ContentType == "text/html" {
			src.WriteString(p.Text)
			src.WriteByte('\n')
		}
		if p.ContentID != "" {
			cids[strings.ToLower(p.ContentID)] = p
		}
	}
	if src.Len() == 0 {
		return "", 0
	}
	rewritten, blocked := rewriteResources(src.String(), cids, remoteImages)
	return policy().Sanitize(rewritten), blocked
}

// rewriteResources は画像の参照を書き換える。remote が true なら http/https の外部画像は残す（数えない）。
func rewriteResources(src string, cids map[string]*mailparse.Part, remote bool) (string, int) {
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		return "", 0
	}
	blocked := 0
	total := 0
	inline := func(ref string) (string, bool) {
		if !strings.HasPrefix(strings.ToLower(ref), "cid:") {
			return "", false
		}
		id := strings.ToLower(strings.Trim(strings.TrimSpace(ref[4:]), "<>"))
		p := cids[id]
		if p == nil || !strings.HasPrefix(p.ContentType, "image/") || len(p.Data) > maxInlineImage || total+len(p.Data) > maxInlineTotal {
			return "", false
		}
		ct := p.ContentType
		if ct == "image/svg+xml" {
			return "", false // SVG はスクリプトを含みうるので埋め込まない
		}
		total += len(p.Data)
		return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(p.Data), true
	}
	isExternal := func(ref string) bool {
		r := strings.ToLower(strings.TrimSpace(ref))
		return r != "" && !strings.HasPrefix(r, "cid:") && !strings.HasPrefix(r, "data:")
	}
	// remoteURL は残してよい外部画像の URL を返す。http/https だけ（// で始まるものは https にする）。
	remoteURL := func(ref string) (string, bool) {
		r := strings.TrimSpace(ref)
		l := strings.ToLower(r)
		switch {
		case !remote:
			return "", false
		case strings.HasPrefix(l, "https://"), strings.HasPrefix(l, "http://"):
			return r, true
		case strings.HasPrefix(l, "//"):
			return "https:" + r, true
		}
		return "", false
	}

	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			attrs := n.Attr[:0]
			for _, a := range n.Attr {
				key := strings.ToLower(a.Key)
				switch {
				case (n.DataAtom == atom.Img && key == "src") || key == "background":
					if d, ok := inline(a.Val); ok {
						a.Val = d
					} else if u, ok := remoteURL(a.Val); ok {
						a.Val = u
					} else if isExternal(a.Val) {
						blocked++
						continue
					} else if !strings.HasPrefix(strings.ToLower(a.Val), "data:image/") {
						continue
					}
				case key == "srcset": // 解除しても使わない（src で足りる。中の URL を1つずつ確かめずに済む）
					if isExternal(a.Val) && !remote {
						blocked++
					}
					continue
				}
				attrs = append(attrs, a)
			}
			n.Attr = attrs
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	// body の中身だけを取り出す（head の style は残す）
	var buf bytes.Buffer
	var emit func(n *html.Node)
	emit = func(n *html.Node) {
		switch {
		case n.Type == html.ElementNode && (n.DataAtom == atom.Html || n.DataAtom == atom.Head || n.DataAtom == atom.Body):
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				emit(c)
			}
		case n.Type == html.ElementNode && (n.DataAtom == atom.Title || n.DataAtom == atom.Meta || n.DataAtom == atom.Link || n.DataAtom == atom.Base):
			// 不要
		default:
			html.Render(&buf, n)
		}
	}
	for c := doc.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			emit(c)
		}
	}
	return buf.String(), blocked
}

// policy はメール用のサニタイズ規則。表示の崩れを抑えるため、表やインラインのスタイルは残す。
// スタイル経由の外部読み込みは、表示側の CSP（img-src data: のみ。画像を解除したときは http/https の画像だけ）で止める。
func policy() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowDataURIImages()
	p.AllowElements("font", "center", "style", "span", "div", "section", "article", "header", "footer", "main", "nav")
	p.AllowAttrs("style", "class", "align", "valign", "bgcolor", "color", "width", "height", "border",
		"cellpadding", "cellspacing", "face", "size", "dir", "background").Globally()
	p.AllowUnsafe(true) // <style> の中身を残す（スクリプトは許可していないので残らない）
	p.AddTargetBlankToFullyQualifiedLinks(true)
	p.RequireNoReferrerOnLinks(true)
	p.RequireNoFollowOnLinks(true)
	return p
}

// FrameDocument は iframe に入れる文書を作る。
func FrameDocument(body string) string {
	return `<!DOCTYPE html><html><head><meta charset="utf-8">` +
		`<meta name="referrer" content="no-referrer">` +
		`<base target="_blank">` +
		`<style>html,body{margin:0;padding:8px;font-family:sans-serif;word-wrap:break-word;overflow-wrap:anywhere}` +
		`img{max-width:100%;height:auto}table{max-width:100%}</style>` +
		`</head><body>` + body + `</body></html>`
}
