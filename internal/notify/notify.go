// Package notify は新着メールと異常を、自前の ntfy でスマホに知らせる（SPEC 8章）。
//
// ntfy は apppt と共有する。Unbox は専用の発行トークン（mail-* への書き込みだけ）を使い、
// このプロセスが持つ認証情報はそれだけ（IMAP / LLM の認証情報は持たない）。
//
// 通知の中身は差出人・件名・そのメールを開く URL だけで、本文は載せない。
// URL を開くには Web メールへのログイン（パスキー）が要る。
package notify

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"unbox/internal/index"
)

// ---- ntfy

// Message は ntfy に送る1件。
type Message struct {
	Topic    string   `json:"topic"`
	Title    string   `json:"title,omitempty"`
	Message  string   `json:"message"`
	Click    string   `json:"click,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Priority int      `json:"priority,omitempty"`
}

// Ntfy は ntfy の発行クライアント。
type Ntfy struct {
	URL   string // 例: http://ntfy:80（コンテナ間の内部通信）
	Token string // 発行用トークン（tk_...）。ログに出さない
	HTTP  *http.Client
}

// Publish は1件送る。
func (n *Ntfy) Publish(ctx context.Context, m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(n.URL, "/")+"/", bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if n.Token != "" {
		req.Header.Set("Authorization", "Bearer "+n.Token)
	}
	c := n.HTTP
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	res, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("ntfy: %w", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("ntfy: %s", res.Status)
	}
	return nil
}

// ---- 記録（notify.db）

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS notified (
	mkey       TEXT PRIMARY KEY,
	message_id TEXT NOT NULL,
	status     TEXT NOT NULL,   -- sent / skipped / error
	reason     TEXT NOT NULL DEFAULT '',
	attempts   INTEGER NOT NULL DEFAULT 0,
	at         INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS notified_message_id ON notified(message_id);
`

// 通知の状態
const (
	StatusSent    = "sent"
	StatusSkipped = "skipped"
	StatusError   = "error"
)

// Store は通知の記録。同じメールを二度通知しないために使う。
type Store struct{ db *sql.DB }

// OpenStore は通知の記録を開く。
func OpenStore(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	q := url.Values{}
	for _, p := range []string{"journal_mode(WAL)", "busy_timeout(10000)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close は閉じる。
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) meta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) setMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Since は通知を始めた時刻（これより前に取り込んだメールは通知しない）。初回に現在時刻を記録する。
func (s *Store) Since(ctx context.Context) (int64, error) {
	v, err := s.meta(ctx, "since")
	if err != nil {
		return 0, err
	}
	if v == "" {
		now := time.Now().Unix()
		return now, s.setMeta(ctx, "since", strconv.FormatInt(now, 10))
	}
	return strconv.ParseInt(v, 10, 64)
}

type record struct {
	status   string
	attempts int
}

func (s *Store) get(ctx context.Context, mkey string) (*record, error) {
	var r record
	err := s.db.QueryRowContext(ctx, `SELECT status, attempts FROM notified WHERE mkey = ?`, mkey).Scan(&r.status, &r.attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &r, err
}

func (s *Store) sentMessageID(ctx context.Context, mid string) (bool, error) {
	if mid == "" {
		return false, nil
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM notified WHERE message_id = ? AND status = 'sent'`, mid).Scan(&n)
	return n > 0, err
}

func (s *Store) put(ctx context.Context, c index.Candidate, status, reason string, attempts int) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO notified(mkey, message_id, status, reason, attempts, at) VALUES (?,?,?,?,?,?)
		ON CONFLICT(mkey) DO UPDATE SET status = excluded.status, reason = excluded.reason, attempts = excluded.attempts, at = excluded.at`,
		c.MKey, c.MessageID, status, reason, attempts, time.Now().Unix())
	return err
}

// ---- 通知

// Notifier は新着メールを通知する。
type Notifier struct {
	Index   *index.DB
	Store   *Store
	Ntfy    *Ntfy
	BaseURL string // Web メールの公開 URL（通知のリンク）
	Topic   string // 新着の通知先（例: mail-new）
	Folders []string
	// MaxAge より古い日付のメールは通知しない（Learning.Clean から INBOX に戻されたメールなど）
	MaxAge time.Duration
	// Batch を超える件数が一度に来たら、1件にまとめる（障害から戻ったときなど）
	Batch int
	// Minimal なら差出人・件名を載せない（「新着メール」だけ）
	Minimal     bool
	MaxAttempts int

	// 死活監視：全体の同期が Stale より長く成功していなければ AlertTopic に知らせる
	AlertTopic string
	Stale      time.Duration
}

// RunOnce は未通知の新着を通知する。送った件数を返す。
func (n *Notifier) RunOnce(ctx context.Context) (int, error) {
	since, err := n.Store.Since(ctx)
	if err != nil {
		return 0, err
	}
	folders := n.Folders
	if len(folders) == 0 {
		folders = []string{"INBOX"}
	}
	cands, err := n.Index.DeliveredSince(ctx, folders, since)
	if err != nil {
		return 0, err
	}
	maxAttempts := n.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 5
	}

	type pending struct {
		c        index.Candidate
		attempts int
	}
	var todo []pending
	for _, c := range cands {
		prev, err := n.Store.get(ctx, c.MKey)
		if err != nil {
			return 0, err
		}
		if prev != nil && (prev.status != StatusError || prev.attempts >= maxAttempts) {
			continue
		}
		attempts := 0
		if prev != nil {
			attempts = prev.attempts
		}
		reason := ""
		switch dup, err := n.Store.sentMessageID(ctx, c.MessageID); {
		case err != nil:
			return 0, err
		case c.Spam:
			reason = "spam"
		case dup:
			reason = "duplicate"
		case n.MaxAge > 0 && !c.Date.IsZero() && c.Date.Unix() > 0 && time.Since(c.Date) > n.MaxAge:
			reason = "old"
		}
		if reason != "" {
			if err := n.Store.put(ctx, c, StatusSkipped, reason, attempts); err != nil {
				return 0, err
			}
			continue
		}
		todo = append(todo, pending{c, attempts})
	}
	if len(todo) == 0 {
		return 0, nil
	}

	batch := n.Batch
	if batch <= 0 {
		batch = 5
	}
	mark := func(p pending, err error) error {
		if err != nil {
			return n.Store.put(ctx, p.c, StatusError, err.Error(), p.attempts+1)
		}
		return n.Store.put(ctx, p.c, StatusSent, "", p.attempts+1)
	}
	if len(todo) > batch {
		err := n.Ntfy.Publish(ctx, Message{
			Topic: n.Topic, Title: "新着メール", Message: fmt.Sprintf("新着メールが %d 件あります", len(todo)),
			Click: strings.TrimRight(n.BaseURL, "/") + "/", Tags: []string{"email"},
		})
		for _, p := range todo {
			if e := mark(p, err); e != nil {
				return 0, e
			}
		}
		if err != nil {
			return 0, err
		}
		log.Printf("notified %d messages (summary)", len(todo))
		return len(todo), nil
	}
	sent := 0
	var firstErr error
	for _, p := range todo {
		err := n.Ntfy.Publish(ctx, n.message(p.c))
		if e := mark(p, err); e != nil {
			return sent, e
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sent++
		log.Printf("notified %s", p.c.MKey) // 差出人・件名はログに出さない
	}
	return sent, firstErr
}

func (n *Notifier) message(c index.Candidate) Message {
	link := strings.TrimRight(n.BaseURL, "/") + "/open?id=" + strconv.FormatInt(c.ID, 10)
	if c.MessageID != "" {
		link += "&mid=" + url.QueryEscape(c.MessageID)
	}
	m := Message{Topic: n.Topic, Click: link, Tags: []string{"email"}}
	if n.Minimal {
		m.Title, m.Message = "新着メール", "新しいメールが届きました"
		return m
	}
	m.Title = clip(senderName(c.From), 80)
	m.Message = clip(c.Subject, 200)
	if m.Message == "" {
		m.Message = "(件名なし)"
	}
	if m.Title == "" {
		m.Title = "新着メール"
	}
	return m
}

// senderName は "名前 <addr>" から名前を取り出す（無ければアドレス）。
func senderName(from string) string {
	from = strings.TrimSpace(from)
	if i := strings.LastIndexByte(from, '<'); i >= 0 {
		name := strings.Trim(strings.TrimSpace(from[:i]), `"`)
		if name != "" {
			return name
		}
		return strings.Trim(from[i:], "<>")
	}
	return from
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// CheckHealth は全体の同期が止まっていないかを確かめ、状態が変わったときだけ知らせる。
func (n *Notifier) CheckHealth(ctx context.Context) error {
	if n.AlertTopic == "" || n.Stale <= 0 {
		return nil
	}
	v, err := n.Index.Meta(ctx, index.MetaLastIndexOK)
	if err != nil {
		return err
	}
	last, _ := strconv.ParseInt(v, 10, 64)
	stale := last == 0 || time.Since(time.Unix(last, 0)) > n.Stale
	alerted, err := n.Store.meta(ctx, "alerted")
	if err != nil {
		return err
	}
	switch {
	case stale && alerted == "":
		msg := "メールの同期が一度も成功していません"
		if last > 0 {
			msg = fmt.Sprintf("メールの同期が %s から成功していません（%s 以上）", time.Unix(last, 0).Format("01/02 15:04"), n.Stale)
		}
		if err := n.Ntfy.Publish(ctx, Message{Topic: n.AlertTopic, Title: "Unbox：同期が止まっています", Message: msg,
			Tags: []string{"warning"}, Priority: 4}); err != nil {
			return err
		}
		log.Printf("alert: sync stale")
		return n.Store.setMeta(ctx, "alerted", "1")
	case !stale && alerted != "":
		if err := n.Ntfy.Publish(ctx, Message{Topic: n.AlertTopic, Title: "Unbox：同期が戻りました",
			Message: "メールの同期が再び成功しました", Tags: []string{"white_check_mark"}}); err != nil {
			return err
		}
		log.Printf("alert: sync recovered")
		return n.Store.setMeta(ctx, "alerted", "")
	}
	return nil
}

// Loop は interval ごとに通知と死活監視を繰り返す。
func (n *Notifier) Loop(ctx context.Context, interval time.Duration) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := n.RunOnce(ctx); err != nil && ctx.Err() == nil {
			log.Printf("notify: %v", err)
		}
		if err := n.CheckHealth(ctx); err != nil && ctx.Err() == nil {
			log.Printf("health: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
