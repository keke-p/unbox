// Package diag は検索の取りこぼしを調べる。
//
// 索引に使ったのと同じ解析をやり直し、さらに「緩い」探し方（HTML をタグごと、空白を除いて、
// 添付のテキストも含めて）で検索語を探す。緩い探し方では見つかるのに検索で当たらなかった
// メールを、原因の分類と該当箇所つきで報告する。
//
// Dovecot で取った Message-ID の一覧（-expect）を渡すと、その一覧のうち当たらなかったものを調べる。
//
// 出力にはメールの一部が含まれる。オーナーが手元で使うためのもので、ログには残さないこと。
package diag

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"unbox/internal/index"
	"unbox/internal/mailparse"
)

// 分類
const (
	CatIndexedNotHit = "索引にあるのに当たらない（検索の不具合、または本文の上限で切り詰め）"
	CatHTMLMarkup    = "HTML のタグ・属性・URL・スタイルの中だけにある（本文としては正しく除外）"
	CatWhitespace    = "空白・改行で分断されている"
	CatAttachment    = "添付ファイル（テキスト）の中だけにある"
	CatHeaderOnly    = "本文ではなくヘッダにある"
	CatNotFound      = "解析し直しても見つからない（文字コード推定の失敗など）"
	CatNotIndexed    = "索引にない（フォルダ除外・未同期・Message-ID の違い）"
)

// Miss は取りこぼし1件。
type Miss struct {
	Ref      index.MessageRef
	Category string
	Snippet  string
}

// Report は診断結果。
type Report struct {
	Hits     int
	Scanned  int
	Misses   []Miss
	ByCat    map[string]int
	Expected int // -expect のときの件数
}

// Options は診断の設定。
type Options struct {
	Root     string
	Field    string // body / from / to / subject / filename / any
	Term     string
	Exclude  []string
	Expect   []string // Message-ID の一覧（<...> 付き）。空なら全メールを走査
	Workers  int
	MaxShown int
}

// Run は診断する。
func Run(ctx context.Context, db *index.DB, opt Options) (*Report, error) {
	if opt.Workers < 1 {
		opt.Workers = 4
	}
	q := &index.Query{Terms: []index.Term{{Field: fieldOf(opt.Field), Text: opt.Term}}}
	hits, err := db.MatchIDs(ctx, q, index.SearchOptions{DefaultExclude: opt.Exclude})
	if err != nil {
		return nil, err
	}
	rep := &Report{Hits: len(hits), ByCat: map[string]int{}}

	all, err := db.Messages(ctx, opt.Exclude)
	if err != nil {
		return nil, err
	}

	var targets []index.MessageRef
	if len(opt.Expect) > 0 {
		rep.Expected = len(opt.Expect)
		byMsgID := map[string][]index.MessageRef{}
		for _, r := range all {
			byMsgID[r.MessageID] = append(byMsgID[r.MessageID], r)
		}
		for _, mid := range opt.Expect {
			refs := byMsgID[mid]
			if len(refs) == 0 {
				rep.Misses = append(rep.Misses, Miss{Ref: index.MessageRef{MessageID: mid}, Category: CatNotIndexed})
				rep.ByCat[CatNotIndexed]++
				continue
			}
			hit := false
			for _, r := range refs {
				if hits[r.ID] {
					hit = true
				}
			}
			if !hit {
				targets = append(targets, refs[0])
			}
		}
	} else {
		for _, r := range all {
			if !hits[r.ID] {
				targets = append(targets, r)
			}
		}
	}

	needle := db.Normalize(opt.Term)
	type result struct {
		miss  Miss
		found bool
	}
	jobs := make(chan index.MessageRef)
	results := make(chan result, 64)
	var wg sync.WaitGroup
	for i := 0; i < opt.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range jobs {
				cat, snip, found := classify(db, opt.Root, r, opt.Field, needle, len(opt.Expect) > 0)
				results <- result{Miss{Ref: r, Category: cat, Snippet: snip}, found}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, r := range targets {
			if ctx.Err() != nil {
				return
			}
			jobs <- r
		}
	}()
	go func() { wg.Wait(); close(results) }()

	for res := range results {
		rep.Scanned++
		if !res.found {
			continue
		}
		rep.ByCat[res.miss.Category]++
		rep.Misses = append(rep.Misses, res.miss)
	}
	sort.Slice(rep.Misses, func(i, j int) bool {
		if rep.Misses[i].Category != rep.Misses[j].Category {
			return rep.Misses[i].Category < rep.Misses[j].Category
		}
		return rep.Misses[i].Ref.ID < rep.Misses[j].Ref.ID
	})
	return rep, ctx.Err()
}

