package mailparse

import (
	"encoding/base64"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/text/encoding/japanese"
)

func jis(s string) string {
	b, _ := japanese.ISO2022JP.NewEncoder().Bytes([]byte(s))
	return string(b)
}

func sjis(s string) string {
	b, _ := japanese.ShiftJIS.NewEncoder().Bytes([]byte(s))
	return string(b)
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func crlf(s string) []byte { return []byte(strings.ReplaceAll(s, "\n", "\r\n")) }

func TestISO2022JP(t *testing.T) {
	raw := "From: =?ISO-2022-JP?B?" + b64(jis("山田太郎")) + "?= <taro@example.com>\n" +
		"To: hanako@example.jp\n" +
		"Subject: =?ISO-2022-JP?B?" + b64(jis("請求書の送付")) + "?=\n" +
		"Date: Mon, 1 Dec 2025 10:00:00 +0900\n" +
		"Message-ID: <abc@example.com>\n" +
		"MIME-Version: 1.0\n" +
		"Content-Type: text/plain; charset=ISO-2022-JP\n" +
		"Content-Transfer-Encoding: 7bit\n" +
		"\n" + jis("いつもお世話になっております。\n請求書を送付いたします。") + "\n"
	m := Parse(crlf(raw))
	if m.Subject != "請求書の送付" {
		t.Errorf("Subject = %q", m.Subject)
	}
	if m.From != "山田太郎 <taro@example.com>" || m.FromAddr != "taro@example.com" {
		t.Errorf("From = %q / %q", m.From, m.FromAddr)
	}
	if !strings.Contains(m.BodyText(), "請求書を送付") {
		t.Errorf("Body = %q", m.BodyText())
	}
	if m.MessageID != "<abc@example.com>" || m.Date.IsZero() {
		t.Errorf("MessageID=%q Date=%v", m.MessageID, m.Date)
	}
}

func TestCP932Specials(t *testing.T) {
	raw := "Subject: =?Shift_JIS?B?" + b64(sjis("①㈱テスト")) + "?=\n" +
		"Content-Type: text/plain; charset=Shift_JIS\n" +
		"Content-Transfer-Encoding: base64\n\n" +
		b64(sjis("㈱サンプル　①番　髙橋　～")) + "\n"
	m := Parse([]byte(raw))
	if m.Subject != "①㈱テスト" {
		t.Errorf("Subject = %q", m.Subject)
	}
	if !strings.Contains(m.BodyText(), "㈱サンプル　①番　髙橋") {
		t.Errorf("Body = %q", m.BodyText())
	}
}

func TestBrokenHeaders(t *testing.T) {
	// 生 8bit の件名（宣言なし）、encoded-word の境目で分断された UTF-8、前後に空白のない encoded-word、
	// コロンのない不正行、折り返し
	whole := []byte("見積書")
	part1 := base64.StdEncoding.EncodeToString(whole[:4])
	part2 := base64.StdEncoding.EncodeToString(whole[4:])
	raw := "From " + "MAILER-DAEMON Mon Jan  1 00:00:00 2025\n" +
		"Subject: " + sjis("生のお知らせ") + "\n" +
		"X-Split: =?UTF-8?B?" + part1 + "?=\n =?UTF-8?B?" + part2 + "?=\n" +
		"X-Glued: abc=?UTF-8?Q?=E3=83=86=E3=82=B9=E3=83=88?=def\n" +
		"this line has no colon\n" +
		"To: a@example.com,\n\tb@example.com\n" +
		"Content-Type: text/plain\n\nbody\n"
	m := Parse([]byte(raw))
	if m.Subject != "生のお知らせ" {
		t.Errorf("Subject = %q", m.Subject)
	}
	if got := DecodeHeader(m.Header.GetBytes("X-Split"), ""); got != "見積書" {
		t.Errorf("X-Split = %q", got)
	}
	if got := DecodeHeader(m.Header.GetBytes("X-Glued"), ""); got != "abcテストdef" {
		t.Errorf("X-Glued = %q", got)
	}
	if m.To != "a@example.com, b@example.com" {
		t.Errorf("To = %q", m.To)
	}
}

func TestHTMLOnly(t *testing.T) {
	raw := "Content-Type: text/html\nContent-Transfer-Encoding: quoted-printable\n\n" +
		"<html><head><meta charset=3D\"utf-8\"><style>.abc{color:red}</style>\n" +
		"<script>var abc=3D1;</script><title>ignored</title>\n" +
		"<body><p>Amazon=E3=81=8B=E3=82=89=E3=81=AE=E3=81=8A=E7=9F=A5=E3=82=89=E3=81=9B</p>" +
		"<a href=3D\"https://example.com/abc\">link</a>&amp;&#x3042;<td>A</td><td>B</td></body></html>\n"
	m := Parse([]byte(raw))
	body := m.BodyText()
	for _, want := range []string{"Amazonからのお知らせ", "link", "&あ", "A", "B"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q: %q", want, body)
		}
	}
	for _, bad := range []string{"color", "var abc", "ignored", "https://"} {
		if strings.Contains(body, bad) {
			t.Errorf("body contains %q: %q", bad, body)
		}
	}
	if !strings.Contains(body, "A B") && !strings.Contains(body, "A  B") {
		t.Errorf("table cells should be separated: %q", body)
	}
}

