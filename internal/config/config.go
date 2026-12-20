// Package config は環境変数から設定を読む。
//
// ホスト名・フォルダ名・通知ルールはコードに直書きせず、ここを通して渡す（SPEC 12章）。
// 例は deploy/unbox.env.example を参照。
package config

import (
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Config はアプリ全体の設定。
type Config struct {
	MailDir string // ローカル Maildir ミラーのルート（UNBOX_MAILDIR）
	DBPath  string // SQLite のパス（UNBOX_DB）

	// IndexExclude は索引しないフォルダ（UNBOX_INDEX_EXCLUDE、カンマ区切り、末尾 * で前方一致）
	IndexExclude []string
	// SearchExclude は folder: 指定がない検索で対象外にするフォルダ（UNBOX_SEARCH_EXCLUDE）
	SearchExclude []string

	FoldKana bool // ひらがな・カタカナを同一視する（UNBOX_FOLD_KANA=1）。変えたら再索引が必要

	// SpamRules は迷惑メール判定のヘッダ規則（UNBOX_SPAM_HEADERS、"Header=前方一致" をカンマ区切り）
	SpamRules []SpamRule

	Workers      int // 解析の並列数（UNBOX_WORKERS、既定は CPU 数）
	MaxBodyChars int // 1通あたり索引する本文の最大文字数（UNBOX_MAX_BODY_CHARS）

	// Web UI（段階2）
	BaseURL    string        // 公開 URL（UNBOX_BASE_URL、例: https://mail.example.net）。パスキーの RP ID になる
	Listen     string        // 待ち受けるアドレス（UNBOX_LISTEN、既定 :8080）
	StateDB    string        // 状態 DB（UNBOX_STATE_DB）。パスキー・セッション。バックアップの対象
	SessionTTL time.Duration // セッションの有効期間（UNBOX_SESSION_TTL、既定 720h）
	SameSite   string        // セッション Cookie の SameSite（UNBOX_COOKIE_SAMESITE、strict / lax）
	AppName    string        // 画面とパスキーに出す名前（UNBOX_APP_NAME、既定 Unbox）

	// 操作サービス（段階3）。IMAP / SMTP の認証情報はこのプロセスだけが読む
	OpsListen        string   // 操作サービスの待ち受け（UNBOX_OPS_LISTEN、既定 :8081）。Traefik では公開しない
	OpsURL           string   // Web UI から見た操作サービスの URL（UNBOX_OPS_URL）。空なら操作のボタンを出さない
	OpsTokenFile     string   // Web UI と操作サービスの共有トークンのファイル（UNBOX_OPS_TOKEN_FILE）
	IMAPAddr         string   // UNBOX_IMAP_ADDR（例: vps.example.net:993）
	IMAPSecurity     string   // UNBOX_IMAP_SECURITY（tls / starttls）
	IMAPUser         string   // UNBOX_IMAP_USER
	IMAPPasswordFile string   // UNBOX_IMAP_PASSWORD_FILE（例: /run/secrets/imap_password）
	SMTPAddr         string   // UNBOX_SMTP_ADDR（例: vps.example.net:465）
	SMTPSecurity     string   // UNBOX_SMTP_SECURITY（tls / starttls）
	SMTPUser         string   // UNBOX_SMTP_USER（既定は IMAP と同じ）
	SMTPPasswordFile string   // UNBOX_SMTP_PASSWORD_FILE（既定は IMAP と同じ）
	SyncCommand      []string // 操作のあとの同期（UNBOX_SYNC_COMMAND、{folder} はフォルダのパス）。空白で区切る
	SentFolder       string   // 送信済み（UNBOX_SENT_FOLDER、IMAP 名）
	TrashFolder      string   // ゴミ箱（UNBOX_TRASH_FOLDER、IMAP 名）
	SpamFolder       string   // 「迷惑メール」の移動先（UNBOX_SPAM_FOLDER、例: Learning.Spam）
	HamFolder        string   // 「迷惑メールではない」の移動先（UNBOX_HAM_FOLDER、例: Learning.Clean）
	Identities       string   // 差出人の一覧（UNBOX_IDENTITIES、"名前 <addr>" をカンマ区切り。先頭が既定）
	MarkReadOnOpen   bool     // 開いたら既読にする（UNBOX_MARK_READ_ON_OPEN、既定 1）

	// 迷惑メールの判定（段階3はシャドーモード）
	JudgeDB       string        // 判定の記録（UNBOX_JUDGE_DB）。作り直せないのでバックアップの対象
	JudgeCommand  []string      // 判定のコマンド（UNBOX_JUDGE_COMMAND、既定 "llmfilter --json"）
	JudgeFolders  []string      // 判定するフォルダ（UNBOX_JUDGE_FOLDERS、既定 INBOX）
	JudgeInterval time.Duration // 新着を確かめる間隔（UNBOX_JUDGE_INTERVAL、既定 15s）
	TrustedHeader string        // 判定しない印のヘッダ（UNBOX_TRUSTED_HEADER、既定 X-Unbox-Trusted）
}

// SpamRule はヘッダ名と、値の前方一致（大文字小文字を区別しない）。
type SpamRule struct {
	Header string
	Prefix string
}

// Load は環境変数から設定を読む。
func Load() Config {
	c := Config{
		MailDir:      env("UNBOX_MAILDIR", "./data/mail"),
		DBPath:       env("UNBOX_DB", "./data/unbox.db"),
		IndexExclude: list(os.Getenv("UNBOX_INDEX_EXCLUDE")),
		FoldKana:     boolEnv("UNBOX_FOLD_KANA"),
		Workers:      intEnv("UNBOX_WORKERS", runtime.NumCPU()),
		MaxBodyChars: intEnv("UNBOX_MAX_BODY_CHARS", 1<<20),
		BaseURL:      os.Getenv("UNBOX_BASE_URL"),
		Listen:       env("UNBOX_LISTEN", ":8080"),
		StateDB:      env("UNBOX_STATE_DB", "./data/state.db"),
		SessionTTL:   durEnv("UNBOX_SESSION_TTL", 720*time.Hour),
		SameSite:     strings.ToLower(env("UNBOX_COOKIE_SAMESITE", "strict")),
		AppName:      env("UNBOX_APP_NAME", "Unbox"),

		OpsListen:        env("UNBOX_OPS_LISTEN", ":8081"),
		OpsURL:           os.Getenv("UNBOX_OPS_URL"),
		OpsTokenFile:     os.Getenv("UNBOX_OPS_TOKEN_FILE"),
		IMAPAddr:         os.Getenv("UNBOX_IMAP_ADDR"),
		IMAPSecurity:     env("UNBOX_IMAP_SECURITY", "tls"),
		IMAPUser:         os.Getenv("UNBOX_IMAP_USER"),
		IMAPPasswordFile: os.Getenv("UNBOX_IMAP_PASSWORD_FILE"),
		SMTPAddr:         os.Getenv("UNBOX_SMTP_ADDR"),
		SMTPSecurity:     env("UNBOX_SMTP_SECURITY", "tls"),
		SyncCommand:      strings.Fields(os.Getenv("UNBOX_SYNC_COMMAND")),
		SentFolder:       os.Getenv("UNBOX_SENT_FOLDER"),
		TrashFolder:      os.Getenv("UNBOX_TRASH_FOLDER"),
		SpamFolder:       os.Getenv("UNBOX_SPAM_FOLDER"),
		HamFolder:        os.Getenv("UNBOX_HAM_FOLDER"),
		Identities:       os.Getenv("UNBOX_IDENTITIES"),
		MarkReadOnOpen:   env("UNBOX_MARK_READ_ON_OPEN", "1") != "0",

		JudgeDB:       env("UNBOX_JUDGE_DB", "./data/judge.db"),
		JudgeCommand:  strings.Fields(env("UNBOX_JUDGE_COMMAND", "llmfilter --json")),
		JudgeFolders:  list(env("UNBOX_JUDGE_FOLDERS", "INBOX")),
		JudgeInterval: durEnv("UNBOX_JUDGE_INTERVAL", 15*time.Second),
		TrustedHeader: env("UNBOX_TRUSTED_HEADER", "X-Unbox-Trusted"),
	}
	c.SMTPUser = env("UNBOX_SMTP_USER", c.IMAPUser)
	c.SMTPPasswordFile = env("UNBOX_SMTP_PASSWORD_FILE", c.IMAPPasswordFile)
	c.SearchExclude = list(os.Getenv("UNBOX_SEARCH_EXCLUDE"))
	spam := os.Getenv("UNBOX_SPAM_HEADERS")
	if spam == "" {
		spam = "X-Spam-Flag=yes"
	}
	c.SpamRules = ParseSpamRules(spam)
	if c.Workers < 1 {
		c.Workers = 1
	}
	return c
}

// ParseSpamRules は "X-Spam-Flag=yes,X-LLMFilter=spam" の形式を解析する。
func ParseSpamRules(s string) []SpamRule {
	var out []SpamRule
	for _, item := range list(s) {
		h, v, _ := strings.Cut(item, "=")
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		out = append(out, SpamRule{Header: h, Prefix: strings.TrimSpace(v)})
	}
	return out
}

// MatchFolder は、フォルダ（DB 上のパスと表示名）がパターンのどれかに一致するかを返す。
// 大文字小文字は区別しない。パターン末尾の * は前方一致。"." と "/" は同一視する（IMAP 名で書けるように）。
func MatchFolder(patterns []string, folderPath, folderName string) bool {
	for _, p := range patterns {
		if matchOne(p, folderPath) || matchOne(p, folderName) {
			return true
		}
	}
	return false
}

func matchOne(pattern, name string) bool {
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, ".", "/")) }
	p, n := norm(pattern), norm(name)
	if strings.HasSuffix(p, "*") {
		return strings.HasPrefix(n, strings.TrimSuffix(p, "*"))
	}
	ok, _ := path.Match(p, n)
	return ok || p == n
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func boolEnv(k string) bool {
	v := strings.ToLower(os.Getenv(k))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func intEnv(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func durEnv(k string, def time.Duration) time.Duration {
	if v := os.Getenv(k); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

func list(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ReadSecret はシークレットのファイルを読む（前後の空白・改行は除く）。中身はログに出さないこと。
func ReadSecret(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}
