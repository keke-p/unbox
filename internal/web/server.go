// Package web は読み取り専用の Web UI（段階2）を提供する。
//
// サーバー側で HTML を組み立て、JS はパスキーの操作にだけ使う（SPEC 6章）。
// このプロセスは IMAP / SMTP の認証情報を持たない（SPEC 3章）。
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"unbox/internal/auth"
	"unbox/internal/index"
	"unbox/internal/judge"
	"unbox/internal/maildir"
	"unbox/internal/mailview"
	"unbox/internal/ops"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const pageSize = 50

// Server は Web UI。
type Server struct {
	Index         *index.DB
	Auth          *auth.Auth
	MailDir       string
	SearchExclude []string
	AppName       string

	// 段階3：操作と送信（nil なら操作のボタンを出さない）
	Ops            *ops.Client
	Identities     []*mail.Address // 差出人の候補（先頭が既定）
	TrashFolder    string          // ゴミ箱（IMAP 名）。この中での削除は完全に消す
	MarkReadOnOpen bool
	Judge          *judge.Store // 迷惑メール判定の記録（nil なら表示しない）

	pages map[string]*template.Template
}

// Handler はルーティングを組み立てる。
func (s *Server) Handler() (http.Handler, error) {
	if err := s.loadTemplates(); err != nil {
		return nil, err
	}
	mux := http.NewServeMux()

	// 認証なしで見えるもの（中身は返さない）。Traefik の前段の認証もここは通す（SPEC 7章）。
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheStatic(http.FileServerFS(static))))
	mux.HandleFunc("GET /manifest.webmanifest", s.serveStaticFile(static, "manifest.webmanifest", "application/manifest+json"))
	mux.HandleFunc("GET /sw.js", s.serveStaticFile(static, "sw.js", "text/javascript"))
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("GET /enroll", s.enrollPage)
	s.Auth.Register(mux)

	// ログインが必要なもの
	authed := http.NewServeMux()
	authed.HandleFunc("GET /{$}", s.home)
	authed.HandleFunc("GET /folder/{id}", s.folder)
	authed.HandleFunc("GET /search", s.search)
	authed.HandleFunc("GET /m/{id}", s.message)
	authed.HandleFunc("GET /open", s.open)
	authed.HandleFunc("GET /m/{id}/html", s.messageHTML)
	authed.HandleFunc("GET /m/{id}/att/{n}", s.attachment)
	authed.HandleFunc("GET /m/{id}/raw", s.raw)
	authed.HandleFunc("POST /m/{id}/do", s.action)
	authed.HandleFunc("GET /compose", s.composePage)
	authed.HandleFunc("POST /send", s.send)
	mux.Handle("/", s.Auth.Require(authed))

	return securityHeaders(accessLog(mux)), nil
}

// ---- 共通の応答ヘッダ

// pageCSP は通常の画面の CSP。インラインのスクリプト・スタイルも禁止する。
const pageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"frame-src 'self'; manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// frameCSP はメール本文（iframe の中身）の CSP。外部リソースは一切読ませない。
const frameCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox allow-popups allow-popups-to-escape-sandbox"

// frameCSPImages は、利用者がそのメールで外部画像を解除したときの CSP。許すのは画像だけ（フォント・スタイルシートなどは読ませない）。
const frameCSPImages = "default-src 'none'; style-src 'unsafe-inline'; img-src data: https: http:; font-src data:; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox allow-popups allow-popups-to-escape-sandbox"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", pageCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// no-referrer だと Chrome はフォームの POST に Origin: null を付け、Origin の検査で弾かれる。
		// same-origin なら外部のサイトにはリファラーを送らない。
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), interest-cohort=()")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func cacheStatic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// accessLog はアクセスを記録する。クエリ文字列（検索語）は記録しない（SPEC 7章）。
func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		defer func() {
			if v := recover(); v != nil {
				log.Printf("panic: %v", v)
				http.Error(sw, "internal error", http.StatusInternalServerError)
			}
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, sw.status, time.Since(start).Round(time.Millisecond))
		}()
		next.ServeHTTP(sw, r)
	})
}

func (s *Server) serveStaticFile(fsys fs.FS, name, ctype string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(b)
	}
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.Index.SQL().PingContext(ctx); err != nil {
		http.Error(w, "unhealthy", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Write([]byte("ok\n"))
}

// ---- 画面

type pageData struct {
	App     string
	Title   string
	CSRF    string
	Folders []index.FolderInfo
	Current int64
	Query   string
	Error   string
	Notice  string
	Next    string
	CanOps  bool

	// 一覧
	Hits    []index.Hit
	Total   int
	Page    int
	Pages   int
	PrevURL string
	NextURL string
	Elapsed time.Duration

	// 閲覧
	Msg      *index.Hit
	View     *mailview.View
	Mode     string // html / text
	Blocked  int
	Images   bool // 外部画像を今回だけ表示する（?images=1）
	Body     template.HTML
	InTrash  bool
	Verdict  *judge.Verdict
	NewerMsg *index.Hit // 一覧で1つ上（新しい）のメール
	OlderMsg *index.Hit // 一覧で1つ下（古い）のメール

	// 作成
	Compose *composeForm
}

func (s *Server) base(r *http.Request, title string) (*pageData, error) {
	folders, err := s.Index.Folders(r.Context())
	if err != nil {
		return nil, err
	}
	return &pageData{App: s.AppName, Title: title, CSRF: auth.CSRFToken(r.Context()), Folders: folders,
		CanOps: s.Ops != nil, Notice: noticeText(r.URL.Query().Get("notice")), Error: errorText(r.URL.Query().Get("err"))}, nil
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, "login", &pageData{App: s.AppName, Title: "ログイン", Next: auth.SafeNext(r.URL.Query().Get("next"))})
}

