package web

import (
	"bytes"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-smtp"

	"unbox/internal/ops"
)

type smtpSink struct {
	mu   sync.Mutex
	msgs []string
	rcpt [][]string
}

func (b *smtpSink) NewSession(*smtp.Conn) (smtp.Session, error) { return &sinkSession{b: b}, nil }

type sinkSession struct {
	b    *smtpSink
	rcpt []string
}

func (s *sinkSession) Reset()                               { s.rcpt = nil }
func (s *sinkSession) Logout() error                        { return nil }
func (s *sinkSession) Mail(string, *smtp.MailOptions) error { return nil }
func (s *sinkSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	s.rcpt = append(s.rcpt, to)
	return nil
}
func (s *sinkSession) Data(r io.Reader) error {
	b, _ := io.ReadAll(r)
	s.b.mu.Lock()
	s.b.msgs = append(s.b.msgs, string(b))
	s.b.rcpt = append(s.b.rcpt, s.rcpt)
	s.b.mu.Unlock()
	return nil
}

type opsStack struct {
	imapAddr string
	sink     *smtpSink
}

func (st *opsStack) flags(t *testing.T, box, mid string) []imap.Flag {
	t.Helper()
	c, err := imapclient.DialInsecure(st.imapAddr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Login("alice", "secret").Wait()
	sel, err := c.Select(box, nil).Wait()
	if err != nil || sel.NumMessages == 0 {
		return nil
	}
	msgs, _ := c.Fetch(imap.SeqSetNum(1, sel.NumMessages), &imap.FetchOptions{Flags: true, Envelope: true}).Collect()
	for _, m := range msgs {
		if "<"+m.Envelope.MessageID+">" == mid {
			return append(m.Flags, "present")
		}
	}
	return nil
}

func has(fs []imap.Flag, f imap.Flag) bool {
	for _, x := range fs {
		if x == f {
			return true
		}
	}
	return false
}

// withOps は e の Web UI に、本物の操作サービス（インメモリの IMAP / SMTP）をつなぐ。
func withOps(t *testing.T, e *env, srv *Server) *opsStack {
	t.Helper()
	mem := imapmemserver.New()
	u := imapmemserver.NewUser("alice", "secret")
	for _, f := range []string{"INBOX", "Trash", "Sent", "Learning.Spam", "Learning.Clean"} {
		u.Create(f, nil)
	}
	mem.AddUser(u)
	is := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}},
		InsecureAuth: true,
	})
	iln, _ := net.Listen("tcp", "127.0.0.1:0")
	go is.Serve(iln)
	t.Cleanup(func() { is.Close() })

	sink := &smtpSink{}
	ss := smtp.NewServer(sink)
	ss.Domain, ss.AllowInsecureAuth = "localhost", true
	sln, _ := net.Listen("tcp", "127.0.0.1:0")
	go ss.Serve(sln)
	t.Cleanup(func() { ss.Close() })

	icfg := ops.IMAPConfig{Addr: iln.Addr().String(), Security: "insecure", User: "alice", Password: "secret"}
	m := ops.NewIMAP(icfg)
	for _, raw := range []string{plainMail, htmlMail} {
		if err := m.Append("INBOX", []byte(strings.ReplaceAll(raw, "\n", "\r\n")), nil); err != nil {
			t.Fatal(err)
		}
	}
	ids := []*mail.Address{{Name: "alice", Address: "me@example.jp"}}
	svc := &ops.Service{
		IMAP:       m,
		SMTP:       ops.NewSMTP(ops.SMTPConfig{Addr: sln.Addr().String(), Security: "insecure"}),
		Sync:       &ops.Syncer{},
		Folders:    ops.Folders{Sent: "Sent", Trash: "Trash", Spam: "Learning.Spam", Ham: "Learning.Clean"},
		Identities: ids,
	}
	ts := httptest.NewServer(ops.Handler(svc, "test-token"))
	t.Cleanup(ts.Close)

	srv.Ops = ops.NewClient(ts.URL, "test-token")
	srv.Identities = ids
	srv.TrashFolder = "Trash"
	srv.MarkReadOnOpen = true
	h, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	e.h = h
	return &opsStack{imapAddr: icfg.Addr, sink: sink}
}

