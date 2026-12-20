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
	}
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
