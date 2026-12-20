// Package mailparse はメール（RFC 5322 / MIME）を解析し、索引と表示に必要な情報を取り出す。
//
// 実際のメールには規格外のものが多いので、どの段階でも失敗せず「取れるだけ取る」ことを優先する。
package mailparse

import (
	"bytes"
	"encoding/base64"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"unbox/internal/charset"
)

// 解析の上限（壊れた・悪意のあるメールで暴走しないように）
const (
	maxDepth = 20
	maxParts = 500
)

// Part は MIME の末端パート。
type Part struct {
	ContentType string            // 小文字（例: text/plain）
	Params      map[string]string // Content-Type のパラメータ
	Disposition string            // inline / attachment / ""
	Filename    string            // デコード済み
	ContentID   string            // <> を除いたもの
	Charset     string
	Data        []byte // Content-Transfer-Encoding をデコードしたもの
	Text        string // テキスト系パートなら UTF-8 に変換したもの（HTML は HTML のまま）
	IsText      bool
	IsAttach    bool // 添付ファイルとして扱うか
	Embedded    bool // message/rfc822 の中にあるパートか
}

// Message は解析結果。
type Message struct {
	Header     Header
	MessageID  string
	InReplyTo  string
	References []string
	Date       time.Time // 取れなければゼロ値
	Subject    string
	From       string // デコード済みの表示用文字列（"名前 <addr>"）
	To         string
	Cc         string
	FromAddr   string // From の最初のメールアドレス（小文字）

	Parts []*Part

	// 索引用：プレーンテキストのパートと、HTML パートをテキストにしたもの
	PlainText []string
	HTMLText  []string
	// 転送などで埋め込まれたメール（message/rfc822）のヘッダ要約
	EmbeddedHeaders []string
}

// Parse は raw を解析する。エラーは返さない（壊れていても取れるだけ取る）。
func Parse(raw []byte) *Message {
	head, body := splitMessage(raw)
	h := parseHeader(head)
	m := &Message{Header: h}

	// ヘッダの生 8bit を変換するときのヒントとして、本文の charset を使う
	_, ctParams := parseMediaType(h.GetBytes("Content-Type"))
	hint := ctParams["charset"]
	if strings.EqualFold(hint, "us-ascii") {
		hint = ""
	}

	m.Subject = cleanHeaderText(DecodeHeader(h.GetBytes("Subject"), hint))
	m.From = cleanHeaderText(DecodeHeader(h.GetBytes("From"), hint))
	m.To = cleanHeaderText(DecodeHeader(joinValues(h, "To"), hint))
	m.Cc = cleanHeaderText(DecodeHeader(joinValues(h, "Cc"), hint))
	m.FromAddr = firstAddress(m.From)
	m.MessageID = firstMsgID(h.Get("Message-ID"))
	m.InReplyTo = firstMsgID(h.Get("In-Reply-To"))
	m.References = allMsgIDs(h.Get("References"))
	m.Date = parseDate(h.Get("Date"))
	if m.Date.IsZero() {
		m.Date = dateFromReceived(h)
	}

	w := &walker{msg: m}
	w.walk(h, body, 0, false)
	return m
}

func joinValues(h Header, key string) []byte {
	vs := h.Values(key)
	if len(vs) <= 1 {
		return h.GetBytes(key)
	}
	return []byte(strings.Join(vs, ", "))
}

// cleanHeaderText は改行・制御文字を空白にし、前後の空白を落とす。
func cleanHeaderText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' || r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

var addrRe = regexp.MustCompile(`[A-Za-z0-9!#$%&'*+/=?^_{|}~.\-]+@[A-Za-z0-9.\-]+`)

func firstAddress(s string) string {
	if i := strings.IndexByte(s, '<'); i >= 0 {
		if j := strings.IndexByte(s[i:], '>'); j > 0 {
			if a := addrRe.FindString(s[i : i+j]); a != "" {
				return strings.ToLower(a)
			}
		}
	}
	return strings.ToLower(addrRe.FindString(s))
}