func (s *Server) enrollPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, "enroll", &pageData{App: s.AppName, Title: "パスキーの登録"})
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	folders, err := s.Index.Folders(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if len(folders) == 0 {
		d := &pageData{App: s.AppName, Title: "メール", CSRF: auth.CSRFToken(r.Context()), Error: "フォルダがありません。unbox index を実行してください。"}
		s.render(w, "list", d)
		return
	}
	target := fmt.Sprintf("/folder/%d", folders[0].ID)
	if n := r.URL.Query().Get("notice"); n != "" {
		target += "?notice=" + url.QueryEscape(n)
	} else if e := r.URL.Query().Get("err"); e != "" {
		target += "?err=" + url.QueryEscape(e)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func pageParam(r *http.Request) int {
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if p < 1 {
		p = 1
	}
	return p
}

func (s *Server) folder(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.base(r, "")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	for _, f := range d.Folders {
		if f.ID == id {
			d.Title = f.Name
		}
	}
	if d.Title == "" {
		http.NotFound(w, r)
		return
	}
	d.Current = id
	page := pageParam(r)
	res, err := s.Index.Search(r.Context(), &index.Query{FolderID: id},
		index.SearchOptions{Limit: pageSize, Offset: (page - 1) * pageSize})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.fillList(d, res, page, func(p int) string { return fmt.Sprintf("/folder/%d?page=%d", id, p) })
	s.render(w, "list", d)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	d, err := s.base(r, "検索")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	d.Query = q
	if q == "" {
		s.render(w, "list", d)
		return
	}
	page := pageParam(r)
	res, err := s.Index.SearchString(r.Context(), q, index.SearchOptions{
		Limit: pageSize, Offset: (page - 1) * pageSize, DefaultExclude: s.SearchExclude})
	if err != nil {
		d.Error = err.Error()
		s.render(w, "list", d)
		return
	}
	d.Title = "検索: " + q
	s.fillList(d, res, page, func(p int) string { return "/search?q=" + url.QueryEscape(q) + "&page=" + strconv.Itoa(p) })
	s.render(w, "list", d)
}

func (s *Server) fillList(d *pageData, res *index.Result, page int, link func(int) string) {
	d.Hits, d.Total, d.Page, d.Elapsed = res.Hits, res.Total, page, res.Elapsed
	d.Pages = (res.Total + pageSize - 1) / pageSize
	if page > 1 {
		d.PrevURL = link(page - 1)
	}
	if page < d.Pages {
		d.NextURL = link(page + 1)
	}
}

// loadMessage は ID のメールを索引から引き、Maildir のファイルを読む。
func (s *Server) loadMessage(r *http.Request) (*index.Hit, []byte, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, nil, index.ErrNotFound
	}
	h, err := s.Index.Message(r.Context(), id)
	if err != nil {
		return nil, nil, err
	}
	raw, err := readMaildirFile(s.MailDir, h.FolderPath, h.Path)
	if err != nil {
		return nil, nil, err
	}
	return h, raw, nil
}

// readMaildirFile はメールのファイルを読む。索引のあとでフラグが変わってファイル名が変わっていたら、
// 同じキーのファイルを cur/ と new/ から探す。ルートの外は読まない。
func readMaildirFile(root, folder, rel string) ([]byte, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	inside := func(p string) bool {
		rp, err := filepath.Rel(rootAbs, p)
		return err == nil && rp != ".." && !strings.HasPrefix(rp, ".."+string(filepath.Separator)) && !filepath.IsAbs(rp)
	}
	p := filepath.Join(rootAbs, filepath.FromSlash(rel))
	if !inside(p) {
		return nil, index.ErrNotFound
	}
	b, err := os.ReadFile(p)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return b, err
	}
	key, _, _ := maildir.ParseFilename(path.Base(rel))
	dir := filepath.Join(rootAbs, filepath.FromSlash(folder))
	if !inside(dir) {
		return nil, index.ErrNotFound
	}
	for _, sub := range []string{"cur", "new"} {
		ents, _ := os.ReadDir(filepath.Join(dir, sub))
		for _, e := range ents {
			if k, _, _ := maildir.ParseFilename(e.Name()); k == key {
				return os.ReadFile(filepath.Join(dir, sub, e.Name()))
			}
		}
	}
	return nil, index.ErrNotFound
}

