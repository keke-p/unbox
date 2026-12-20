package mailparse

import (
	"bytes"
	"strings"
)

// Field はヘッダの1行（折り返しを解いたもの）。Value は生のバイト列（未デコード）。
type Field struct {
	Key   string // 元の綴り
	Value []byte
}

// Header は出現順を保ったヘッダ。キーの比較は大文字小文字を区別しない。
type Header []Field

// Get は key の最初の値（生バイト列を文字列にしたもの）を返す。
func (h Header) Get(key string) string {
	for _, f := range h {
		if strings.EqualFold(f.Key, key) {
			return string(f.Value)
		}
	}
	return ""
}

// GetBytes は key の最初の値を返す。
func (h Header) GetBytes(key string) []byte {
	for _, f := range h {
		if strings.EqualFold(f.Key, key) {
			return f.Value
		}
	}
	return nil
}

// Values は key のすべての値を返す。
func (h Header) Values(key string) []string {
	var out []string
	for _, f := range h {
		if strings.EqualFold(f.Key, key) {
			out = append(out, string(f.Value))
		}
	}
	return out
}

// Has は key が存在するかを返す。
func (h Header) Has(key string) bool {
	for _, f := range h {
		if strings.EqualFold(f.Key, key) {
			return true
		}
	}
	return false
}

// splitMessage はメッセージをヘッダ部と本文に分ける。区切りは最初の空行。
// 空行がなければ全体をヘッダとみなす。先頭が空行ならヘッダなし。
func splitMessage(raw []byte) (head, body []byte) {
	if len(raw) > 0 && (raw[0] == '\n' || bytes.HasPrefix(raw, []byte("\r\n"))) {
		if raw[0] == '\n' {
			return nil, raw[1:]
		}
		return nil, raw[2:]
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\n' {
			continue
		}
		j := i + 1
		if j < len(raw) && raw[j] == '\r' {
			j++
		}
		if j < len(raw) && raw[j] == '\n' {
			return raw[:i+1], raw[j+1:]
		}
		if j >= len(raw) {
			return raw, nil
		}
	}
	return raw, nil
}

// parseHeader は折り返しを解いてフィールドに分ける。不正な行は読み飛ばす。
func parseHeader(head []byte) Header {
	var h Header
	lines := bytes.Split(head, []byte("\n"))
	for idx, line := range lines {
		line = bytes.TrimRight(line, "\r")
		if len(line) == 0 {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(h) > 0 {
				last := &h[len(h)-1]
				// 折り返しは改行を取り除いて空白1つに（RFC 5322 の unfolding）
				last.Value = append(last.Value, ' ')
				last.Value = append(last.Value, bytes.TrimLeft(line, " \t")...)
			}
			continue
		}
		// mbox の区切り行（"From " で始まる）を読み飛ばす
		if idx == 0 && bytes.HasPrefix(line, []byte("From ")) {
			continue
		}
		colon := bytes.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := string(bytes.TrimRight(line[:colon], " \t"))
		if strings.ContainsAny(key, " \t") {
			continue
		}
		val := bytes.TrimLeft(line[colon+1:], " \t")
		h = append(h, Field{Key: key, Value: append([]byte(nil), val...)})
	}
	for i := range h {
		h[i].Value = bytes.TrimRight(h[i].Value, " \t")
	}
	return h
}