var msgIDRe = regexp.MustCompile(`<[^<>\s]+>`)

func firstMsgID(s string) string {
	if m := msgIDRe.FindString(s); m != "" {
		return m
	}
	return strings.TrimSpace(s)
}

func allMsgIDs(s string) []string {
	return msgIDRe.FindAllString(s, -1)
}

var dateLayouts = []string{
	"Mon, 2 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 MST",
	"Mon, 2 Jan 2006 15:04 -0700",
	"2 Jan 2006 15:04:05 -0700",
	"2 Jan 2006 15:04:05 MST",
	"Mon, 2 Jan 06 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05",
	"Mon Jan 2 15:04:05 2006",
	"Mon Jan 2 15:04:05 MST 2006",
	"2006-01-02 15:04:05 -0700",
	"2006/01/02 15:04:05",
	time.RFC3339,
}

var parenComment = regexp.MustCompile(`\([^)]*\)`)

func parseDate(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := mail.ParseDate(s); err == nil {
		return t
	}
	s = strings.TrimSpace(parenComment.ReplaceAllString(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimSuffix(s, ",")
	if t, err := mail.ParseDate(s); err == nil {
		return t
	}
	for _, l := range dateLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// dateFromReceived は Date が無い・壊れているときに、最初の Received の日時を使う。
func dateFromReceived(h Header) time.Time {
	for _, v := range h.Values("Received") {
		if i := strings.LastIndexByte(v, ';'); i >= 0 {
			if t := parseDate(v[i+1:]); !t.IsZero() {
				return t
			}
		}
	}
	return time.Time{}
}

type walker struct {
	msg   *Message
	count int
}

func (w *walker) walk(h Header, body []byte, depth int, embedded bool) {
	if depth > maxDepth || w.count >= maxParts {
		return
	}
	w.count++

	ctype, params := parseMediaType(h.GetBytes("Content-Type"))
	if ctype == "" || !strings.Contains(ctype, "/") {
		ctype = "text/plain"
	}
	disp, dparams := parseMediaType(h.GetBytes("Content-Disposition"))
	cte := strings.ToLower(strings.TrimSpace(h.Get("Content-Transfer-Encoding")))

	if strings.HasPrefix(ctype, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			boundary = guessBoundary(body)
		}
		parts := splitMultipart(body, boundary)
		if parts == nil {
			// 区切りが見つからない：テキストとして扱う
			w.leaf(h, "text/plain", params, disp, dparams, cte, body, embedded)
			return
		}
		childDefault := ""
		if ctype == "multipart/digest" {
			childDefault = "message/rfc822"
		}
		for _, p := range parts {
			ph, pb := splitMessage(p)
			hdr := parseHeader(ph)
			if childDefault != "" && !hdr.Has("Content-Type") {
				hdr = append(hdr, Field{Key: "Content-Type", Value: []byte(childDefault)})
			}
			w.walk(hdr, pb, depth+1, embedded)
		}
		return
	}

	if (ctype == "message/rfc822" || ctype == "message/global") && disp != "attachment" {
		data := decodeTransfer(body, cte)
		eh, eb := splitMessage(data)
		inner := parseHeader(eh)
		w.addEmbeddedHeaders(inner)
		w.walk(inner, eb, depth+1, true)
		return
	}

	w.leaf(h, ctype, params, disp, dparams, cte, body, embedded)
}

func (w *walker) addEmbeddedHeaders(h Header) {
	var b strings.Builder
	for _, k := range []string{"From", "To", "Cc", "Subject", "Date"} {
		if v := h.GetBytes(k); v != nil {
			b.WriteString(k)
			b.WriteString(": ")
			b.WriteString(cleanHeaderText(DecodeHeader(v, "")))
			b.WriteByte('\n')
		}
	}
	if b.Len() > 0 {
		w.msg.EmbeddedHeaders = append(w.msg.EmbeddedHeaders, b.String())
	}
}

func (w *walker) leaf(h Header, ctype string, params map[string]string, disp string, dparams map[string]string, cte string, body []byte, embedded bool) {
	p := &Part{
		ContentType: ctype,
		Params:      params,
		Disposition: disp,
		Charset:     params["charset"],
		Embedded:    embedded,
	}
	fn := dparams["filename"]
	if fn == "" {
		fn = params["name"]
	}
	if fn != "" {
		p.Filename = cleanHeaderText(DecodeHeader([]byte(fn), ""))
	}
	if cid := strings.TrimSpace(h.Get("Content-ID")); cid != "" {
		p.ContentID = strings.Trim(cid, "<> ")
	}
	p.Data = decodeTransfer(body, cte)

	isTextType := strings.HasPrefix(ctype, "text/") || ctype == "message/delivery-status" ||
		ctype == "message/disposition-notification"
	switch {
	case disp == "attachment":
		p.IsAttach = true
	case isTextType:
		// ファイル名付きで inline と明示されていないテキストは添付（.txt / .csv など）
		p.IsAttach = p.Filename != "" && disp != "inline"
	default:
		// Content-ID 付き（HTML から cid: で参照される画像など）は本文の一部とみなす
		p.IsAttach = p.ContentID == ""
	}

	if isTextType && !p.IsAttach {
		p.IsText = true
		cs := p.Charset
		if ctype == "text/html" && cs == "" {
			cs = sniffHTMLCharset(p.Data)
		}
		p.Text = charset.Decode(p.Data, cs)
		if ctype == "text/plain" && strings.EqualFold(params["format"], "flowed") {
			p.Text = unflow(p.Text, strings.EqualFold(params["delsp"], "yes"))
		}
		switch ctype {
		case "text/html":
			w.msg.HTMLText = append(w.msg.HTMLText, HTMLToText(p.Text))
		case "text/calendar", "text/x-vcard", "text/vcard", "text/csv", "text/rfc822-headers",
			"text/plain", "text/enriched", "text/richtext", "message/delivery-status",
			"message/disposition-notification":
			w.msg.PlainText = append(w.msg.PlainText, p.Text)
		default:
			if len(p.Data) < 1<<20 {
				w.msg.PlainText = append(w.msg.PlainText, p.Text)
			}
		}
	}
	w.msg.Parts = append(w.msg.Parts, p)
}

// unflow は format=flowed（RFC 3676）のソフト改行を戻す。
func unflow(s string, delsp bool) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	var b strings.Builder
	for i, l := range lines {
		if l != "-- " && strings.HasSuffix(l, " ") && i < len(lines)-1 {
			if delsp {
				l = l[:len(l)-1]
			}
			b.WriteString(l)
			continue
		}
		b.WriteString(l)
		if i < len(lines)-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// decodeTransfer は Content-Transfer-Encoding をデコードする。
func decodeTransfer(b []byte, cte string) []byte {
	switch {
	case strings.Contains(cte, "base64"):
		return lenientBase64Body(b)
	case strings.Contains(cte, "quoted-printable"):
		return decodeQP(b)
	}
	return b
}

// lenientBase64Body は本文の base64 をデコードする。末尾のゴミ・欠けたパディングに耐える。
func lenientBase64Body(b []byte) []byte {
	clean := make([]byte, 0, len(b))
	for _, c := range b {
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' {
			clean = append(clean, c)
		} else if c == '=' {
			break
		}
	}
	if len(clean)%4 == 1 {
		clean = clean[:len(clean)-1]
	}
	out := make([]byte, base64.RawStdEncoding.DecodedLen(len(clean)))
	n, _ := base64.RawStdEncoding.Decode(out, clean)
	return out[:n]
}

// decodeQP は quoted-printable を緩くデコードする（不正な = はそのまま残す）。
func decodeQP(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c != '=' {
			out = append(out, c)
			continue
		}
		// ソフト改行 (=\r\n / =\n / 行末空白付き)
		j := i + 1
		for j < len(b) && (b[j] == ' ' || b[j] == '\t') {
			j++
		}
		if j < len(b) && (b[j] == '\n' || b[j] == '\r') {
			if b[j] == '\r' && j+1 < len(b) && b[j+1] == '\n' {
				j++
			}
			i = j
			continue
		}
		if j >= len(b) {
			i = j
			continue
		}
		if i+2 < len(b) && isHex(b[i+1]) && isHex(b[i+2]) {
			out = append(out, unhex(b[i+1])<<4|unhex(b[i+2]))
			i += 2
			continue
		}
		out = append(out, c)
	}
	return out
}

// guessBoundary は boundary パラメータが無い multipart で、本文の最初の "--xxx" 行から推定する。
func guessBoundary(body []byte) string {
	for _, line := range bytes.SplitN(body, []byte("\n"), 50) {
		line = bytes.TrimRight(line, "\r \t")
		if bytes.HasPrefix(line, []byte("--")) && len(line) > 4 {
			return string(line[2:])
		}
	}
	return ""
}

// splitMultipart は boundary で本文を分ける。区切りが1つも無ければ nil を返す。
// 終端の区切り（--boundary--）が無い・途中で切れているメールにも耐える。
func splitMultipart(body []byte, boundary string) [][]byte {
	if boundary == "" {
		return nil
	}
	delim := []byte("--" + boundary)
	var parts [][]byte
	start := -1 // 現在のパートの開始位置
	pos := 0
	found := false
	for pos <= len(body) {
		nl := bytes.IndexByte(body[pos:], '\n')
		var line []byte
		next := len(body) + 1
		if nl < 0 {
			line = body[pos:]
		} else {
			line = body[pos : pos+nl]
			next = pos + nl + 1
		}
		trimmed := bytes.TrimRight(line, "\r \t")
		if bytes.HasPrefix(trimmed, delim) {
			rest := trimmed[len(delim):]
			isEnd := bytes.Equal(rest, []byte("--"))
			if len(rest) == 0 || isEnd {
				found = true
				if start >= 0 {
					end := pos
					// 区切りの直前の改行はパートに含めない
					if end > start && body[end-1] == '\n' {
						end--
						if end > start && body[end-1] == '\r' {
							end--
						}
					}
					parts = append(parts, body[start:end])
				}
				if isEnd {
					return parts
				}
				start = next
				if start > len(body) {
					start = len(body)
				}
			}
		}
		if nl < 0 {
			break
		}
		pos = next
	}
	if !found {
		return nil
	}
	if start >= 0 && start < len(body) {
		parts = append(parts, body[start:]) // 終端の区切りが無い
	}
	return parts
}

// HasAttachment は添付ファイルがあるかを返す。
func (m *Message) HasAttachment() bool {
	for _, p := range m.Parts {
		if p.IsAttach {
			return true
		}
	}
	return false
}

// AttachmentNames は添付ファイル名の一覧を返す。
func (m *Message) AttachmentNames() []string {
	var out []string
	for _, p := range m.Parts {
		if p.IsAttach && p.Filename != "" {
			out = append(out, p.Filename)
		}
	}
	return out
}

// BodyText は索引用の本文（プレーンテキスト・HTML をテキスト化したもの・埋め込みメールのヘッダ）を返す。
//
// multipart/alternative で text/plain と text/html の両方がある場合も、両方を含める。
// 片方にしか無い語（HTML 版にだけある案内文など）を取りこぼさないため。
func (m *Message) BodyText() string {
	var b strings.Builder
	for _, t := range m.PlainText {
		b.WriteString(t)
		b.WriteString("\n")
	}
	for _, t := range m.HTMLText {
		b.WriteString(t)
		b.WriteString("\n")
	}
	for _, t := range m.EmbeddedHeaders {
		b.WriteString(t)
	}
	return b.String()
}