func (s *Server) message(w http.ResponseWriter, r *http.Request) {
	h, raw, err := s.loadMessage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.markRead(r.Context(), h) // 未読の件数にも反映するため、base より先に行う
	d, err := s.base(r, h.Subject)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	v := mailview.Build(raw)
	d.Msg, d.View, d.Current = h, v, folderIDByPath(d.Folders, h.FolderPath)
	if d.Title == "" {
		d.Title = "(件名なし)"
	}
	d.Mode = r.URL.Query().Get("view")
	if d.Mode != "text" && d.Mode != "html" {
		d.Mode = "text"
		if v.HasHTML {
			d.Mode = "html"
		}
	}
	if d.Mode == "html" {
		d.Images = r.URL.Query().Get("images") == "1"
		_, d.Blocked = v.SafeHTML()
	} else {
		d.Body = linkify(v.Text)
	}
	d.InTrash = s.isTrash(h.FolderPath, h.FolderName)
	s.fillNeighbors(r, d)
	if s.Judge != nil && h.MKey != "" {
		if vd, err := s.Judge.Get(r.Context(), h.MKey); err == nil {
			d.Verdict = vd
		}
	}
	s.render(w, "message", d)
}

// markRead は、開いたメールを既読にする。索引はその場で変え（一覧や件数にすぐ出る）、VPS へは裏で送って表示を待たせない。
func (s *Server) markRead(ctx context.Context, h *index.Hit) {
	if s.Ops == nil || !s.MarkReadOnOpen {
		return
	}
	seen := strings.ContainsRune(h.Flags, 'S')
	if seen && maildir.PathSeen(h.Path) {
		return
	}
	if !seen {
		if err := s.Index.SetSeen(ctx, h.ID, true); err != nil {
			log.Printf("mark read in index: %v", err)
		} else {
			h.Flags += "S"
		}
	}
	// 索引だけ既読でファイルがまだ未読のときも送る（前に VPS へ送れなかった場合のやり直し）。
	ref := refOf(h)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := s.Ops.Flags(ctx, ref, []string{"seen"}, nil); err != nil {
			log.Printf("mark read: %v", err)
		}
	}()
}

// fillNeighbors はスワイプで開く前後のメールを探す。検索結果から開いたとき（?q=）は検索結果の順、それ以外はフォルダの順。
// 見つけられなくてもメールは表示する。
func (s *Server) fillNeighbors(r *http.Request, d *pageData) {
	q, opt := &index.Query{FolderID: d.Current}, index.SearchOptions{}
	if str := strings.TrimSpace(r.URL.Query().Get("q")); str != "" {
		if sq, err := index.ParseQuery(str, time.Local); err == nil {
			d.Query, q, opt.DefaultExclude = str, sq, s.SearchExclude
		}
	}
	var err error
	if d.NewerMsg, d.OlderMsg, err = s.Index.Neighbors(r.Context(), q, opt, d.Msg); err != nil {
		log.Printf("neighbors of %d: %v", d.Msg.ID, err)
	}
}

func folderIDByPath(fs []index.FolderInfo, p string) int64 {
	for _, f := range fs {
		if f.Path == p {
			return f.ID
		}
	}
	return 0
}

// messageHTML は iframe の中身（サニタイズ済みの HTML 本文）を返す。
func (s *Server) messageHTML(w http.ResponseWriter, r *http.Request) {
	_, raw, err := s.loadMessage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// 外部画像は、利用者がそのメールの画面で解除したとき（?images=1）だけ読ませる。記録は残さない。
	images := r.URL.Query().Get("images") == "1"
	body, _ := mailview.Build(raw).SafeHTMLWith(images)
	h := w.Header()
	if images {
		h.Set("Content-Security-Policy", frameCSPImages)
		h.Set("Referrer-Policy", "no-referrer") // 画像の取得に Unbox の URL を付けない
	} else {
		h.Set("Content-Security-Policy", frameCSP)
	}
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(mailview.FrameDocument(body)))
}

// attachment は添付ファイルをダウンロードさせる。ブラウザに解釈させないため、常に attachment で返す。
func (s *Server) attachment(w http.ResponseWriter, r *http.Request) {
	_, raw, err := s.loadMessage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	v := mailview.Build(raw)
	p := v.Part(n)
	if p == nil {
		http.NotFound(w, r)
		return
	}
	name := p.Filename
	for _, a := range v.Attachments {
		if a.Index == n {
			name = a.Name
		}
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Length", strconv.Itoa(len(p.Data)))
	w.Write(p.Data)
}

// raw はメールのソースをそのまま返す（テキストとして表示）。
func (s *Server) raw(w http.ResponseWriter, r *http.Request) {
	_, raw, err := s.loadMessage(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Write(raw)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, index.ErrNotFound) {
		http.Error(w, "見つかりません", http.StatusNotFound)
		return
	}
	log.Printf("error: %s %s: %v", r.Method, r.URL.Path, err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
