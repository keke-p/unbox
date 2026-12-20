package mailparse

import (
	"bytes"
	"encoding/base64"
	"regexp"
	"strings"

	"unbox/internal/charset"
)

// encodedWord は RFC 2047 の encoded-word。実際のメールでは前後に空白がない・
// 引用符の中にある・本文に ? が混じるなど規格外のものが多いので、緩く拾う。
var encodedWord = regexp.MustCompile(`=\?([^?\s]+)\?([BbQq])\?([^?]*)\?=`)

// DecodeHeader は生のヘッダ値を UTF-8 の文字列にする。
//
//   - encoded-word をデコードする。隣り合う encoded-word の間の空白は取り除く。
//   - 同じ文字コードの encoded-word が続くときは、バイト列を連結してから文字コード変換する
//     （マルチバイト文字が encoded-word の境目で分断されているメールに対応）。
//   - encoded-word 以外の 8bit の生バイトは推定して変換する（fallback が空でなければそれを優先）。
func DecodeHeader(raw []byte, fallback string) string {
	if len(raw) == 0 {
		return ""
	}
	locs := encodedWord.FindAllSubmatchIndex(raw, -1)
	if len(locs) == 0 {
		return decodePlain(raw, fallback)
	}

	var out strings.Builder
	var pendCharset string
	var pend []byte
	flush := func() {
		if pend != nil {
			out.WriteString(charset.Decode(pend, pendCharset))
			pend, pendCharset = nil, ""
		}
	}

	pos := 0
	for _, m := range locs {
		gap := raw[pos:m[0]]
		if len(bytes.Trim(gap, " \t\r\n")) > 0 || pend == nil {
			flush()
			out.WriteString(decodePlain(gap, fallback))
		}
		cs := string(raw[m[2]:m[3]])
		if i := strings.IndexByte(cs, '*'); i >= 0 { // RFC 2231 の言語指定 (=?utf-8*ja?...)
			cs = cs[:i]
		}
		enc := raw[m[4]]
		text := raw[m[6]:m[7]]
		var dec []byte
		if enc == 'B' || enc == 'b' {
			dec = lenientBase64(text)
		} else {
			dec = decodeQ(text)
		}
		if pend != nil && !strings.EqualFold(cs, pendCharset) {
			flush()
		}
		pendCharset = cs
		pend = append(pend, dec...)
		pos = m[1]
	}
	flush()
	out.WriteString(decodePlain(raw[pos:], fallback))
	return out.String()
}

func decodePlain(b []byte, fallback string) string {
	if len(b) == 0 {
		return ""
	}
	if fallback != "" {
		return charset.Decode(b, fallback)
	}
	return charset.Guess(b)
}

// decodeQ は RFC 2047 の Q エンコードを解く。不正な =XX はそのまま残す。
func decodeQ(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c == '_':
			out = append(out, ' ')
		case c == '=' && i+2 < len(b) && isHex(b[i+1]) && isHex(b[i+2]):
			out = append(out, unhex(b[i+1])<<4|unhex(b[i+2]))
			i += 2
		default:
			out = append(out, c)
		}
	}
	return out
}

// lenientBase64 は空白・不正な文字・欠けたパディングに耐える base64 デコード。
func lenientBase64(b []byte) []byte {
	clean := make([]byte, 0, len(b))
	for _, c := range b {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/':
			clean = append(clean, c)
		case c == '-': // URL-safe 系の混入
			clean = append(clean, '+')
		case c == '_':
			clean = append(clean, '/')
		case c == '=':
			// パディング以降は無視する（途中に = があるのは連結された base64）
			// 4の倍数で区切られていれば、その位置から次のブロックとして続ける
			if len(clean)%4 != 0 {
				// パディング位置：ここまでを確定させる
				for len(clean)%4 != 0 {
					clean = append(clean, '=')
				}
			}
		}
	}
	// 連結された base64 を 4 文字単位で処理する
	var out []byte
	for start := 0; start < len(clean); {
		end := start
		for end < len(clean) && clean[end] != '=' {
			end++
		}
		chunk := clean[start:end]
		if len(chunk)%4 == 1 {
			chunk = chunk[:len(chunk)-1]
		}
		if d, err := base64.RawStdEncoding.DecodeString(string(chunk)); err == nil {
			out = append(out, d...)
		}
		for end < len(clean) && clean[end] == '=' {
			end++
		}
		start = end
	}
	return out
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}
