// Package testcorpus は、テストとベンチマーク用の合成メール（Maildir）を作る。
//
// 実際の個人メールはリポジトリに入れない（SPEC 12章）。代わりに、現実のメールで問題になる形
// （ISO-2022-JP、CP932 の機種依存文字、EUC-JP、HTML のみ、入れ子の multipart、添付、
// ハードラップ、宣言と中身の食い違い、半角カナ・全角英字）を混ぜて生成する。
//
// 正解件数は、エンコード前の「見える本文」を正規化して数える。デコード・索引・検索の
// どこかで取りこぼすと、評価ツールで基準を下回る。
package testcorpus

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math/rand"
	"mime"
	"mime/quotedprintable"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"

	"unbox/internal/normalize"
)

// Case は評価ケース（基準値ファイルの1行）。
type Case struct {
	Field string // body / from / subject / any
	Term  string
	Note  string
}

// DefaultCases は SPEC 5章の受け入れ基準と同じ語＋追加ケース。
var DefaultCases = []Case{
	{"body", "請求書", "漢字・語の途中"},
	{"body", "お知らせ", "ひらがな混じり"},
	{"body", "アマゾン", "カタカナ"},
	{"body", "ｱﾏｿﾞﾝ", "半角カナ"},
	{"body", "ＡＢＣ", "全角英字"},
	{"body", "ABC", "半角英字"},
	{"body", "円", "1文字"},
	{"body", "見積", "2文字"},
	{"from", "example.com", "メールアドレス"},
	{"body", "invoice", "英単語"},
	{"body", "後半にある目印語", "30文字超の文の後半"},
	{"body", "㈱", "CP932 機種依存文字"},
	{"body", "①", "丸数字"},
	{"subject", "重要なご連絡", "MIME エンコードされた件名"},
}

// Options は生成の設定。
type Options struct {
	N       int
	Seed    int64
	Folders []string // 既定: INBOX, ML, Magazine, Sent
	// BodyScale は本文の長さの倍率（ベンチマークで実データに近い量にする）
	BodyScale float64
}

// Generate は root 以下に Maildir を作り、cases の正解件数を返す。
func Generate(root string, opt Options, cases []Case) (map[Case]int, error) {
	if opt.N <= 0 {
		opt.N = 100
	}
	if len(opt.Folders) == 0 {
		opt.Folders = []string{"INBOX", "ML", "Magazine", "Sent"}
	}
	if opt.BodyScale <= 0 {
		opt.BodyScale = 1
	}
	rng := rand.New(rand.NewSource(opt.Seed))
	norm := normalize.Options{}

	for _, f := range opt.Folders {
		for _, s := range []string{"cur", "new", "tmp"} {
			if err := os.MkdirAll(filepath.Join(root, f, s), 0o755); err != nil {
				return nil, err
			}
		}
	}
	counts := map[Case]int{}
	normCases := make([]string, len(cases))
	for i, c := range cases {
		normCases[i] = norm.String(c.Term)
	}

	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.FixedZone("JST", 9*3600))
	for i := 0; i < opt.N; i++ {
		g := &gen{rng: rng, scale: opt.BodyScale}
		msg := g.message(i, base.Add(time.Duration(i)*37*time.Minute))
		folder := opt.Folders[rng.Intn(len(opt.Folders))]
		uid := i + 1
		name := fmt.Sprintf("%d.M%dP1.testhost,U=%d:2,%s", base.Unix()+int64(i), i, uid, g.flags())
		if err := os.WriteFile(filepath.Join(root, folder, "cur", name), msg.raw, 0o644); err != nil {
			return nil, err
		}
		nb := norm.String(msg.visibleBody)
		nf := norm.String(msg.from)
		ns := norm.String(msg.subject)
		for ci, c := range cases {
			var hay string
			switch c.Field {
			case "body":
				hay = nb
			case "from":
				hay = nf
			case "subject":
				hay = ns
			default:
				hay = nb + "\n" + nf + "\n" + ns
			}
			if strings.Contains(hay, normCases[ci]) {
				counts[c]++
			}
		}
	}
	return counts, nil
}

