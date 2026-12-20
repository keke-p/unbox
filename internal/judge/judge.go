// Package judge は新着メールの迷惑メール判定を行う（SPEC 14章）。
//
// 段階3はシャドーモード：判定して記録するだけで、メールは動かさない。メールに付いている
// VPS 側の llmfilter の結果（X-Spam-Probability）も記録し、`unbox judge report` で突き合わせる。
//
// 判定には既存の llmfilter をそのまま使う（`llmfilter --json` にメールを標準入力で渡す）。
// このプロセスが持つのは LLM の API キーだけ（llmfilter の環境変数）で、IMAP の認証情報は持たない。
package judge

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"unbox/internal/index"
	"unbox/internal/mailparse"
)

// 判定の状態
const (
	StatusDone    = "done"
	StatusError   = "error"   // 失敗（再試行する）
	StatusSkipped = "skipped" // 判定しない（許可した差出人など）
)

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS verdicts (
	mkey            TEXT PRIMARY KEY,   -- Maildir のキー（再索引しても変わらない）
	folder          TEXT NOT NULL,
	message_id      TEXT NOT NULL,
	status          TEXT NOT NULL,
	probability     REAL,
	reason          TEXT NOT NULL DEFAULT '',
	rule            INTEGER NOT NULL DEFAULT 0, -- 決定的な規則で確定したか
	vps_probability REAL,                       -- VPS 側の llmfilter の結果（X-Spam-Probability）
	attempts        INTEGER NOT NULL DEFAULT 0,
	judged_at       INTEGER NOT NULL,
	error           TEXT NOT NULL DEFAULT ''
);
`

// Store は判定の記録（judge.db）。索引と違い作り直せないので、バックアップの対象にする。
type Store struct{ db *sql.DB }

// OpenStore は判定の記録を開く。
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

// Since は判定を始めた時刻（これより前に取り込んだメールは判定しない）。初回に現在時刻を記録する。
func (s *Store) Since(ctx context.Context) (int64, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'since'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		now := time.Now().Unix()
		_, err = s.db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES ('since', ?)`, strconv.FormatInt(now, 10))
		return now, err
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

// Verdict は判定の記録1件。
type Verdict struct {
	MKey           string
	Folder         string
	MessageID      string
	Status         string
	Probability    *float64
	Reason         string
	Rule           bool
	VPSProbability *float64
	Attempts       int
	JudgedAt       time.Time
	Error          string
}

// Get は mkey の判定を返す。無ければ nil。
func (s *Store) Get(ctx context.Context, mkey string) (*Verdict, error) {
	rows, err := s.query(ctx, `WHERE mkey = ?`, mkey)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// All はすべての判定を返す（新しい順）。
func (s *Store) All(ctx context.Context) ([]Verdict, error) {
	return s.query(ctx, `ORDER BY judged_at DESC`)
}

func (s *Store) query(ctx context.Context, where string, args ...any) ([]Verdict, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT mkey, folder, message_id, status, probability, reason, rule,
		vps_probability, attempts, judged_at, error FROM verdicts `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Verdict
	for rows.Next() {
		var v Verdict
		var p, vp sql.NullFloat64
		var at int64
		if err := rows.Scan(&v.MKey, &v.Folder, &v.MessageID, &v.Status, &p, &v.Reason, &v.Rule, &vp, &v.Attempts, &at, &v.Error); err != nil {
			return nil, err
		}
		if p.Valid {
			v.Probability = &p.Float64
		}
		if vp.Valid {
			v.VPSProbability = &vp.Float64
		}
		v.JudgedAt = time.Unix(at, 0)
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) put(ctx context.Context, v *Verdict) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO verdicts(mkey, folder, message_id, status, probability, reason, rule,
		vps_probability, attempts, judged_at, error) VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(mkey) DO UPDATE SET folder = excluded.folder, status = excluded.status, probability = excluded.probability,
		reason = excluded.reason, rule = excluded.rule, vps_probability = excluded.vps_probability,
		attempts = excluded.attempts, judged_at = excluded.judged_at, error = excluded.error`,
		v.MKey, v.Folder, v.MessageID, v.Status, v.Probability, v.Reason, v.Rule, v.VPSProbability, v.Attempts,
		v.JudgedAt.Unix(), v.Error)
	return err
}

// Judge は判定を行う。
type Judge struct {
	Index   *index.DB
	Store   *Store
	MailDir string
	// Command は判定のコマンド（例: ["llmfilter", "--json"]）。メールを標準入力で渡す。
	Command     []string
	Folders     []string // 判定するフォルダ（既定: INBOX）
	Timeout     time.Duration
	MaxAttempts int
	// TrustedHeader が付いたメールは判定しない（procmail が許可した差出人に付ける。SPEC 14章）
	TrustedHeader string
}

