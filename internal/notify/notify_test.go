package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"unbox/internal/config"
	"unbox/internal/index"
	"unbox/internal/normalize"
)

type fakeNtfy struct {
	mu   sync.Mutex
	msgs []Message
	auth []string
	fail bool
}

func (f *fakeNtfy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		http.Error(w, "down", http.StatusBadGateway)
		return
	}
	var m Message
	json.NewDecoder(r.Body).Decode(&m)
	f.msgs = append(f.msgs, m)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
}

func (f *fakeNtfy) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.msgs)
}

type env struct {
	n    *Notifier
	root string
	ix   *index.Indexer
	ntfy *fakeNtfy
	seq  int
}

func setup(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "mail")
	for _, f := range []string{"INBOX", "ML"} {
		for _, s := range []string{"cur", "new", "tmp"} {
			os.MkdirAll(filepath.Join(root, f, s), 0o755)
		}
	}
	db, err := index.Open(filepath.Join(dir, "i.db"), normalize.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := OpenStore(filepath.Join(dir, "n.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fn := &fakeNtfy{}
	ts := httptest.NewServer(fn)
	t.Cleanup(ts.Close)
	n := &Notifier{Index: db, Store: st, Ntfy: &Ntfy{URL: ts.URL, Token: "tk_test"}, BaseURL: "https://mail.example.net",
		Topic: "mail-new", MaxAge: 24 * time.Hour, Batch: 3, AlertTopic: "mail-alert", Stale: 30 * time.Minute}
	return &env{n: n, root: root, ix: &index.Indexer{DB: db, Root: root, Workers: 1}, ntfy: fn}
}

func (e *env) put(t *testing.T, folder, mid, from, subject string, date time.Time, extra string) {
	t.Helper()
	since, _ := e.n.Store.Since(context.Background())
	e.seq++
	body := "From: " + from + "\nSubject: " + subject + "\nMessage-ID: " + mid + "\nDate: " + date.Format(time.RFC1123Z) + "\n" + extra + "\nbody\n"
	name := strconv.FormatInt(since+int64(e.seq), 10) + ".m" + strconv.Itoa(e.seq) + ",U=" + strconv.Itoa(e.seq) + ":2,"
	if err := os.WriteFile(filepath.Join(e.root, folder, "cur", name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *env) sync(t *testing.T) {
	t.Helper()
	if _, err := e.ix.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNotify(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.ix.SpamRules = config.ParseSpamRules("X-Spam-Flag=yes")
	now := time.Now()
	since, _ := e.n.Store.Since(ctx)

	// 通知を始める前に取り込んだメール（初回の同期分）は通知しない
	os.WriteFile(filepath.Join(e.root, "INBOX", "cur", strconv.FormatInt(since-100, 10)+".old,U=99:2,"),
		[]byte("From: a@example.com\nSubject: old\nMessage-ID: <old@x>\n\nx\n"), 0o644)
	e.put(t, "INBOX", "<a@x>", "山田 太郎 <taro@example.com>", "請求書の件", now, "")
	e.put(t, "INBOX", "<s@x>", "spam@example.com", "spam", now, "X-Spam-Flag: YES")    // 迷惑メール
	e.put(t, "INBOX", "<r@x>", "b@example.com", "戻されたメール", now.Add(-72*time.Hour), "") // Learning.Clean から戻った古いメール
	e.put(t, "ML", "<m@x>", "ml@example.com", "ML", now, "")                           // 対象外のフォルダ
	e.sync(t)

	n, err := e.n.RunOnce(ctx)
	if err != nil || n != 1 || e.ntfy.count() != 1 {
		t.Fatalf("first run: n=%d err=%v msgs=%d", n, err, e.ntfy.count())
	}
	m := e.ntfy.msgs[0]
	if m.Topic != "mail-new" || m.Title != "山田 太郎" || m.Message != "請求書の件" || e.ntfy.auth[0] != "Bearer tk_test" ||
		!strings.HasPrefix(m.Click, "https://mail.example.net/open?id=") || !strings.Contains(m.Click, "mid=%3Ca%40x%3E") {
		t.Errorf("message: %+v auth=%q", m, e.ntfy.auth[0])
	}
	if strings.Contains(m.Message, "body") {
		t.Error("body must not be sent")
	}

	// 2回目は何も送らない
	if n, _ := e.n.RunOnce(ctx); n != 0 || e.ntfy.count() != 1 {
		t.Errorf("second run: %d", n)
	}

	// 同じ Message-ID が別のファイルで現れても（移動して戻ったなど）二度通知しない
	e.put(t, "INBOX", "<a@x>", "taro@example.com", "請求書の件", now, "")
	e.sync(t)
	if n, _ := e.n.RunOnce(ctx); n != 0 {
		t.Errorf("duplicate message-id notified: %d", n)
	}

	// ntfy が落ちていたら、あとで再送する
	e.ntfy.fail = true
	e.put(t, "INBOX", "<b@x>", "c@example.com", "再送", now, "")
	e.sync(t)
	if _, err := e.n.RunOnce(ctx); err == nil {
		t.Error("expected error while ntfy is down")
	}
	e.ntfy.fail = false
	if n, _ := e.n.RunOnce(ctx); n != 1 || e.ntfy.msgs[len(e.ntfy.msgs)-1].Message != "再送" {
		t.Errorf("retry: %d", n)
	}

	// 一度にたくさん来たら1件にまとめる
	for i := 0; i < 4; i++ {
		e.put(t, "INBOX", "<bulk"+strconv.Itoa(i)+"@x>", "d@example.com", "bulk", now, "")
	}
	e.sync(t)
	before := e.ntfy.count()
	if n, _ := e.n.RunOnce(ctx); n != 4 || e.ntfy.count() != before+1 || !strings.Contains(e.ntfy.msgs[before].Message, "4 件") {
		t.Errorf("summary: n=%d msgs=%d", n, e.ntfy.count()-before)
	}
}

func TestMinimal(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	e.n.Minimal = true
	e.put(t, "INBOX", "<a@x>", "山田 <taro@example.com>", "秘密の件名", time.Now(), "")
	e.sync(t)
	e.n.RunOnce(ctx)
	if e.ntfy.count() != 1 || strings.Contains(e.ntfy.msgs[0].Title+e.ntfy.msgs[0].Message, "秘密") ||
		strings.Contains(e.ntfy.msgs[0].Title, "山田") {
		t.Errorf("minimal: %+v", e.ntfy.msgs)
	}
}

func TestHealthAlert(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	db := e.n.Index

	// 一度も同期が成功していない → 警告（1回だけ）
	e.n.CheckHealth(ctx)
	e.n.CheckHealth(ctx)
	if e.ntfy.count() != 1 || e.ntfy.msgs[0].Topic != "mail-alert" || !strings.Contains(e.ntfy.msgs[0].Message, "一度も") {
		t.Fatalf("never synced: %+v", e.ntfy.msgs)
	}
	// 同期が成功 → 復旧の知らせ（1回だけ）
	e.sync(t)
	e.n.CheckHealth(ctx)
	e.n.CheckHealth(ctx)
	if e.ntfy.count() != 2 || !strings.Contains(e.ntfy.msgs[1].Title, "戻りました") {
		t.Fatalf("recovered: %+v", e.ntfy.msgs)
	}
	// 古くなった → 警告
	db.SetMeta(ctx, index.MetaLastIndexOK, strconv.FormatInt(time.Now().Add(-2*time.Hour).Unix(), 10))
	e.n.CheckHealth(ctx)
	if e.ntfy.count() != 3 || !strings.Contains(e.ntfy.msgs[2].Message, "成功していません") {
		t.Fatalf("stale: %+v", e.ntfy.msgs)
	}
}

func TestSenderName(t *testing.T) {
	for in, want := range map[string]string{
		"山田 太郎 <taro@example.com>": "山田 太郎",
		"\"Sato\" <s@example.com>": "Sato",
		"<only@example.com>":       "only@example.com",
		"bare@example.com":         "bare@example.com",
	} {
		if got := senderName(in); got != want {
			t.Errorf("senderName(%q) = %q", in, got)
		}
	}
}