func (e *env) csrf() string {
	m := csrfRe.FindStringSubmatch(e.get("/folder/1").Body.String())
	if m == nil {
		e.t.Fatal("csrf not found")
	}
	return m[1]
}

func TestActionsAndSend(t *testing.T) {
	e, srv := setupWithServer(t)
	st := withOps(t, e, srv)
	e.enroll(newAuthenticator(t))
	plain := itoa(e.ids["請求書の件"])

	// 開くと既読になる（非同期）
	rec := e.get("/m/" + plain)
	if !strings.Contains(rec.Body.String(), `value="spam"`) || !strings.Contains(rec.Body.String(), "/compose?reply=") {
		t.Fatalf("action buttons missing")
	}
	// 画面では、VPS への反映や同期を待たずに既読になる
	if !strings.Contains(rec.Body.String(), `value="unread"`) {
		t.Error("opened message is still shown as unread")
	}
	if strings.Contains(e.get("/folder/1").Body.String(), `class="unread"`) {
		t.Error("list still shows the opened message as unread")
	}
	deadline := time.Now().Add(5 * time.Second)
	for !has(st.flags(t, "INBOX", "<a@x>"), imap.FlagSeen) {
		if time.Now().After(deadline) {
			t.Fatal("not marked as read on open")
		}
		time.Sleep(50 * time.Millisecond)
	}

	form := func(string) map[string]string {
		return map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": origin}
	}
	csrf := e.csrf()
	if rec := e.do("POST", "/m/"+plain+"/do", []byte("action=flag"), form("")); rec.Code != 403 {
		t.Errorf("action without csrf: %d", rec.Code)
	}
	rec = e.do("POST", "/m/"+plain+"/do", []byte("action=flag&csrf="+csrf), form(""))
	if rec.Code != 303 || rec.Header().Get("Location") != "/m/"+plain+"?notice=flags" {
		t.Fatalf("flag: %d %v", rec.Code, rec.Header())
	}
	if !has(st.flags(t, "INBOX", "<a@x>"), imap.FlagFlagged) {
		t.Error("not flagged on IMAP")
	}
	if rec := e.do("POST", "/m/"+plain+"/do", []byte("action=move&to=../etc&csrf="+csrf), form("")); !strings.Contains(rec.Header().Get("Location"), "err=failed") {
		t.Errorf("move to unknown folder: %v", rec.Header())
	}

	// 未読に戻すのも、すぐ一覧に出る
	e.do("POST", "/m/"+plain+"/do", []byte("action=unread&csrf="+csrf), form(""))
	if !strings.Contains(e.get("/folder/1").Body.String(), `class="unread"`) {
		t.Error("list does not show the message as unread")
	}
	if has(st.flags(t, "INBOX", "<a@x>"), imap.FlagSeen) {
		t.Error("still seen on IMAP")
	}

	// 返信の作成画面
	rec = e.get("/compose?reply=" + plain)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `value="Re: 請求書の件"`) || !strings.Contains(body, "yamada@example.com") || !strings.Contains(body, "&gt; 今月の請求書です。") {
		t.Fatalf("compose reply: %d %s", rec.Code, body)
	}

	// 送信（返信、添付つき）
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range map[string]string{"csrf": csrf, "from": "0", "to": "山田 <yamada@example.com>", "bcc": "hidden@example.net",
		"subject": "Re: 請求書の件", "body": "受け取りました。", "reply_id": plain, "mode": "reply"} {
		mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("files", "メモ.txt")
	fw.Write([]byte("memo"))
	mw.Close()
	rec = e.do("POST", "/send", buf.Bytes(), map[string]string{"Content-Type": mw.FormDataContentType(), "Origin": origin})
	if rec.Code != 303 || rec.Header().Get("Location") != "/m/"+plain+"?notice=sent" {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	if len(st.sink.msgs) != 1 {
		t.Fatalf("smtp: %d", len(st.sink.msgs))
	}
	sentMsg := st.sink.msgs[0]
	if !strings.Contains(sentMsg, "In-Reply-To: <a@x>") || strings.Contains(sentMsg, "hidden@example.net") ||
		!strings.Contains(sentMsg, "filename*=utf-8''%E3%83%A1%E3%83%A2.txt") {
		t.Errorf("sent message:\n%s", sentMsg)
	}
	if len(st.sink.rcpt[0]) != 2 {
		t.Errorf("rcpt (bcc must be an envelope recipient): %v", st.sink.rcpt[0])
	}
	if !has(st.flags(t, "INBOX", "<a@x>"), imap.FlagAnswered) {
		t.Error("original not marked answered")
	}
	if mid := extractHeader(sentMsg, "Message-ID"); mid == "" || !has(st.flags(t, "Sent", mid), imap.FlagSeen) {
		t.Errorf("no seen copy in Sent (%q)", mid)
	}

	// 宛先の誤り → 入力を残したまま作成画面に戻る
	rec = e.do("POST", "/send", []byte("csrf="+csrf+"&from=0&to=not-an-address&subject=x&body=y"), form(""))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "宛先が正しくありません") || !strings.Contains(rec.Body.String(), `value="x"`) {
		t.Errorf("bad address: %d", rec.Code)
	}

	// 削除 → ゴミ箱へ
	rec = e.do("POST", "/m/"+plain+"/do", []byte("action=delete&csrf="+csrf), form(""))
	if rec.Code != 303 || !strings.Contains(rec.Header().Get("Location"), "notice=deleted") {
		t.Fatalf("delete: %d %v", rec.Code, rec.Header())
	}
	if st.flags(t, "INBOX", "<a@x>") != nil || st.flags(t, "Trash", "<a@x>") == nil {
		t.Error("not moved to Trash")
	}
	// IMAP 側にもう無い → 見つからないエラー
	rec = e.do("POST", "/m/"+plain+"/do", []byte("action=spam&csrf="+csrf), form(""))
	if !strings.Contains(rec.Header().Get("Location"), "err=notfound") {
		t.Errorf("spam on moved message: %v", rec.Header())
	}
	if !strings.Contains(e.get("/m/"+plain+"?err=notfound").Body.String(), "VPS 側でメールが見つかりません") {
		t.Error("error text not shown")
	}
	if strings.Contains(e.get("/m/"+plain+"?err=<script>").Body.String(), "<script>") {
		t.Error("arbitrary error text reflected")
	}

	// 迷惑メール
	html := itoa(e.ids["お知らせ"])
	rec = e.do("POST", "/m/"+html+"/do", []byte("action=spam&csrf="+csrf), form(""))
	if !strings.Contains(rec.Header().Get("Location"), "notice=spam") || st.flags(t, "Learning.Spam", "<b@x>") == nil {
		t.Errorf("spam: %v", rec.Header())
	}
}

func extractHeader(raw, key string) string {
	for _, line := range strings.Split(raw, "\r\n") {
		if strings.HasPrefix(line, key+": ") {
			return strings.TrimPrefix(line, key+": ")
		}
		if line == "" {
			break
		}
	}
	return ""
}

func TestNoOpsHidesActions(t *testing.T) {
	e := setup(t)
	e.enroll(newAuthenticator(t))
	rec := e.get("/m/" + itoa(e.ids["請求書の件"]))
	if strings.Contains(rec.Body.String(), `value="spam"`) || strings.Contains(rec.Body.String(), "/compose") {
		t.Error("actions shown without ops")
	}
	if rec := e.get("/compose"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("compose without ops: %d", rec.Code)
	}
}