// RunOnce は未判定のメールを判定する。判定した件数を返す。
func (j *Judge) RunOnce(ctx context.Context) (int, error) {
	since, err := j.Store.Since(ctx)
	if err != nil {
		return 0, err
	}
	folders := j.Folders
	if len(folders) == 0 {
		folders = []string{"INBOX"}
	}
	cands, err := j.Index.DeliveredSince(ctx, folders, since)
	if err != nil {
		return 0, err
	}
	maxAttempts := j.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	n := 0
	for _, c := range cands {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		prev, err := j.Store.Get(ctx, c.MKey)
		if err != nil {
			return n, err
		}
		if prev != nil && (prev.Status != StatusError || prev.Attempts >= maxAttempts) {
			continue
		}
		v := j.judgeOne(ctx, c, prev)
		if err := j.Store.put(ctx, v); err != nil {
			return n, err
		}
		n++
		// メールの内容（件名・差出人）はログに出さない
		if v.Status == StatusDone {
			log.Printf("judged %s: %.2f (vps %s)", c.MKey, *v.Probability, fmtProb(v.VPSProbability))
		} else {
			log.Printf("judge %s: %s %s", c.MKey, v.Status, v.Error)
		}
	}
	return n, nil
}

func (j *Judge) judgeOne(ctx context.Context, c index.Candidate, prev *Verdict) *Verdict {
	v := &Verdict{MKey: c.MKey, Folder: c.FolderPath, MessageID: c.MessageID, JudgedAt: time.Now()}
	if prev != nil {
		v.Attempts = prev.Attempts
	}
	raw, err := os.ReadFile(filepath.Join(j.MailDir, filepath.FromSlash(c.Path)))
	if err != nil {
		v.Status, v.Error = StatusError, "read: "+err.Error()
		v.Attempts++
		return v
	}
	h := mailparse.Parse(headerOnly(raw)).Header
	if p, err := strconv.ParseFloat(strings.TrimSpace(h.Get("X-Spam-Probability")), 64); err == nil {
		v.VPSProbability = &p
	}
	if j.TrustedHeader != "" && h.Has(j.TrustedHeader) {
		v.Status, v.Reason = StatusSkipped, "trusted: "+strings.TrimSpace(h.Get(j.TrustedHeader))
		return v
	}

	v.Attempts++
	res, err := j.run(ctx, raw)
	if err != nil {
		v.Status, v.Error = StatusError, err.Error()
		return v
	}
	if res.Error {
		// llmfilter は API の失敗を確率 0 として返す。ここでは「未判定」として扱い、あとで再試行する。
		v.Status, v.Error = StatusError, res.Reason
		return v
	}
	v.Status, v.Probability, v.Reason, v.Rule = StatusDone, &res.Probability, res.Reason, res.Rule
	return v
}

// headerOnly はヘッダ部分だけを返す（判定の前処理に本文の解析は要らない）。
func headerOnly(raw []byte) []byte {
	for _, sep := range [][]byte{[]byte("\r\n\r\n"), []byte("\n\n")} {
		if i := bytes.Index(raw, sep); i >= 0 {
			return raw[:i+len(sep)]
		}
	}
	return raw
}

type result struct {
	Probability float64 `json:"probability"`
	Reason      string  `json:"reason"`
	Rule        bool    `json:"rule"`
	Error       bool    `json:"error"`
}

func (j *Judge) run(ctx context.Context, raw []byte) (*result, error) {
	if len(j.Command) == 0 {
		return nil, errors.New("判定のコマンド（UNBOX_JUDGE_COMMAND）が設定されていません")
	}
	timeout := j.Timeout
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, j.Command[0], j.Command[1:]...)
	cmd.Stdin = bytes.NewReader(raw)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	// llmfilter --json は「迷惑メールなら 0、そうでなければ 1」で終わる。1 はエラーではない。
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 1) {
		return nil, fmt.Errorf("%s: %w: %s", j.Command[0], err, truncate(strings.TrimSpace(stderr.String()), 200))
	}
	out := bytes.TrimSpace(stdout.Bytes())
	if i := bytes.LastIndexByte(out, '\n'); i >= 0 { // 最後の行が JSON
		out = out[i+1:]
	}
	var r result
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, fmt.Errorf("判定の出力が JSON ではありません: %w", err)
	}
	if r.Probability < 0 || r.Probability > 1 {
		return nil, fmt.Errorf("確率が範囲外です: %v", r.Probability)
	}
	return &r, nil
}

// Loop は interval ごとに RunOnce を繰り返す。
func (j *Judge) Loop(ctx context.Context, interval time.Duration) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := j.RunOnce(ctx); err != nil && ctx.Err() == nil {
			log.Printf("judge: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func fmtProb(p *float64) string {
	if p == nil {
		return "-"
	}
	return fmt.Sprintf("%.2f", *p)
}
