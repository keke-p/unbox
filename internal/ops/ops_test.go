package ops

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"net/mail"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-smtp"
)

// ---- テスト用の IMAP / SMTP サーバー

func startIMAP(t *testing.T, folders ...string) string {
	t.Helper()
	mem := imapmemserver.New()
	u := imapmemserver.NewUser("alice", "secret")
	for _, f := range folders {
		if err := u.Create(f, nil); err != nil {
			t.Fatal(err)
		}
	}
	mem.AddUser(u)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		Caps:         imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapIMAP4rev2: {}},
		InsecureAuth: true,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String()
}

type sent struct {
	from string
	rcpt []string
	data string
}

type smtpBackend struct {
	mu   sync.Mutex
	msgs []sent
}

func (b *smtpBackend) NewSession(*smtp.Conn) (smtp.Session, error) { return &smtpSession{b: b}, nil }

type smtpSession struct {
	b   *smtpBackend
	cur sent
}

func (s *smtpSession) Reset()        { s.cur = sent{} }
func (s *smtpSession) Logout() error { return nil }
func (s *smtpSession) Mail(from string, _ *smtp.MailOptions) error {
	s.cur.from = from
	return nil
}
func (s *smtpSession) Rcpt(to string, _ *smtp.RcptOptions) error {
	s.cur.rcpt = append(s.cur.rcpt, to)
	return nil
}
func (s *smtpSession) Data(r io.Reader) error {
	b, _ := io.ReadAll(r)
	s.cur.data = string(b)
	s.b.mu.Lock()
	s.b.msgs = append(s.b.msgs, s.cur)
	s.b.mu.Unlock()
	return nil
}

func startSMTP(t *testing.T) (string, *smtpBackend) {
	be := &smtpBackend{}
	srv := smtp.NewServer(be)
	srv.Domain = "localhost"
	srv.AllowInsecureAuth = true
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().String(), be
}

// ---- 補助

func rawMail(mid, subject string) []byte {
	return []byte("From: a@example.com\r\nTo: alice@example.jp\r\nSubject: " + subject + "\r\nMessage-ID: " + mid + "\r\n\r\nbody\r\n")
}

func appendMail(t *testing.T, cfg IMAPConfig, box string, raw []byte) {
	t.Helper()
	m := NewIMAP(cfg)
	if err := m.Append(box, raw, nil); err != nil {
		t.Fatal(err)
	}
}

// mailbox の中身（UID → Message-ID とフラグ）を見る
type msgInfo struct {
	mid   string
	flags []imap.Flag
}