func TestHTMLUnclosedHead(t *testing.T) {
	got := HTMLToText("<html><head><meta charset=utf-8><body><p>本文です</p>")
	if !strings.Contains(got, "本文です") {
		t.Errorf("got %q", got)
	}
}

func TestHTMLAltText(t *testing.T) {
	got := HTMLToText(`<html><head><title>題名</title></head><body>` +
		`<p>月額<img src="a.png" alt="3,000&#20870;から" width="1">です</p>` +
		`<img src="pixel.gif" alt=""><a href="https://x/?q=abc"><img src=b.png alt='Click here'/></a>` +
		`<style>img{}</style><script>var s="<img alt=bad>"</script></body>`)
	for _, want := range []string{"3,000円から", "Click here", "月額", "です"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, bad := range []string{"題名", "bad", "abc", "pixel"} {
		if strings.Contains(got, bad) {
			t.Errorf("should not contain %q: %q", bad, got)
		}
	}
}

func TestNestedMultipart(t *testing.T) {
	raw := `MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="outer"

preamble
--outer
Content-Type: multipart/alternative; boundary=inner

--inner
Content-Type: text/plain; charset=utf-8

プレーン版の本文
--inner
Content-Type: text/html; charset=utf-8

<p>HTML版の本文</p>
--inner--
--outer
Content-Type: application/pdf; name="=?ISO-2022-JP?B?` + b64(jis("見積書.pdf")) + `?="
Content-Disposition: attachment; filename*=UTF-8''%E8%AB%8B%E6%B1%82%E6%9B%B8.pdf
Content-Transfer-Encoding: base64

JVBERi0xLjQK
--outer
Content-Type: image/png
Content-ID: <img1@x>
Content-Disposition: inline

iVBORw0KGgo=
--outer
Content-Type: message/rfc822

From: inner@example.com
Subject: =?UTF-8?B?` + b64("転送された件名") + `?=
Content-Type: text/plain; charset=utf-8

転送された本文
--outer--
epilogue
`
	m := Parse([]byte(raw))
	body := m.BodyText()
	for _, want := range []string{"プレーン版の本文", "HTML版の本文", "転送された本文", "転送された件名", "inner@example.com"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q: %q", want, body)
		}
	}
	if strings.Contains(body, "preamble") || strings.Contains(body, "epilogue") {
		t.Errorf("body contains preamble/epilogue: %q", body)
	}
	names := m.AttachmentNames()
	if len(names) != 1 || names[0] != "請求書.pdf" {
		t.Errorf("attachments = %q", names)
	}
	if !m.HasAttachment() {
		t.Error("HasAttachment = false")
	}
}

func TestMultipartWithoutTerminator(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\n途中で切れたメール"
	m := Parse([]byte(raw))
	if !strings.Contains(m.BodyText(), "途中で切れたメール") {
		t.Errorf("body = %q", m.BodyText())
	}
}

func TestMultipartMissingBoundaryParam(t *testing.T) {
	raw := "Content-Type: multipart/mixed\n\n--zzz\nContent-Type: text/plain\n\nほんぶん\n--zzz--\n"
	m := Parse([]byte(raw))
	if !strings.Contains(m.BodyText(), "ほんぶん") {
		t.Errorf("body = %q", m.BodyText())
	}
}

func TestRFC2231Continuation(t *testing.T) {
	enc := url.PathEscape(jis("請求書"))
	half := len(enc) / 2
	for enc[half-1] == '%' || enc[half-2] == '%' { // %XX の途中で切らない
		half++
	}
	raw := "attachment; filename*0*=ISO-2022-JP''" + enc[:half] + "; filename*1*=" + enc[half:] + `; filename*2=".txt"`
	typ, p := parseMediaType([]byte(raw))
	if typ != "attachment" {
		t.Errorf("typ = %q", typ)
	}
	if p["filename"] != "請求書.txt" {
		t.Errorf("filename = %q (raw %s)", p["filename"], raw)
	}
}

func TestDateFallback(t *testing.T) {
	cases := []string{
		"Mon, 1 Dec 2025 10:00:00 +0900 (JST)",
		"1 Dec 2025 10:00:00 +0900",
		"Mon,  1 Dec 2025 10:00:00 JST",
		"Mon, 1 Dec 25 10:00:00 +0900",
	}
	for _, c := range cases {
		if parseDate(c).IsZero() {
			t.Errorf("parseDate(%q) failed", c)
		}
	}
	h := parseHeader([]byte("Received: from x by y; Tue, 2 Dec 2025 01:02:03 +0000\n"))
	if dateFromReceived(h).IsZero() {
		t.Error("dateFromReceived failed")
	}
}

func TestFlowed(t *testing.T) {
	raw := "Content-Type: text/plain; charset=utf-8; format=flowed; delsp=yes\n\n請求 \n書です\n"
	m := Parse([]byte(raw))
	if !strings.Contains(m.BodyText(), "請求書です") {
		t.Errorf("body = %q", m.BodyText())
	}
}
