package compose

import (
	"net/mail"
	"regexp"
	"strings"
	"time"

	"unbox/internal/mailparse"
	"unbox/internal/mailview"
)

var replyPrefix = regexp.MustCompile(`(?i)^\s*(re|ｒｅ|返信)\s*(\[\d+\])?\s*[:：]\s*`)
var fwdPrefix = regexp.MustCompile(`(?i)^\s*(fwd?|ｆｗｄ?|転送)\s*[:：]\s*`)

// PickIdentity は元のメールの宛先に含まれる自分のアドレスを差出人にする。無ければ先頭。
func PickIdentity(m *mailparse.Message, ids []*mail.Address) *mail.Address {
	if len(ids) == 0 {
		return nil
	}
	// To → Cc → 配送先の順に、自分のアドレスを探す
	for _, hay := range []string{m.To, m.Cc, m.Header.Get("Delivered-To") + " " + m.Header.Get("X-Original-To")} {
		for _, a := range parseList(hay) {
			for _, id := range ids {
				if strings.EqualFold(a.Address, id.Address) {
					return id
				}
			}
		}
	}
	return ids[0]
}

func parseList(s string) []*mail.Address {
	list, err := ParseAddresses(s)
	if err != nil {
		// 壊れたヘッダは、アドレスの形だけ拾う
		var out []*mail.Address
		for _, a := range addrRe.FindAllString(s, -1) {
			out = append(out, &mail.Address{Address: a})
		}
		return out
	}
	return list
}

var addrRe = regexp.MustCompile(`[A-Za-z0-9!#$%&'*+/=?^_{|}~.\-]+@[A-Za-z0-9.\-]+`)

func isSelf(a *mail.Address, ids []*mail.Address) bool {
	for _, id := range ids {
		if strings.EqualFold(id.Address, a.Address) {
			return true
		}
	}
	return false
}

func dedupe(list []*mail.Address, skip map[string]bool) []*mail.Address {
	var out []*mail.Address
	for _, a := range list {
		k := strings.ToLower(a.Address)
		if k == "" || skip[k] {
			continue
		}
		skip[k] = true
		out = append(out, a)
	}
	return out
}

// Reply は返信（all なら全員に返信）の下書きを作る。
func Reply(v *mailview.View, all bool, ids []*mail.Address) *Draft {
	m := v.Msg
	d := &Draft{From: PickIdentity(m, ids)}

	to := parseList(v.ReplyTo)
	if len(to) == 0 {
		to = parseList(m.From)
	}
	skip := map[string]bool{}
	for _, id := range ids {
		skip[strings.ToLower(id.Address)] = true
	}
	// 自分が送ったメールへの返信は、元の宛先に送る
	if len(to) > 0 && isSelf(to[0], ids) {
		to = parseList(m.To)
	}
	d.To = dedupe(to, skip)
	if all {
		d.Cc = dedupe(append(parseList(m.To), parseList(m.Cc)...), skip)
	}

	d.Subject = "Re: " + replyPrefix.ReplaceAllString(m.Subject, "")
	d.InReplyTo = m.MessageID
	d.References = append(append([]string{}, m.References...), m.MessageID)
	if len(d.References) > 20 { // 長くなりすぎないよう、最初と最近のものだけ残す
		d.References = append(d.References[:1], d.References[len(d.References)-19:]...)
	}
	d.Body = "\n\n" + attribution(v) + "\n" + quote(v.Text)
	return d
}

// Forward は転送の下書きを作る。元のメールの添付ファイルは呼び出し側で付ける。
func Forward(v *mailview.View, ids []*mail.Address) *Draft {
	m := v.Msg
	d := &Draft{From: PickIdentity(m, ids)}
	d.Subject = "Fwd: " + fwdPrefix.ReplaceAllString(m.Subject, "")
	var b strings.Builder
	b.WriteString("\n\n---------- 転送メッセージ ----------\n")
	b.WriteString("From: " + m.From + "\n")
	if !m.Date.IsZero() {
		b.WriteString("Date: " + m.Date.Local().Format("2006-01-02 (Mon) 15:04") + "\n")
	}
	b.WriteString("Subject: " + m.Subject + "\n")
	if m.To != "" {
		b.WriteString("To: " + m.To + "\n")
	}
	if m.Cc != "" {
		b.WriteString("Cc: " + m.Cc + "\n")
	}
	b.WriteString("\n" + v.Text + "\n")
	d.Body = b.String()
	return d
}

func attribution(v *mailview.View) string {
	name := v.Msg.From
	if list := parseList(v.Msg.From); len(list) > 0 {
		if list[0].Name != "" {
			name = list[0].Name
		} else {
			name = list[0].Address
		}
	}
	if v.Msg.Date.IsZero() {
		return name + " さんは書きました:"
	}
	t := v.Msg.Date.In(time.Local)
	wd := []string{"日", "月", "火", "水", "木", "金", "土"}[t.Weekday()]
	return t.Format("2006年1月2日") + "(" + wd + ") " + t.Format("15:04") + " " + name + " さんは書きました:"
}

func quote(text string) string {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, ">") {
			lines[i] = ">" + l
		} else {
			lines[i] = "> " + l
		}
	}
	return strings.Join(lines, "\n") + "\n"
}