func fieldOf(f string) string {
	switch f {
	case "any", "all", "text":
		return ""
	}
	return f
}

// classify は1通を解析し直して、検索語がどこにあるかを調べる。
// expectMode が false のときは、緩い探し方でも見つからなければ found=false（取りこぼしではない）。
func classify(db *index.DB, root string, r index.MessageRef, field, needle string, expectMode bool) (string, string, bool) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(r.Path)))
	if err != nil {
		if expectMode {
			return CatNotIndexed, "", true
		}
		return "", "", false
	}
	m := mailparse.Parse(raw)
	n := db.Normalize

	var strict string
	switch field {
	case "from":
		strict = n(m.From)
	case "to":
		strict = n(m.To + " " + m.Cc)
	case "subject":
		strict = n(m.Subject)
	case "filename":
		strict = n(strings.Join(m.AttachmentNames(), "\n"))
	case "body":
		strict = n(m.BodyText())
	default:
		strict = n(m.Subject + "\n" + m.From + "\n" + m.To + " " + m.Cc + "\n" + m.BodyText() + "\n" + strings.Join(m.AttachmentNames(), "\n"))
	}
	if s, ok := snippet(strict, needle); ok {
		return CatIndexedNotHit, s, true
	}
	if s, ok := snippet(strings.ReplaceAll(strict, " ", ""), strings.ReplaceAll(needle, " ", "")); ok {
		return CatWhitespace, s, true
	}

	var htmlSrc, attach strings.Builder
	for _, p := range m.Parts {
		switch {
		case p.IsText && p.ContentType == "text/html":
			htmlSrc.WriteString(p.Text)
			htmlSrc.WriteByte('\n')
		case p.IsAttach && (strings.HasPrefix(p.ContentType, "text/") || utf8.Valid(p.Data)):
			attach.WriteString(p.Filename)
			attach.WriteByte('\n')
			if len(p.Data) < 4<<20 {
				attach.Write(p.Data)
			}
		}
	}
	if s, ok := snippet(n(htmlSrc.String()), needle); ok {
		return CatHTMLMarkup, s, true
	}
	if s, ok := snippet(n(attach.String()), needle); ok {
		return CatAttachment, s, true
	}
	var hdr strings.Builder
	for _, f := range m.Header {
		hdr.WriteString(f.Key + ": " + mailparse.DecodeHeader(f.Value, "") + "\n")
	}
	if s, ok := snippet(n(hdr.String()), needle); ok {
		return CatHeaderOnly, s, true
	}
	if expectMode {
		return CatNotFound, "", true
	}
	return "", "", false
}

// snippet は hay の中の needle の前後 30 文字を返す。
func snippet(hay, needle string) (string, bool) {
	i := strings.Index(hay, needle)
	if i < 0 || needle == "" {
		return "", false
	}
	start, end := i, i+len(needle)
	for c := 0; c < 30 && start > 0; c++ {
		_, size := utf8.DecodeLastRuneInString(hay[:start])
		start -= size
	}
	for c := 0; c < 30 && end < len(hay); c++ {
		_, size := utf8.DecodeRuneInString(hay[end:])
		end += size
	}
	return "…" + hay[start:i] + "【" + needle + "】" + hay[i+len(needle):end] + "…", true
}
