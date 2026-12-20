package compose

import (
	"net/mail"
	"strings"
	"testing"

	"unbox/internal/mailparse"
	"unbox/internal/mailview"
)

var ids = []*mail.Address{{Name: "alice", Address: "alice@example.jp"}, {Name: "alice", Address: "alice@example.net"}}

func TestBuildRoundTrip(t *testing.T) {
	d := &Draft{
		From:        ids[0],
		To:          []*mail.Address{{Name: "山田 太郎", Address: "taro@example.com"}},
		Cc:          []*mail.Address{{Address: "cc@example.com"}},
		Bcc:         []*mail.Address{{Address: "secret@example.com"}},
		Subject:     "請求書の件\r\nBcc: injected@example.com",
		Body:        "本文です。\n二行目 =テスト\n",
		InReplyTo:   "<orig@x>",
		References:  []string{"<root@x>", "<orig@x>"},
		Attachments: []Attachment{{Name: "見積書.pdf", Type: "application/pdf", Data: []byte("%PDF-1.4\n")}},
	}
	raw, err := d.Build()
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if strings.Contains(s, "secret@example.com") || strings.Contains(s, "\r\nBcc:") {
		t.Errorf("Bcc leaked or header injected:\n%s", s)
	}
	m := mailparse.Parse(raw)
	if m.Subject != "請求書の件 Bcc: injected@example.com" {
		t.Errorf("Subject = %q", m.Subject)
	}
	if !strings.Contains(m.To, "山田 太郎") || !strings.Contains(m.To, "taro@example.com") || m.Cc != "cc@example.com" {
		t.Errorf("To = %q Cc = %q", m.To, m.Cc)
	}
	if !strings.Contains(m.BodyText(), "二行目 =テスト") {
		t.Errorf("body = %q", m.BodyText())
	}
	if names := m.AttachmentNames(); len(names) != 1 || names[0] != "見積書.pdf" {
		t.Errorf("attachments = %v", names)
	}
	if m.InReplyTo != "<orig@x>" || len(m.References) != 2 || !strings.HasSuffix(m.MessageID, "@example.jp>") {
		t.Errorf("ids: %q %v %q", m.InReplyTo, m.References, m.MessageID)
	}
	if got := d.Recipients(); len(got) != 3 {
		t.Errorf("recipients = %v", got)
	}
	for _, line := range strings.Split(s, "\r\n") {
		if len(line) > 998 {
			t.Errorf("line too long: %d", len(line))
		}
	}
}

func TestParseAddresses(t *testing.T) {
	list, err := ParseAddresses("山田 太郎 <taro@example.com>、b@example.com; \"Sato, Hanako\" <h@example.com>\nc@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 4 || list[0].Name != "山田 太郎" || list[2].Address != "h@example.com" {
		t.Errorf("list = %v", list)
	}
	if _, err := ParseAddresses("not an address"); err == nil {
		t.Error("expected error")
	}
	if l, err := ParseAddresses("  "); err != nil || l != nil {
		t.Error("empty should be nil")
	}
}

const orig = "From: 山田 <taro@example.com>\nTo: alice@example.net, other@example.com\nCc: cc@example.com, alice@example.jp\n" +
	"Reply-To: replies@example.com\nSubject: Re: 打ち合わせ\nDate: Mon, 1 Dec 2025 10:00:00 +0900\nMessage-ID: <orig@x>\n" +
	"References: <root@x>\n\n一行目\n> 以前の引用\n"

func TestReply(t *testing.T) {
	v := mailview.Build([]byte(orig))
	d := Reply(v, false, ids)
	if d.From.Address != "alice@example.net" { // 宛先に入っている方のアドレス
		t.Errorf("From = %v", d.From)
	}
	if len(d.To) != 1 || d.To[0].Address != "replies@example.com" || len(d.Cc) != 0 {
		t.Errorf("To = %v Cc = %v", d.To, d.Cc)
	}
	if d.Subject != "Re: 打ち合わせ" {
		t.Errorf("Subject = %q", d.Subject)
	}
	if d.InReplyTo != "<orig@x>" || strings.Join(d.References, " ") != "<root@x> <orig@x>" {
		t.Errorf("refs: %q %v", d.InReplyTo, d.References)
	}
	if !strings.Contains(d.Body, "> 一行目\n>> 以前の引用") || !strings.Contains(d.Body, "山田 さんは書きました:") {
		t.Errorf("Body = %q", d.Body)
	}

	all := Reply(v, true, ids)
	var cc []string
	for _, a := range all.Cc {
		cc = append(cc, a.Address)
	}
	if strings.Join(cc, ",") != "other@example.com,cc@example.com" { // 自分のアドレスは除く
		t.Errorf("reply-all Cc = %v", cc)
	}
}

func TestReplyToOwnMessage(t *testing.T) {
	raw := "From: alice <alice@example.jp>\nTo: friend@example.com\nSubject: hi\nMessage-ID: <m@x>\n\nbody\n"
	d := Reply(mailview.Build([]byte(raw)), false, ids)
	if len(d.To) != 1 || d.To[0].Address != "friend@example.com" {
		t.Errorf("To = %v", d.To)
	}
}

func TestForward(t *testing.T) {
	d := Forward(mailview.Build([]byte(orig)), ids)
	if d.Subject != "Fwd: Re: 打ち合わせ" || !strings.Contains(d.Body, "転送メッセージ") || !strings.Contains(d.Body, "一行目") {
		t.Errorf("forward: %q %q", d.Subject, d.Body)
	}
	if len(d.To) != 0 {
		t.Errorf("forward To should be empty: %v", d.To)
	}
}
