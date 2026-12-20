package index

import (
	"fmt"
	"strings"
	"time"
)

// Term は検索語1つ。
type Term struct {
	Field string // "" (全フィールド) / from / to / subject / body / filename
	Text  string // 正規化前
	Neg   bool
}

// Query は解析済みの検索条件。
type Query struct {
	Terms         []Term
	Folders       []string // folder: / in: の指定（どれかに一致）
	FolderID      int64    // 画面からのフォルダ指定（0 なら指定なし）。指定すると既定の除外は効かない
	NotFolders    []string
	After, Before time.Time // after は含む、before は含まない
	HasAttachment *bool
	Unread        *bool
	Flagged       *bool
	Spam          *bool
}

// fieldColumns は検索フィールドと FTS の列の対応。
var fieldColumns = map[string][]string{
	"":         {"subject", "sender", "recipients", "body", "attachments"},
	"from":     {"sender"},
	"to":       {"recipients"},
	"subject":  {"subject"},
	"body":     {"body"},
	"filename": {"attachments"},
}

var fieldAliases = map[string]string{
	"from": "from", "to": "to", "cc": "to", "subject": "subject", "body": "body",
	"filename": "filename", "file": "filename", "attachment": "filename",
}

// ParseQuery は検索文字列を解析する。
//
// 構文：
//
//	語1 語2            … AND（スペース区切り）
//	"語 を 含む 句"    … フレーズ
//	-語                … 含まない
//	from: to: subject: body: filename:   … フィールド指定（値は引用符でくくれる）
//	folder:INBOX in:ML folder:Magazine*  … フォルダ（末尾 * で前方一致）
//	has:attachment  is:unread  is:read  is:flagged  is:spam
//	after:2025-01-01  before:2025-02-01  … 期間（after は当日を含む、before は含まない）
//
// 解釈できない "xxx:yyy"（URL など）は普通の語として扱う。
func ParseQuery(s string, loc *time.Location) (*Query, error) {
	if loc == nil {
		loc = time.Local
	}
	q := &Query{}
	for _, tok := range tokenize(s) {
		neg := false
		raw := tok.text
		if !tok.quotedWhole && strings.HasPrefix(raw, "-") && len(raw) > 1 {
			neg = true
			raw = raw[1:]
		}
		key, val, hasKey := "", raw, false
		if !tok.quotedWhole && !strings.HasPrefix(raw, `"`) {
			if i := strings.IndexByte(raw, ':'); i > 0 {
				key, val, hasKey = strings.ToLower(raw[:i]), raw[i+1:], true
			}
		}
		val = unquoteValue(val)

		if hasKey {
			handled, err := q.applyOperator(key, val, neg, loc)
			if err != nil {
				return nil, err
			}
			if handled {
				continue
			}
			if f, ok := fieldAliases[key]; ok {
				if val != "" {
					q.Terms = append(q.Terms, Term{Field: f, Text: val, Neg: neg})
				}
				continue
			}
			// 未知のキー：普通の語（例: https://...）
			val = unquoteValue(raw)
		}
		if val != "" {
			q.Terms = append(q.Terms, Term{Text: val, Neg: neg})
		}
	}
	return q, nil
}

func (q *Query) applyOperator(key, val string, neg bool, loc *time.Location) (bool, error) {
	t, f := true, false
	switch key {
	case "folder", "in", "mailbox":
		if val == "" {
			return true, nil
		}
		if neg {
			q.NotFolders = append(q.NotFolders, val)
		} else {
			q.Folders = append(q.Folders, val)
		}
		return true, nil
	case "has":
		switch strings.ToLower(val) {
		case "attachment", "attachments", "attach", "file":
			if neg {
				q.HasAttachment = &f
			} else {
				q.HasAttachment = &t
			}
			return true, nil
		}
		return false, nil
	case "is":
		set := func(p **bool, v bool) {
			if neg {
				v = !v
			}
			*p = &v
		}
		switch strings.ToLower(val) {
		case "unread", "unseen", "new":
			set(&q.Unread, true)
		case "read", "seen":
			set(&q.Unread, false)
		case "flagged", "starred", "important":
			set(&q.Flagged, true)
		case "spam", "junk":
			set(&q.Spam, true)
		default:
			return false, nil
		}
		return true, nil
	case "after", "since", "before":
		d, err := parseDay(val, loc)
		if err != nil {
			return false, fmt.Errorf("%s: の日付が読めません: %q（YYYY-MM-DD で指定）", key, val)
		}
		if key == "before" {
			q.Before = d
		} else {
			q.After = d
		}
		return true, nil
	}
	return false, nil
}

func parseDay(s string, loc *time.Location) (time.Time, error) {
	for _, l := range []string{"2006-01-02", "2006/01/02", "2006-1-2", "2006/1/2", "20060102", "2006-01", "2006"} {
		if t, err := time.ParseInLocation(l, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("bad date %q", s)
}

type token struct {
	text        string
	quotedWhole bool // トークン全体が "..." だった
}

// tokenize は空白で区切る。引用符の中の空白は区切らない。全角スペースも区切りとみなす。
func tokenize(s string) []token {
	var out []token
	var cur strings.Builder
	inQuote := false
	startedQuoted := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, token{text: cur.String(), quotedWhole: startedQuoted})
		}
		cur.Reset()
		startedQuoted = false
	}
	for _, r := range s {
		switch {
		case r == '"':
			if !inQuote && cur.Len() == 0 {
				startedQuoted = true
			}
			inQuote = !inQuote
			cur.WriteRune(r)
		case (r == ' ' || r == '\t' || r == '\u3000' || r == '\n') && !inQuote:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	for i := range out {
		if out[i].quotedWhole {
			out[i].text = unquoteValue(out[i].text)
		}
	}
	return out
}

func unquoteValue(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return strings.Trim(s, `"`)
}
