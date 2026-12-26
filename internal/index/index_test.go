package index

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"unbox/internal/config"
	"unbox/internal/normalize"
	"unbox/internal/testcorpus"
)

func writeMail(t *testing.T, root, folder, sub, name, content string) {
	t.Helper()
	for _, s := range []string{"cur", "new", "tmp"} {
		os.MkdirAll(filepath.Join(root, folder, s), 0o755)
	}
	if err := os.WriteFile(filepath.Join(root, folder, sub, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newIndexer(t *testing.T, root string) (*Indexer, *DB) {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "t.db"), normalize.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &Indexer{DB: db, Root: root, Workers: 2, MaxBodyChars: 1 << 20,
		SpamRules: config.ParseSpamRules("X-Spam-Flag=yes"), Exclude: []string{"Junk"}}, db
}

func count(t *testing.T, db *DB, q string, exclude ...string) int {
	t.Helper()
	res, err := db.SearchString(context.Background(), q, SearchOptions{CountOnly: true, DefaultExclude: exclude})
	if err != nil {
		t.Fatalf("search %q: %v", q, err)
	}
	return res.Total
}

const mailA = "From: 山田 <yamada@example.com>\nTo: me@example.jp\nSubject: 請求書の件\nDate: Mon, 1 Dec 2025 10:00:00 +0900\nMessage-ID: <a@x>\n\n今月の請求書です。合計 1,000円。\n"
const mailB = "From: news@magazine.example\nSubject: お知らせ\nDate: Tue, 2 Dec 2025 10:00:00 +0900\nMessage-ID: <b@x>\nX-Spam-Flag: YES\nContent-Type: multipart/mixed; boundary=zz\n\n--zz\nContent-Type: text/plain; charset=utf-8\n\nメンテナンスのお知らせ\n--zz\nContent-Type: application/pdf\nContent-Disposition: attachment; filename=\"見積書.pdf\"\n\nxx\n--zz--\n"

func TestIncrementalSync(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeMail(t, root, "INBOX", "new", "100.a,U=1", mailA)
	writeMail(t, root, "ML", "cur", "200.b,U=5:2,S", mailB)
	writeMail(t, root, "Junk", "cur", "300.c,U=9:2,", mailA)
	ix, db := newIndexer(t, root)

	res, err := ix.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || len(res.NewIDs) != 2 {
		t.Fatalf("first run: %+v", res)
	}
	if n := count(t, db, "請求書"); n != 1 {
		t.Errorf("請求書 = %d", n)
	}
	if n := count(t, db, "is:unread"); n != 1 {
		t.Errorf("is:unread = %d", n)
	}

	// 2回目は何もしない（冪等）
	res, _ = ix.Run(ctx)
	if res.Added+res.Updated+res.Removed != 0 {
		t.Errorf("second run should be no-op: %+v", res)
	}

	// 既読にして cur/ に移す（mbsync がやること）
	os.Rename(filepath.Join(root, "INBOX", "new", "100.a,U=1"), filepath.Join(root, "INBOX", "cur", "100.a,U=1:2,FS"))
	res, _ = ix.Run(ctx)
	if res.Updated != 1 || res.Added != 0 {
		t.Errorf("flag change: %+v", res)
	}
	if n := count(t, db, "is:unread"); n != 0 {
		t.Errorf("is:unread after read = %d", n)
	}
	if n := count(t, db, "is:flagged"); n != 1 {
		t.Errorf("is:flagged = %d", n)
	}

	// 削除
	os.Remove(filepath.Join(root, "ML", "cur", "200.b,U=5:2,S"))
	res, _ = ix.Run(ctx)
	if res.Removed != 1 {
		t.Errorf("remove: %+v", res)
	}
	if n := count(t, db, "お知らせ"); n != 0 {
		t.Errorf("お知らせ after delete = %d", n)
	}

	// フォルダごと消える
	os.RemoveAll(filepath.Join(root, "INBOX"))
	res, _ = ix.Run(ctx)
	if res.Removed != 1 {
		t.Errorf("folder removal: %+v", res)
	}
	st, _ := db.Stats(ctx)
	if st.Messages != 0 || st.Folders != 1 {
		t.Errorf("stats: %+v", st)
	}
}

func TestQuerySyntax(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeMail(t, root, "INBOX", "cur", "100.a,U=1:2,S", mailA)
	writeMail(t, root, "ML", "cur", "200.b,U=5:2,S", mailB)
	writeMail(t, root, "Trash", "cur", "300.c,U=7:2,S", mailA)
	ix, db := newIndexer(t, root)
	if _, err := ix.Run(ctx); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		q    string
		want int
	}{
		{"請求書", 1},
		{"請求書 円", 1}, // 3文字以上と未満の AND
		{"円", 1},     // 1文字
		{"請求書 -円", 0},
		{"-請求書", 1},
		{"from:yamada", 1},
		{"from:example.com", 1},
		{"from:magazine", 1},
		{"subject:請求書", 1},
		{"body:請求書の件", 0}, // 件名にしかない
		{`"今月の請求書"`, 1},
		{`"請求書 今月"`, 0},
		{"folder:ML", 1},
		{"in:inbox 請求書", 1},
		{"-folder:ML", 1},
		{"has:attachment", 1},
		{"filename:見積", 1},
		{"is:spam", 1},
		{"-is:spam", 1},
		{"after:2025-12-02", 1},
		{"before:2025-12-02", 1},
		{"after:2025-12-01 before:2025-12-03", 2},
		{"ＹＡＭＡＤＡ", 1},                // 全角で検索
		{"https://example.com/x", 0}, // 未知の key: は普通の語
	}
	for _, c := range cases {
		if got := count(t, db, c.q, "Trash"); got != c.want {
			t.Errorf("%q = %d, want %d", c.q, got, c.want)
		}
	}
	// folder: を指定すれば除外フォルダも検索できる
	if got := count(t, db, "folder:Trash 請求書", "Trash"); got != 1 {
		t.Errorf("folder:Trash = %d", got)
	}

	res, err := db.SearchString(ctx, "請求書", SearchOptions{Limit: 10})
	if err != nil || len(res.Hits) != 2 {
		t.Fatalf("hits: %v %v", res, err)
	}
	h := res.Hits[0]
	if h.Subject != "請求書の件" || h.FromAddr != "yamada@example.com" || h.Date.IsZero() || h.Preview == "" {
		t.Errorf("hit: %+v", h)
	}
}

func TestParseQueryErrors(t *testing.T) {
	if _, err := ParseQuery("after:yesterday", time.UTC); err == nil {
		t.Error("expected date error")
	}
	q, err := ParseQuery(`from:"山田 太郎" 　請求書　-"見 積" folder:Magazine*`, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Terms) != 3 || q.Terms[0].Field != "from" || q.Terms[0].Text != "山田 太郎" ||
		q.Terms[1].Text != "請求書" || !q.Terms[2].Neg || q.Terms[2].Text != "見 積" || q.Folders[0] != "Magazine*" {
		t.Errorf("parsed: %+v", q)
	}
}

func TestNormalizeVersionMismatch(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	db, err := Open(p, normalize.Options{})
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(p, normalize.Options{FoldKana: true}); err == nil {
		t.Error("expected ErrNeedsReindex")
	}
}

// TestCorpusAcceptance は合成コーパスで受け入れ基準と同じ評価をする。
func TestCorpusAcceptance(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	counts, err := testcorpus.Generate(root, testcorpus.Options{N: 600, Seed: 42}, testcorpus.DefaultCases)
	if err != nil {
		t.Fatal(err)
	}
	ix, db := newIndexer(t, root)
	if _, err := ix.Run(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range testcorpus.DefaultCases {
		q := `"` + c.Term + `"`
		if c.Field != "any" {
			q = c.Field + ":" + q
		}
		got := count(t, db, q)
		if got < counts[c] {
			t.Errorf("%s:%s got %d, want >= %d", c.Field, c.Term, got, counts[c])
		}
	}
}

// 索引で先に付けた既読は、ファイル側の既読が変わるまで残る。
func TestSetSeenSurvivesSync(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeMail(t, root, "INBOX", "new", "1.a,U=1", "Subject: x\n\nbody\n")
	ix, db := newIndexer(t, root)
	check := func(step, want string) {
		t.Helper()
		if _, err := ix.Run(ctx); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := db.sql.QueryRow(`SELECT flags FROM messages`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: flags = %q, want %q", step, got, want)
		}
	}
	cur := filepath.Join(root, "INBOX", "new", "1.a,U=1")
	rename := func(name string) {
		t.Helper()
		to := filepath.Join(root, "INBOX", "cur", name)
		os.MkdirAll(filepath.Dir(to), 0o755)
		if err := os.Rename(cur, to); err != nil {
			t.Fatal(err)
		}
		cur = to
	}
	check("initial", "")
	var id int64
	db.sql.QueryRow(`SELECT id FROM messages`).Scan(&id)
	if err := db.SetSeen(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	check("before sync", "S")
	rename("1.a,U=1:2,F") // 既読と関係のない変更
	check("other flag", "FS")
	rename("1.a,U=1:2,FS")
	check("synced", "FS")
	rename("1.a,U=1:2,F") // ほかのクライアントで未読に戻した
	check("unread elsewhere", "F")
}
