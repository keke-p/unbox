package mailparse

import (
	"net/url"
	"sort"
	"strconv"
	"strings"

	"unbox/internal/charset"
)

// parseMediaType は Content-Type / Content-Disposition を緩く解析する。
// 値は小文字化した種類と、キーを小文字化したパラメータを返す。
// RFC 2231（filename*=、filename*0*= の分割）と、引用符内の RFC 2047（日本語メールに多い）に対応する。
func parseMediaType(raw []byte) (string, map[string]string) {
	s := string(raw)
	params := map[string]string{}
	parts := splitParams(s)
	if len(parts) == 0 {
		return "", params
	}
	typ := strings.ToLower(strings.TrimSpace(parts[0]))
	if i := strings.IndexAny(typ, " \t("); i >= 0 {
		typ = typ[:i]
	}

	type cont struct {
		idx     int
		encoded bool
		val     string
	}
	continuations := map[string][]cont{}

	for _, p := range parts[1:] {
		eq := strings.IndexByte(p, '=')
		if eq <= 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(p[:eq]))
		val := unquote(strings.TrimSpace(p[eq+1:]))
		if key == "" {
			continue
		}
		// RFC 2231: name*0*=..., name*1=..., name*=...
		if star := strings.IndexByte(key, '*'); star >= 0 {
			base := key[:star]
			rest := key[star+1:]
			encoded := strings.HasSuffix(rest, "*") || rest == ""
			rest = strings.TrimSuffix(rest, "*")
			idx := 0
			if rest != "" {
				n, err := strconv.Atoi(rest)
				if err != nil {
					continue
				}
				idx = n
			}
			continuations[base] = append(continuations[base], cont{idx, encoded, val})
			continue
		}
		if _, exists := params[key]; !exists {
			params[key] = val
		}
	}

	for base, cs := range continuations {
		sort.Slice(cs, func(i, j int) bool { return cs[i].idx < cs[j].idx })
		var cs0 string
		var buf []byte
		for i, c := range cs {
			v := c.val
			if c.encoded {
				if i == 0 {
					// charset'lang'value
					if a := strings.IndexByte(v, '\''); a >= 0 {
						if b := strings.IndexByte(v[a+1:], '\''); b >= 0 {
							cs0 = v[:a]
							v = v[a+1+b+1:]
						}
					}
				}
				if u, err := url.PathUnescape(v); err == nil {
					v = u
				}
			}
			buf = append(buf, v...)
		}
		params[base] = charset.Decode(buf, cs0)
	}
	return typ, params
}

// splitParams は ; で区切る。引用符の中の ; は区切りとみなさない。
func splitParams(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && inQuote && i+1 < len(s):
			cur.WriteByte(c)
			cur.WriteByte(s[i+1])
			i++
		case c == '"':
			inQuote = !inQuote
			cur.WriteByte(c)
		case c == ';' && !inQuote:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if strings.TrimSpace(cur.String()) != "" || len(out) == 0 {
		out = append(out, cur.String())
	}
	return out
}

func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' {
		end := strings.LastIndexByte(v, '"')
		if end > 0 {
			v = v[1:end]
		} else {
			v = v[1:]
		}
		v = strings.ReplaceAll(v, `\"`, `"`)
		v = strings.ReplaceAll(v, `\\`, `\`)
	}
	return v
}