func inspect(t *testing.T, cfg IMAPConfig, box string) map[imap.UID]msgInfo {
	t.Helper()
	c, err := imapclient.DialInsecure(cfg.Addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login(cfg.User, cfg.Password).Wait(); err != nil {
		t.Fatal(err)
	}
	sel, err := c.Select(box, nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	out := map[imap.UID]msgInfo{}
	if sel.NumMessages == 0 {
		return out
	}
	msgs, err := c.Fetch(imap.SeqSetNum(1, sel.NumMessages), &imap.FetchOptions{UID: true, Flags: true, Envelope: true}).Collect()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		out[m.UID] = msgInfo{mid: "<" + m.Envelope.MessageID + ">", flags: m.Flags}
	}
	return out
}

func hasFlag(fs []imap.Flag, f imap.Flag) bool {
	for _, x := range fs {
		if x == f {
			return true
		}
	}
	return false
}

type fakeSync struct {
	mu      sync.Mutex
	folders []string
}

func (f *fakeSync) index(_ context.Context, folder string) error {
	f.mu.Lock()
	f.folders = append(f.folders, folder)
	f.mu.Unlock()
	return nil
}

func (f *fakeSync) seen(folder string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, x := range f.folders {
		if x == folder {
			return true
		}
	}
	return false
}

func newService(t *testing.T) (*Service, IMAPConfig, *smtpBackend, *fakeSync) {
	t.Helper()
	imapAddr := startIMAP(t, "INBOX", "Trash", "Sent", "Learning.Spam", "Learning.Clean", "ML")
	smtpAddr, be := startSMTP(t)
	icfg := IMAPConfig{Addr: imapAddr, Security: "insecure", User: "alice", Password: "secret"}
	fs := &fakeSync{}
	s := &Service{
		IMAP:       NewIMAP(icfg),
		SMTP:       NewSMTP(SMTPConfig{Addr: smtpAddr, Security: "insecure"}),
		Sync:       &Syncer{Index: fs.index},
		Folders:    Folders{Sent: "Sent", Trash: "Trash", Spam: "Learning.Spam", Ham: "Learning.Clean"},
		Identities: []*mail.Address{{Name: "alice", Address: "alice@example.jp"}},
		LocalFolder: func(name string) string {
			return strings.ReplaceAll(name, ".", "/")
		},
	}
	return s, icfg, be, fs
}

// ---- テスト

func TestFlagsMoveDelete(t *testing.T) {
	ctx := context.Background()
	s, cfg, _, fs := newService(t)
	appendMail(t, cfg, "INBOX", rawMail("<a@x>", "A"))
	appendMail(t, cfg, "INBOX", rawMail("<b@x>", "B"))
	appendMail(t, cfg, "INBOX", rawMail("<c@x>", "C"))

	// フラグ
	if err := s.Flags(ctx, Ref{Folder: "INBOX", UID: 1, MessageID: "<a@x>"}, []string{"seen", "flagged"}, nil); err != nil {
		t.Fatal(err)
	}
	if m := inspect(t, cfg, "INBOX")[1]; !hasFlag(m.flags, imap.FlagSeen) || !hasFlag(m.flags, imap.FlagFlagged) {
		t.Errorf("flags: %+v", m)
	}
	if err := s.Flags(ctx, Ref{Folder: "INBOX", UID: 1, MessageID: "<a@x>"}, nil, []string{"seen"}); err != nil {
		t.Fatal(err)
	}
	if m := inspect(t, cfg, "INBOX")[1]; hasFlag(m.flags, imap.FlagSeen) {
		t.Errorf("unseen: %+v", m)
	}
	if err := s.Flags(ctx, Ref{Folder: "INBOX", UID: 1}, []string{"bogus"}, nil); err == nil {
		t.Error("unknown flag should fail")
	}

	// UID と Message-ID が食い違う → Message-ID で探し直す（UID 1 ではなく B を操作する）
	if err := s.Move(ctx, Ref{Folder: "INBOX", UID: 1, MessageID: "<b@x>"}, "ML"); err != nil {
		t.Fatal(err)
	}
	inbox := inspect(t, cfg, "INBOX")
	if _, ok := inbox[1]; !ok || len(inbox) != 2 {
		t.Errorf("wrong message moved: %+v", inbox)
	}
	if ml := inspect(t, cfg, "ML"); len(ml) != 1 {
		t.Errorf("ML: %+v", ml)
	}
	if !fs.seen("INBOX") || !fs.seen("ML") {
		t.Errorf("sync not requested: %v", fs.folders)
	}

	// 見つからない
	if err := s.Delete(ctx, Ref{Folder: "INBOX", UID: 99, MessageID: "<nope@x>"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("not found: %v", err)
	}
	// Message-ID が無く UID が無い
	if err := s.Delete(ctx, Ref{Folder: "INBOX", UID: 99}); !errors.Is(err, ErrNotFound) {
		t.Errorf("not found (uid only): %v", err)
	}

	// 削除 → ゴミ箱
	if err := s.Delete(ctx, Ref{Folder: "INBOX", UID: 1, MessageID: "<a@x>"}); err != nil {
		t.Fatal(err)
	}
	trash := inspect(t, cfg, "Trash")
	if len(trash) != 1 {
		t.Fatalf("trash: %+v", trash)
	}
	var tuid imap.UID
	for u := range trash {
		tuid = u
	}
	// ゴミ箱の中で削除 → 完全に消える
	if err := s.Delete(ctx, Ref{Folder: "Trash", UID: uint32(tuid), MessageID: "<a@x>"}); err != nil {
		t.Fatal(err)
	}
	if trash := inspect(t, cfg, "Trash"); len(trash) != 0 {
		t.Errorf("expunge: %+v", trash)
	}

	// 迷惑メール / 迷惑メールではない
	if err := s.Junk(ctx, Ref{Folder: "INBOX", UID: 3, MessageID: "<c@x>"}, true); err != nil {
		t.Fatal(err)
	}
	if m := inspect(t, cfg, "Learning.Spam"); len(m) != 1 {
		t.Errorf("spam: %+v", m)
	}
	if !fs.seen("Learning/Spam") {
		t.Errorf("spam folder sync: %v", fs.folders)
	}
}

func TestSend(t *testing.T) {
	ctx := context.Background()
	s, cfg, be, _ := newService(t)
	appendMail(t, cfg, "INBOX", rawMail("<orig@x>", "Orig"))
	raw := []byte("From: alice <alice@example.jp>\r\nTo: a@example.com\r\nSubject: Re: Orig\r\nMessage-ID: <reply@x>\r\n\r\nhello\r\n")

	err := s.Send(ctx, SendRequest{From: "alice@example.jp", Rcpt: []string{"a@example.com", "secret-bcc@example.net"}, Raw: raw,
		Reply: &Ref{Folder: "INBOX", UID: 1, MessageID: "<orig@x>"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(be.msgs) != 1 || be.msgs[0].from != "alice@example.jp" || len(be.msgs[0].rcpt) != 2 || !strings.Contains(be.msgs[0].data, "hello") {
		t.Fatalf("smtp: %+v", be.msgs)
	}
	sentBox := inspect(t, cfg, "Sent")
	if len(sentBox) != 1 {
		t.Fatalf("sent: %+v", sentBox)
	}
	for _, m := range sentBox {
		if m.mid != "<reply@x>" || !hasFlag(m.flags, imap.FlagSeen) {
			t.Errorf("sent copy: %+v", m)
		}
	}
	if m := inspect(t, cfg, "INBOX")[1]; !hasFlag(m.flags, imap.FlagAnswered) {
		t.Errorf("answered: %+v", m)
	}

	// 登録していない差出人・不正な宛先
	if err := s.Send(ctx, SendRequest{From: "evil@example.com", Rcpt: []string{"a@example.com"}, Raw: raw}); err == nil {
		t.Error("unknown identity should fail")
	}
	if err := s.Send(ctx, SendRequest{From: "alice@example.jp", Rcpt: []string{"a@example.com>\r\nRCPT TO:<x@y"}, Raw: raw}); err == nil {
		t.Error("bad rcpt should fail")
	}
	if err := s.Send(ctx, SendRequest{From: "alice@example.jp", Raw: raw}); err == nil {
		t.Error("no rcpt should fail")
	}
	if len(be.msgs) != 1 {
		t.Errorf("rejected requests must not send: %d", len(be.msgs))
	}
}

func TestHTTPAPI(t *testing.T) {
	s, cfg, _, _ := newService(t)
	appendMail(t, cfg, "INBOX", rawMail("<a@x>", "A"))
	ts := httptest.NewServer(Handler(s, "tok"))
	defer ts.Close()
	ctx := context.Background()

	if err := NewClient(ts.URL, "wrong").Flags(ctx, Ref{Folder: "INBOX", UID: 1}, []string{"seen"}, nil); err == nil || !strings.Contains(err.Error(), "unauthorized") {
		t.Errorf("bad token: %v", err)
	}
	c := NewClient(ts.URL, "tok")
	if err := c.Flags(ctx, Ref{Folder: "INBOX", UID: 1, MessageID: "<a@x>"}, []string{"flagged"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Move(ctx, Ref{Folder: "INBOX", UID: 9, MessageID: "<zzz@x>"}, "ML"); !errors.Is(err, ErrNotFound) {
		t.Errorf("not found over http: %v", err)
	}
	if err := c.Send(ctx, SendRequest{From: "evil@example.com", Rcpt: []string{"a@example.com"}, Raw: []byte("x")}); err == nil {
		t.Error("send with bad identity should fail")
	}
}

func TestSyncerCoalesces(t *testing.T) {
	var mu sync.Mutex
	runs := 0
	gate := make(chan struct{})
	s := &Syncer{Index: func(ctx context.Context, folder string) error {
		mu.Lock()
		runs++
		mu.Unlock()
		<-gate
		return nil
	}}
	ctx := context.Background()
	s.Sync(ctx, "INBOX", false) // 1回目が実行中
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 5; i++ { // 実行中の依頼はまとめて1回
		s.Sync(ctx, "INBOX", false)
	}
	close(gate)
	if err := s.Sync(ctx, "INBOX", true); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if runs < 2 || runs > 3 {
		t.Errorf("runs = %d, want 2 or 3", runs)
	}
}

func TestSyncerCommand(t *testing.T) {
	dir := t.TempDir()
	s := &Syncer{Command: []string{"sh", "-c", `printf '%s' "$1" > "$2"`, "sh", "{folder}", dir + "/out"}}
	if err := s.Sync(context.Background(), "Sent Messages/&MLQw33ux-", true); err != nil {
		t.Fatal(err)
	}
	b, _ := readFile(dir + "/out")
	if b != "Sent Messages/&MLQw33ux-" { // 空白や & を含む名前も1つの引数のまま渡る
		t.Errorf("arg = %q", b)
	}
	s2 := &Syncer{Command: []string{"false"}}
	if err := s2.Sync(context.Background(), "INBOX", true); err == nil {
		t.Error("failing command should return error")
	}
}

func readFile(p string) (string, error) {
	b, err := os.ReadFile(p)
	return string(b), err
}
