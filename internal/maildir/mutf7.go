package maildir

import (
	"encoding/base64"
	"strings"
	"unicode/utf16"
)

var mutf7Enc = base64.NewEncoding("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+,").WithPadding(base64.NoPadding)

// DecodeMUTF7 は IMAP の修正UTF-7（RFC 3501 5.1.3）を UTF-8 にする。
// 不正な部分はそのまま残す（フォルダ名の表示用なので、失敗させない）。
func DecodeMUTF7(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		if c != '&' {
			b.WriteByte(c)
			i++
			continue
		}
		end := strings.IndexByte(s[i+1:], '-')
		if end < 0 {
			b.WriteString(s[i:])
			break
		}
		enc := s[i+1 : i+1+end]
		i += end + 2
		if enc == "" {
			b.WriteByte('&')
			continue
		}
		raw, err := mutf7Enc.DecodeString(enc)
		if err != nil || len(raw)%2 != 0 {
			b.WriteString("&" + enc + "-")
			continue
		}
		u := make([]uint16, len(raw)/2)
		for j := range u {
			u[j] = uint16(raw[2*j])<<8 | uint16(raw[2*j+1])
		}
		b.WriteString(string(utf16.Decode(u)))
	}
	return b.String()
}

// EncodeMUTF7 は UTF-8 を IMAP の修正UTF-7 にする。
func EncodeMUTF7(s string) string {
	var b strings.Builder
	var pending []rune
	flush := func() {
		if len(pending) == 0 {
			return
		}
		u := utf16.Encode(pending)
		raw := make([]byte, 2*len(u))
		for j, v := range u {
			raw[2*j] = byte(v >> 8)
			raw[2*j+1] = byte(v)
		}
		b.WriteByte('&')
		b.WriteString(mutf7Enc.EncodeToString(raw))
		b.WriteByte('-')
		pending = pending[:0]
	}
	for _, r := range s {
		if r >= 0x20 && r <= 0x7e {
			flush()
			if r == '&' {
				b.WriteString("&-")
			} else {
				b.WriteRune(r)
			}
			continue
		}
		pending = append(pending, r)
	}
	flush()
	return b.String()
}

// DecodeMUTF7Path は / 区切りの各要素をデコードする。
func DecodeMUTF7Path(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = DecodeMUTF7(parts[i])
	}
	return strings.Join(parts, "/")
}
