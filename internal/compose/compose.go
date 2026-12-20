// Package compose は送信するメールを組み立てる（新規・返信・全員に返信・転送）。
//
// 本文は UTF-8（quoted-printable）、件名・表示名は RFC 2047、添付のファイル名は RFC 2231 でエンコードする。
// ヘッダには利用者の入力が入るので、改行を必ず取り除く（ヘッダインジェクション対策）。
package compose

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"
)

// Attachment は添付ファイル。
type Attachment struct {
	Name string
	Type string
	Data []byte
}

// Draft は送信するメール。
type Draft struct {
	From        *mail.Address
	To, Cc, Bcc []*mail.Address
	Subject     string
	Body        string
	InReplyTo   string
	References  []string
	Attachments []Attachment
	Date        time.Time
	MessageID   string
}

// ParseAddresses は入力欄の宛先を解析する。区切りはカンマのほか、セミコロン・読点・改行も受け付ける。
func ParseAddresses(s string) ([]*mail.Address, error) {
	s = strings.NewReplacer("；", ",", ";", ",", "、", ",", "，", ",", "\r\n", ",", "\n", ",").Replace(s)
	var parts []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return nil, nil
	}
	// 表示名に , を含む "山田, 太郎" <a@b> のような書き方は、カンマで割る前の形で試す
	if list, err := mail.ParseAddressList(strings.Join(parts, ", ")); err == nil {
		return list, nil
	}
	var out []*mail.Address
	for _, p := range parts {
		a, err := mail.ParseAddress(p)
		if err != nil {
			return nil, fmt.Errorf("宛先が正しくありません: %q", p)
		}
		out = append(out, a)
	}
	return out, nil
}

// Recipients は封筒の宛先（To / Cc / Bcc のアドレス、重複なし）。
func (d *Draft) Recipients() []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]*mail.Address{d.To, d.Cc, d.Bcc} {
		for _, a := range list {
			k := strings.ToLower(a.Address)
			if !seen[k] {
				seen[k] = true
				out = append(out, a.Address)
			}
		}
	}
	return out
}

func clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == 0 {
			return ' '
		}
		return r
	}, s))
}

func encodeWord(s string) string {
	s = clean(s)
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return mime.BEncoding.Encode("UTF-8", s)
		}
	}
	return s
}

func addrList(list []*mail.Address) string {
	parts := make([]string, len(list))
	for i, a := range list {
		addr := &mail.Address{Name: clean(a.Name), Address: clean(a.Address)}
		if addr.Name == "" {
			parts[i] = addr.Address
		} else {
			parts[i] = addr.String()
		}
	}
	return strings.Join(parts, ",\r\n ")
}

func randomID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Build はメールのバイト列を作る。Bcc ヘッダは含めない。
func (d *Draft) Build() ([]byte, error) {
	if d.From == nil || d.From.Address == "" {
		return nil, errors.New("差出人がありません")
	}
	if len(d.To)+len(d.Cc)+len(d.Bcc) == 0 {
		return nil, errors.New("宛先がありません")
	}
	if d.Date.IsZero() {
		d.Date = time.Now()
	}
	if d.MessageID == "" {
		domain := d.From.Address[strings.LastIndexByte(d.From.Address, '@')+1:]
		d.MessageID = fmt.Sprintf("<%d.%s@%s>", d.Date.Unix(), randomID(), clean(domain))
	}

	var b bytes.Buffer
	h := func(k, v string) {
		if v != "" {
			b.WriteString(k + ": " + v + "\r\n")
		}
	}
	h("Date", d.Date.Format(time.RFC1123Z))
	h("From", addrList([]*mail.Address{d.From}))
	h("To", addrList(d.To))
	h("Cc", addrList(d.Cc))
	h("Subject", encodeWord(d.Subject))
	h("Message-ID", clean(d.MessageID))
	h("In-Reply-To", clean(d.InReplyTo))
	if len(d.References) > 0 {
		refs := make([]string, len(d.References))
		for i, r := range d.References {
			refs[i] = clean(r)
		}
		h("References", strings.Join(refs, "\r\n "))
	}
	h("MIME-Version", "1.0")

	body := qpBody(d.Body)
	if len(d.Attachments) == 0 {
		h("Content-Type", "text/plain; charset=UTF-8")
		h("Content-Transfer-Encoding", "quoted-printable")
		b.WriteString("\r\n")
		b.Write(body)
		return b.Bytes(), nil
	}

	boundary := "=_unbox_" + randomID()
	h("Content-Type", mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": boundary}))
	b.WriteString("\r\nThis is a multi-part message in MIME format.\r\n")
	b.WriteString("--" + boundary + "\r\n")
	b.WriteString("Content-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	b.Write(body)
	for _, a := range d.Attachments {
		ct := a.Type
		if _, _, err := mime.ParseMediaType(ct); err != nil || ct == "" {
			ct = "application/octet-stream"
		}
		name := clean(a.Name)
		if name == "" {
			name = "attachment"
		}
		b.WriteString("\r\n--" + boundary + "\r\n")
		b.WriteString("Content-Type: " + mime.FormatMediaType(ct, map[string]string{"name": name}) + "\r\n")
		b.WriteString("Content-Disposition: " + mime.FormatMediaType("attachment", map[string]string{"filename": name}) + "\r\n")
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		enc := base64.StdEncoding.EncodeToString(a.Data)
		for len(enc) > 76 {
			b.WriteString(enc[:76] + "\r\n")
			enc = enc[76:]
		}
		b.WriteString(enc + "\r\n")
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.Bytes(), nil
}

func qpBody(s string) []byte {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	w.Write([]byte(strings.ReplaceAll(s, "\n", "\r\n")))
	w.Close()
	return buf.Bytes()
}
