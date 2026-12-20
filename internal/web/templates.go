package web

import (
	"bytes"
	"fmt"
	"html"
	"html/template"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var funcs = template.FuncMap{
	"date":     fmtDate,
	"fulldate": func(t time.Time) string { return t.Format("2006-01-02 (Mon) 15:04") },
	"size":     fmtSize,
	"unread":   func(flags string) bool { return !strings.ContainsRune(flags, 'S') },
	"flagged":  func(flags string) bool { return strings.ContainsRune(flags, 'F') },
	"add":      func(a, b int) int { return a + b },
	"ms":       func(d time.Duration) string { return fmt.Sprintf("%.0fms", float64(d.Microseconds())/1000) },
	"deref":    func(p *float64) float64 { return *p },
}

func (s *Server) loadTemplates() error {
	s.pages = map[string]*template.Template{}
	for _, name := range []string{"login", "enroll", "list", "message", "compose"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html")
		if err != nil {
			return fmt.Errorf("template %s: %w", name, err)
		}
		s.pages[name] = t
	}
	return nil
}

func (s *Server) render(w http.ResponseWriter, name string, d *pageData) {
	var buf bytes.Buffer
	if err := s.pages[name].Execute(&buf, d); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	buf.WriteTo(w)
}

// fmtDate は一覧用の短い日付（今日なら時刻、今年なら月日、それ以前は年月日）。
func fmtDate(t time.Time) string {
	if t.IsZero() || t.Unix() == 0 {
		return ""
	}
	now := time.Now()
	t = t.In(now.Location())
	switch {
	case t.Year() == now.Year() && t.YearDay() == now.YearDay():
		return t.Format("15:04")
	case t.Year() == now.Year():
		return t.Format("1/2")
	default:
		return t.Format("2006/01/02")
	}
}

func fmtSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

var urlRe = regexp.MustCompile(`https?://[^\s<>"'（）「」、。]+`)

// linkify はテキスト本文をエスケープし、URL をリンクにする。
func linkify(text string) template.HTML {
	var b strings.Builder
	last := 0
	for _, loc := range urlRe.FindAllStringIndex(text, -1) {
		u := strings.TrimRight(text[loc[0]:loc[1]], ".,;:!?)]}")
		end := loc[0] + len(u)
		b.WriteString(html.EscapeString(text[last:loc[0]]))
		esc := html.EscapeString(u)
		b.WriteString(`<a href="` + esc + `" target="_blank" rel="noopener noreferrer nofollow">` + esc + `</a>`)
		last = end
	}
	b.WriteString(html.EscapeString(text[last:]))
	return template.HTML(b.String())
}