// WriteTSV は基準値ファイルを書く。
func WriteTSV(path string, cases []Case, counts map[Case]int) error {
	var b bytes.Buffer
	b.WriteString("# field\tterm\texpected\tnote\n")
	for _, c := range cases {
		fmt.Fprintf(&b, "%s\t%s\t%d\t%s\n", c.Field, c.Term, counts[c], c.Note)
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

type generated struct {
	raw         []byte
	visibleBody string // 正解判定用：画面に見える本文
	from        string
	subject     string
}

type gen struct {
	rng   *rand.Rand
	scale float64
}

func (g *gen) pick(xs []string) string { return xs[g.rng.Intn(len(xs))] }
func (g *gen) chance(p float64) bool   { return g.rng.Float64() < p }

func (g *gen) flags() string {
	f := ""
	if g.chance(0.1) {
		f += "F"
	}
	if g.chance(0.8) {
		f += "S"
	}
	return f
}

var (
	senders = []string{
		"山田 太郎 <taro@example.com>", "請求担当 <billing@example.co.jp>", "Amazon.co.jp <store-news@amazon.example>",
		"ＡＢＣ商事 <info@abc-shoji.example>", "News <news@magazine.example>", "佐藤 花子 <hanako@sample.example>",
		"\"ML管理者\" <ml-admin@lists.example.org>", "noreply@service.example.net", "髙橋 一郎 <takahashi@example.jp>",
	}
	subjects = []string{
		"請求書の送付について", "【お知らせ】メンテナンスのご案内", "お見積りのご依頼", "Re: 打ち合わせの件",
		"重要なご連絡", "週刊メールマガジン 第{n}号", "Your invoice #{n}", "ｱﾏｿﾞﾝからのご案内",
		"①ご注文の確認", "㈱サンプルより", "定例会議の議事録", "Fwd: 資料送付",
	}
	sentences = []string{
		"いつもお世話になっております。", "よろしくお願いいたします。", "ご確認のほどお願い申し上げます。",
		"今月の請求書を送付いたします。", "見積書を添付しましたのでご査収ください。", "合計金額は{n}円です。",
		"メンテナンスのお知らせです。", "サービス停止のお知らせ。", "アマゾンでのご注文ありがとうございます。",
		"ｱﾏｿﾞﾝﾌﾟﾗｲﾑ会員特典のご案内", "ＡＢＣ株式会社の担当です。", "ABC Corporation sends you an invoice.",
		"Please find the attached invoice for this month.", "This is a weekly newsletter.",
		"本日は晴天なり。", "会議は十五時から第二会議室で行います。", "資料は共有フォルダに置きました。",
		"㈱サンプルの髙橋です。", "①申込書、②確認書、③契約書をご用意ください。", "～から～まで", "見積もりの件、承知しました。",
		"これはとても長い日本語の文章で、三十文字を超えたあとの部分に後半にある目印語が入っています。",
		"株式会社テストの経理部です。", "振込先は以下のとおりです。", "ご不明な点がございましたらお問い合わせください。",
		"Lorem ipsum dolor sit amet, consectetur adipiscing elit.", "東京都千代田区一丁目一番地",
	}
	filler = []string{
		"の", "は", "を", "に", "が", "と", "で", "です", "ます", "した", "して", "そして", "しかし",
		"今日", "明日", "会社", "仕事", "連絡", "確認", "予定", "案内", "情報", "内容", "対応", "時間",
	}
)

func (g *gen) fill(s string) string {
	return strings.ReplaceAll(s, "{n}", fmt.Sprint(g.rng.Intn(100000)))
}

func (g *gen) paragraph(nSent int) string {
	var b strings.Builder
	for i := 0; i < nSent; i++ {
		if g.chance(0.3) {
			for j := 0; j < 3+g.rng.Intn(10); j++ {
				b.WriteString(g.pick(filler))
			}
			b.WriteString("。")
		} else {
			b.WriteString(g.fill(g.pick(sentences)))
		}
		if g.chance(0.3) {
			b.WriteString("\n")
		}
	}
	return b.String()
}

// hardWrap は日本語の行を n 文字で折り返す（語の途中で改行が入る）。
func hardWrap(s string, n int) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		r := []rune(line)
		for len(r) > n {
			b.WriteString(string(r[:n]))
			b.WriteString("\n")
			r = r[n:]
		}
		b.WriteString(string(r))
		b.WriteString("\n")
	}
	return b.String()
}

