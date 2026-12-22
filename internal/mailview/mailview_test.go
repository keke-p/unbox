package mailview

import (
	"encoding/base64"
	"strings"
	"testing"
)

const htmlMail = `From: =?UTF-8?B?5bGx55Sw?= <yamada@example.com>
To: me@example.jp
Subject: test
Content-Type: multipart/related; boundary="b"

--b
Content-Type: text/html; charset=utf-8

<html><head><title>T</title><meta http-equiv="refresh" content="0;url=https://evil.example/">
<style>.x{color:red}</style><base href="https://evil.example/"></head>
<body onload="alert(1)">
<p style="color:blue" class="x">本文です</p>
<script>alert(2)</script>
<img src="https://tracker.example/pixel.gif" width="1">
<img src="cid:logo@x" alt="logo">
<img src="cid:missing@x">
<img srcset="https://tracker.example/a.png 2x">
<table><tr><td background="https://tracker.example/bg.png">x</td><td background="cid:logo@x">y</td></tr></table>
<a href="https://example.com/page" onclick="evil()">リンク</a>
<a href="javascript:alert(3)">js</a>
<form action="https://evil.example/"><input name="p"></form>
<iframe src="https://evil.example/"></iframe>
<svg><script>alert(4)</script></svg>
</body></html>
--b
Content-Type: image/png
Content-ID: <logo@x>
Content-Transfer-Encoding: base64

` + "iVBORw0KGgo=" + `
--b
Content-Type: application/pdf; name="doc.pdf"
Content-Disposition: attachment; filename="doc.pdf"
Content-Transfer-Encoding: base64

JVBERi0xLjQK
--b--
`

func TestSafeHTML(t *testing.T) {
	v := Build([]byte(htmlMail))
	if !v.HasHTML {
		t.Fatal("HasHTML = false")
	}
	out, blocked := v.SafeHTML()
	if blocked != 3 { // pixel.gif, srcset, td background
		t.Errorf("blocked = %d, want 3", blocked)
	}
	for _, bad := range []string{"<script", "onload", "onclick", "javascript:", "tracker.example", "evil.example",
		"<form", "<iframe", "<input", "<meta", "<base", "<title", "alert("} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
	png := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	for _, want := range []string{"本文です", `style="color:blue"`, ".x{color:red}", `src="data:image/png;base64,` + png,
		`href="https://example.com/page"`, `rel="nofollow noreferrer noopener"`, `background="data:image/png;base64,`, `target="_blank"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestSafeHTMLRemoteImages(t *testing.T) {
	raw := "Content-Type: text/html; charset=utf-8\n\n" +
		`<img src="https://tracker.example/p.gif"><img src="//cdn.example/a.png"><img src="javascript:alert(1)">` +
		`<img src="file:///etc/passwd"><img srcset="https://tracker.example/b.png 2x">` +
		`<table><tr><td background="http://img.example/bg.png">x</td></tr></table><script>alert(2)</script>` + "\n"
	v := Build([]byte(raw))
	out, blocked := v.SafeHTMLWith(true)
	if blocked != 2 { // javascript: と file: は解除しても出さない
		t.Errorf("blocked = %d, want 2", blocked)
	}
	for _, want := range []string{`src="https://tracker.example/p.gif"`, `src="https://cdn.example/a.png"`, `background="http://img.example/bg.png"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"javascript:", "file:", "srcset", "<script", "alert("} {
		if strings.Contains(out, bad) {
			t.Errorf("output contains %q:\n%s", bad, out)
		}
	}
	// 解除しなければ今までどおり
	out, blocked = v.SafeHTML()
	if blocked != 6 || strings.Contains(out, "example/") {
		t.Errorf("default: blocked = %d\n%s", blocked, out)
	}
}

func TestBuildTextAndAttachments(t *testing.T) {
	v := Build([]byte(htmlMail))
	if v.From != "山田 <yamada@example.com>" {
		t.Errorf("From = %q", v.From)
	}
	if !strings.Contains(v.Text, "本文です") {
		t.Errorf("Text = %q", v.Text)
	}
	if len(v.Attachments) != 1 || v.Attachments[0].Name != "doc.pdf" {
		t.Fatalf("attachments = %+v", v.Attachments)
	}
	p := v.Part(v.Attachments[0].Index)
	if p == nil || !strings.HasPrefix(string(p.Data), "%PDF") {
		t.Errorf("part = %+v", p)
	}
	if v.Part(0) != nil { // HTML 本文は添付ではない
		t.Error("Part(0) should be nil")
	}
	if v.Part(99) != nil || v.Part(-1) != nil {
		t.Error("out of range should be nil")
	}
}

func TestSVGNotInlined(t *testing.T) {
	raw := "Content-Type: multipart/related; boundary=b\n\n--b\nContent-Type: text/html\n\n<img src=\"cid:s\">\n--b\nContent-Type: image/svg+xml\nContent-ID: <s>\n\n<svg onload=\"alert(1)\"></svg>\n--b--\n"
	out, _ := Build([]byte(raw)).SafeHTML()
	if strings.Contains(out, "svg") || strings.Contains(out, "data:") {
		t.Errorf("svg inlined: %s", out)
	}
}
