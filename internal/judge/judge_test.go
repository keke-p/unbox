package judge

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"unbox/internal/index"
	"unbox/internal/normalize"
)

// fakeFilter は llmfilter --json の代わり。件名に spam を含めば 0.95 で終了コード 0、それ以外は 0.1 で 1。
const fakeFilter = `#!/bin/sh
mail=$(cat)
case "$mail" in
  *FAIL*) echo "boom" >&2; exit 3 ;;
  *APIERR*) echo '{"probability": 0.0, "reason": "llm error: timeout", "error": true, "spam": false}'; exit 1 ;;
  *spam*) echo '{"probability": 0.95, "reason": "phishing", "rule": true, "spam": true}'; exit 0 ;;
  *) echo '{"probability": 0.1, "reason": "ok", "spam": false}'; exit 1 ;;
esac
`

func setup(t *testing.T) (*Judge, string, *index.Indexer) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "mail")
	for _, f := range []string{"INBOX", "ML"} {
		for _, s := range []string{"cur", "new", "tmp"} {
			os.MkdirAll(filepath.Join(root, f, s), 0o755)
		}
	}
	filter := filepath.Join(dir, "filter.sh")
	os.WriteFile(filter, []byte(fakeFilter), 0o755)
	db, err := index.Open(filepath.Join(dir, "i.db"), normalize.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	st, err := OpenStore(filepath.Join(dir, "j.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	j := &Judge{Index: db, Store: st, MailDir: root, Command: []string{filter}, TrustedHeader: "X-Unbox-Trusted", MaxAttempts: 2}
	return j, root, &index.Indexer{DB: db, Root: root, Workers: 1}
}

func put(t *testing.T, root, folder string, delivered int64, name, subject, extra string) {
	t.Helper()
	body := "From: a@example.com\nSubject: " + subject + "\nMessage-ID: <" + name + "@x>\n" + extra + "\nbody\n"
	fn := filepath.Join(root, folder, "cur", strings.Join([]string{itoa(delivered), ".", name, ",U=1:2,"}, ""))
	if err := os.WriteFile(fn, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestShadowJudge(t *testing.T) {
	ctx := context.Background()
	j, root, ix := setup(t)
	since, _ := j.Store.Since(ctx)

	put(t, root, "INBOX", since-3600, "old", "old spam", "")                           // 判定開始前：対象外
	put(t, root, "INBOX", since+1, "s1", "spam offer", "X-Spam-Probability: 0.92")     // 迷惑
	put(t, root, "INBOX", since+2, "h1", "hello", "X-Spam-Probability: 0.65")          // 正常（VPS は迷惑と判定）
	put(t, root, "INBOX", since+3, "t1", "spam but trusted", "X-Unbox-Trusted: dmarc") // 許可した差出人
	put(t, root, "INBOX", since+4, "e1", "FAIL", "")                                   // コマンドが失敗
	put(t, root, "INBOX", since+5, "a1", "APIERR", "")                                 // API の失敗
	put(t, root, "ML", since+6, "m1", "spam in ML", "")                                // 対象外のフォルダ
	if _, err := ix.Run(ctx); err != nil {
		t.Fatal(err)
	}

	n, err := j.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Errorf("judged %d, want 5", n)
	}
	get := func(name string) *Verdict {
		vs, _ := j.Store.All(ctx)
		for _, v := range vs {
			if strings.Contains(v.MKey, "."+name+",") {
				return &v
			}
		}
		return nil
	}
	if v := get("old"); v != nil {
		t.Errorf("old message judged: %+v", v)
	}
	if v := get("m1"); v != nil {
		t.Errorf("ML judged: %+v", v)
	}
	if v := get("s1"); v == nil || v.Status != StatusDone || *v.Probability != 0.95 || !v.Rule || *v.VPSProbability != 0.92 {
		t.Errorf("s1: %+v", v)
	}
	if v := get("h1"); v == nil || *v.Probability != 0.1 || v.Reason != "ok" {
		t.Errorf("h1: %+v", v)
	}
	if v := get("t1"); v == nil || v.Status != StatusSkipped || v.Reason != "trusted: dmarc" {
		t.Errorf("t1: %+v", v)
	}
	if v := get("e1"); v == nil || v.Status != StatusError || v.Attempts != 1 || !strings.Contains(v.Error, "boom") {
		t.Errorf("e1: %+v", v)
	}
	if v := get("a1"); v == nil || v.Status != StatusError || v.Probability != nil {
		t.Errorf("a1: %+v", v)
	}

	// 2回目：失敗したものだけ再試行し、上限（2回）で止まる
	n, _ = j.RunOnce(ctx)
	if n != 2 {
		t.Errorf("second run judged %d, want 2", n)
	}
	if n, _ = j.RunOnce(ctx); n != 0 {
		t.Errorf("third run judged %d, want 0", n)
	}

	// 再索引しても判定し直さない
	if _, err := ix.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ = j.RunOnce(ctx); n != 0 {
		t.Errorf("after reindex judged %d", n)
	}

	vs, _ := j.Store.All(ctx)
	r := MakeReport(vs, DefaultThresholds)
	if r.Compared != 2 || r.Agree != 1 || len(r.Disagreements) != 1 || r.Skipped != 1 || r.Errors != 2 {
		t.Errorf("report: %+v", r)
	}
	var buf bytes.Buffer
	r.Print(&buf, DefaultThresholds)
	if !strings.Contains(buf.String(), "一致 1件（50.0%）") || !strings.Contains(buf.String(), "<h1@x>") {
		t.Errorf("print:\n%s", buf.String())
	}
}

func TestBucket(t *testing.T) {
	th := DefaultThresholds
	for p, want := range map[float64]string{0.95: "Learning.Spam", 0.6: "Learning.Spam", 0.55: "Junk-prob", 0.5: "Junk-prob", 0.49: "INBOX", 0: "INBOX"} {
		if got := th.Bucket(p); got != want {
			t.Errorf("Bucket(%v) = %s, want %s", p, got, want)
		}
	}
}