func encodeWith(e encoding.Encoding, s string) ([]byte, bool) {
	b, err := e.NewEncoder().Bytes([]byte(s))
	return b, err == nil
}

func bEncodeHeader(cs string, raw []byte) string {
	return "=?" + cs + "?B?" + base64.StdEncoding.EncodeToString(raw) + "?="
}

func b64Lines(b []byte) string {
	s := base64.StdEncoding.EncodeToString(b)
	var out strings.Builder
	for len(s) > 76 {
		out.WriteString(s[:76])
		out.WriteString("\r\n")
		s = s[76:]
	}
	out.WriteString(s)
	out.WriteString("\r\n")
	return out.String()
}

func qp(b []byte) string {
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	w.Write(b)
	w.Close()
	return buf.String()
}

type textPart struct {
	header string
	body   string
}

// plainPart は text/plain のパートを、ランダムな文字コードと転送エンコーディングで作る。
func (g *gen) plainPart(text string) textPart {
	switch g.rng.Intn(6) {
	case 0, 1: // ISO-2022-JP 7bit（日本のメールで最も多い）
		if b, ok := encodeWith(japanese.ISO2022JP, text); ok {
			return textPart{"Content-Type: text/plain; charset=ISO-2022-JP\r\nContent-Transfer-Encoding: 7bit\r\n", string(b)}
		}
	case 2: // Shift_JIS base64（CP932 の機種依存文字を含む）
		if b, ok := encodeWith(japanese.ShiftJIS, text); ok {
			return textPart{"Content-Type: text/plain; charset=Shift_JIS\r\nContent-Transfer-Encoding: base64\r\n", b64Lines(b)}
		}
	case 3: // EUC-JP 8bit
		if b, ok := encodeWith(japanese.EUCJP, text); ok {
			return textPart{"Content-Type: text/plain; charset=EUC-JP\r\nContent-Transfer-Encoding: 8bit\r\n", string(b)}
		}
	case 4: // UTF-8 quoted-printable
		return textPart{"Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n", qp([]byte(text))}
	}
	if g.chance(0.1) {
		// 宣言なしの UTF-8 8bit（壊れたメーラー）
		return textPart{"Content-Type: text/plain\r\nContent-Transfer-Encoding: 8bit\r\n", text}
	}
	return textPart{"Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n", b64Lines([]byte(text))}
}

// htmlPart は見える本文 text を HTML にする。タグ・URL・スタイルには abc などの「意味のない」文字列を入れる
// （HTML をタグごと検索すると当たるが、本文としては当たらないことを確かめるため）。
func (g *gen) htmlPart(text string) textPart {
	var b strings.Builder
	b.WriteString("<html><head><meta charset=\"utf-8\"><style>.abc-header{color:#abcabc}</style>")
	b.WriteString("<script>var abc = 'invisible';</script><title>メールマガジン</title></head><body>\n")
	b.WriteString("<table class=\"abc-layout\"><tr><td>")
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		b.WriteString("<p style=\"margin:0\">")
		b.WriteString(htmlEscape(line))
		b.WriteString("</p>\n")
	}
	b.WriteString("</td></tr></table>")
	b.WriteString("<a href=\"https://track.example.com/abc123?u=abcdef\"><img src=\"https://img.example.com/abc.png\" alt=\"\"></a>")
	b.WriteString("</body></html>\n")
	h := "Content-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n"
	if g.chance(0.5) {
		h = "Content-Type: text/html; charset=\"utf-8\"\r\nContent-Transfer-Encoding: base64\r\n"
		return textPart{h, b64Lines([]byte(b.String()))}
	}
	return textPart{h, qp([]byte(b.String()))}
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func (g *gen) message(i int, date time.Time) generated {
	from := g.pick(senders)
	subject := g.fill(g.pick(subjects))
	nPara := 1 + int(float64(g.rng.Intn(6))*g.scale)
	var paras []string
	for p := 0; p < nPara; p++ {
		paras = append(paras, g.paragraph(2+int(float64(g.rng.Intn(8))*g.scale)))
	}
	text := strings.Join(paras, "\n\n")
	if g.chance(0.3) {
		text = hardWrap(text, 36)
	}
	text = strings.ReplaceAll(text, "\n", "\r\n")

	var hdr strings.Builder
	hdr.WriteString("Return-Path: <bounce@example.net>\r\n")
	hdr.WriteString("Received: from mx.example.net by vps; " + date.Format(time.RFC1123Z) + "\r\n")
	hdr.WriteString("From: " + g.encodeAddr(from) + "\r\n")
	hdr.WriteString("To: alice <alice@vps.example>\r\n")
	hdr.WriteString("Subject: " + g.encodeSubject(subject) + "\r\n")
	if !g.chance(0.02) { // まれに Date なし
		hdr.WriteString("Date: " + date.Format(time.RFC1123Z) + "\r\n")
	}
	fmt.Fprintf(&hdr, "Message-ID: <%d.%d@gen.example>\r\n", i, g.rng.Int63())
	hdr.WriteString("MIME-Version: 1.0\r\n")
	if g.chance(0.05) {
		hdr.WriteString("X-Spam-Flag: YES\r\n")
	}

	var body strings.Builder
	switch k := g.rng.Intn(10); {
	case k < 4: // 単一の text/plain
		p := g.plainPart(text)
		hdr.WriteString(p.header)
		body.WriteString(p.body)
	case k < 6: // HTML のみ
		p := g.htmlPart(text)
		hdr.WriteString(p.header)
		body.WriteString(p.body)
	case k < 8: // multipart/alternative
		bd := fmt.Sprintf("alt_%d", g.rng.Int63())
		hdr.WriteString("Content-Type: multipart/alternative; boundary=\"" + bd + "\"\r\n")
		pp, hp := g.plainPart(text), g.htmlPart(text)
		body.WriteString("--" + bd + "\r\n" + pp.header + "\r\n" + pp.body + "\r\n")
		body.WriteString("--" + bd + "\r\n" + hp.header + "\r\n" + hp.body + "\r\n")
		body.WriteString("--" + bd + "--\r\n")
	default: // multipart/mixed（本文＋添付）
		bd := fmt.Sprintf("mix_%d", g.rng.Int63())
		hdr.WriteString("Content-Type: multipart/mixed; boundary=\"" + bd + "\"\r\n")
		pp := g.plainPart(text)
		body.WriteString("This is a multi-part message in MIME format.\r\n")
		body.WriteString("--" + bd + "\r\n" + pp.header + "\r\n" + pp.body + "\r\n")
		fname := g.pick([]string{"請求書.pdf", "見積書_2025.xlsx", "invoice.pdf", "資料.zip"})
		jisName, _ := encodeWith(japanese.ISO2022JP, fname)
		body.WriteString("--" + bd + "\r\nContent-Type: application/octet-stream; name=\"" + bEncodeHeader("ISO-2022-JP", jisName) + "\"\r\n")
		body.WriteString("Content-Disposition: attachment; filename=\"" + mime.BEncoding.Encode("UTF-8", fname) + "\"\r\n")
		body.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		blob := make([]byte, 300+g.rng.Intn(2000))
		g.rng.Read(blob)
		body.WriteString(b64Lines(blob))
		body.WriteString("--" + bd + "--\r\n")
	}
	raw := hdr.String() + "\r\n" + body.String()
	return generated{raw: []byte(raw), visibleBody: text, from: from, subject: subject}
}

// encodeSubject は件名を ISO-2022-JP / UTF-8 の encoded-word、または生 8bit にする。
func (g *gen) encodeSubject(s string) string {
	switch g.rng.Intn(4) {
	case 0:
		if b, ok := encodeWith(japanese.ISO2022JP, s); ok {
			return bEncodeHeader("ISO-2022-JP", b)
		}
	case 1:
		return mime.QEncoding.Encode("UTF-8", s)
	case 2:
		return s // 生 UTF-8（RFC 6532）
	}
	return mime.BEncoding.Encode("UTF-8", s)
}

func (g *gen) encodeAddr(a string) string {
	i := strings.LastIndexByte(a, '<')
	if i <= 0 {
		return a
	}
	name := strings.Trim(strings.TrimSpace(a[:i]), `"`)
	if isASCII(name) {
		return a
	}
	if b, ok := encodeWith(japanese.ISO2022JP, name); ok && g.chance(0.5) {
		return bEncodeHeader("ISO-2022-JP", b) + " " + a[i:]
	}
	return mime.BEncoding.Encode("UTF-8", name) + " " + a[i:]
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
