// Package index はローカル Maildir から SQLite（メタデータ + FTS5 trigram）の索引を作り、検索する。
//
// SQLite はキャッシュであり、いつでも全件から作り直せる（Rebuild）。
package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	"unbox/internal/normalize"
)

// schemaVersion はテーブル定義を変えたら上げる。不一致なら再索引を求める。
const schemaVersion = "3"

const schema = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS folders (
	id    INTEGER PRIMARY KEY,
	path  TEXT NOT NULL UNIQUE,  -- Maildir ルートからの相対パス
	name  TEXT NOT NULL          -- 表示名（修正UTF-7 デコード済み）
);
CREATE TABLE IF NOT EXISTS messages (
	id          INTEGER PRIMARY KEY,
	folder_id   INTEGER NOT NULL REFERENCES folders(id),
	mkey        TEXT NOT NULL,     -- Maildir のファイル名からフラグを除いたもの
	path        TEXT NOT NULL,     -- Maildir ルートからの相対パス（フラグ変更で変わる）
	uid         INTEGER NOT NULL DEFAULT 0,
	flags       TEXT NOT NULL DEFAULT '',
	date        INTEGER NOT NULL,  -- UNIX 秒
	size        INTEGER NOT NULL,
	message_id  TEXT NOT NULL DEFAULT '',
	in_reply_to TEXT NOT NULL DEFAULT '',
	refs        TEXT NOT NULL DEFAULT '',
	subject     TEXT NOT NULL DEFAULT '',
	from_disp   TEXT NOT NULL DEFAULT '',
	from_addr   TEXT NOT NULL DEFAULT '',
	to_disp     TEXT NOT NULL DEFAULT '',
	cc_disp     TEXT NOT NULL DEFAULT '',
	has_attach  INTEGER NOT NULL DEFAULT 0,
	spam        INTEGER NOT NULL DEFAULT 0,
	spam_info   TEXT NOT NULL DEFAULT '',
	preview     TEXT NOT NULL DEFAULT '',
	indexed_at  INTEGER NOT NULL,
	delivered   INTEGER NOT NULL DEFAULT 0, -- Maildir のファイル名の時刻（取り込んだ時刻。再索引しても変わらない）
	UNIQUE (folder_id, mkey)
);
CREATE INDEX IF NOT EXISTS messages_date ON messages(date DESC);
CREATE INDEX IF NOT EXISTS messages_folder_date ON messages(folder_id, date DESC);
CREATE INDEX IF NOT EXISTS messages_message_id ON messages(message_id);

-- 正規化済みテキストの全文索引。rowid = messages.id。
-- trigram で任意の位置からの部分一致を引く（3文字以上の語）。
-- 本文そのものは持たない（contentless）。表示には Maildir のファイルを読む。
CREATE VIRTUAL TABLE IF NOT EXISTS fts USING fts5(
	subject, sender, recipients, body, attachments,
	tokenize = 'trigram case_sensitive 1',
	content = '', contentless_delete = 1
);

-- 3文字未満の語用：1文字・2文字グラムのトークン（grams.go）。rowid = messages.id。
CREATE VIRTUAL TABLE IF NOT EXISTS grams USING fts5(
	subject, sender, recipients, body, attachments,
	tokenize = 'ascii', detail = column,
	content = '', contentless_delete = 1
);
`

// DB は索引のハンドル。
type DB struct {
	sql  *sql.DB
	norm normalize.Options
}

// ErrNeedsReindex は既存の索引が現在の設定（正規化・スキーマ）と合わないことを示す。
var ErrNeedsReindex = errors.New("索引の形式が現在の設定と一致しません。`unbox reindex` で作り直してください")

// Open は索引を開く（無ければ作る）。正規化の設定が既存の索引と違えば ErrNeedsReindex を返す。
func Open(path string, norm normalize.Options) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	q := url.Values{}
	for _, p := range []string{
		"journal_mode(WAL)",
		"synchronous(NORMAL)",
		"busy_timeout(10000)",
		"foreign_keys(ON)",
		"temp_store(MEMORY)",
		"mmap_size(1073741824)",
		"cache_size(-65536)", // 64MiB
	} {
		q.Add("_pragma", p)
	}
	dsn := "file:" + path + "?" + q.Encode()
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db := &DB{sql: sdb, norm: norm}
	if err := db.init(context.Background()); err != nil {
		sdb.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) init(ctx context.Context) error {
	if _, err := db.sql.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	want := map[string]string{"schema": schemaVersion, "normalize": db.norm.Version()}
	for k, v := range want {
		var cur string
		err := db.sql.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, k).Scan(&cur)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := db.sql.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?)`, k, v); err != nil {
				return err
			}
		case err != nil:
			return err
		case cur != v:
			return fmt.Errorf("%w（%s: 索引=%s, 設定=%s）", ErrNeedsReindex, k, cur, v)
		}
	}
	return nil
}

// SetSeen は索引の上だけで既読・未読を変える。VPS への反映と同期を待たずに、画面に出すため。
// このあと Maildir のファイル側の既読が変われば、索引器がそれに合わせる。
func (db *DB) SetSeen(ctx context.Context, id int64, seen bool) error {
	q := `UPDATE messages SET flags = replace(flags, 'S', '') WHERE id = ? AND instr(flags, 'S') > 0`
	if seen {
		q = `UPDATE messages SET flags = flags || 'S' WHERE id = ? AND instr(flags, 'S') = 0`
	}
	_, err := db.sql.ExecContext(ctx, q, id)
	return err
}

// Close は索引を閉じる。
func (db *DB) Close() error { return db.sql.Close() }

// SQL は内部の *sql.DB を返す（診断ツール用）。
func (db *DB) SQL() *sql.DB { return db.sql }

// Normalize は索引と同じ正規化をかける。
func (db *DB) Normalize(s string) string { return db.norm.String(s) }

// Remove は索引ファイルを削除する（再索引用）。
func Remove(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// Stats は索引の件数。
type Stats struct {
	Folders  int
	Messages int
}

// Stats は件数を返す。
func (db *DB) Stats(ctx context.Context) (Stats, error) {
	var s Stats
	err := db.sql.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM folders), (SELECT count(*) FROM messages)`).Scan(&s.Folders, &s.Messages)
	return s, err
}

// Optimize は FTS の断片をまとめる（大量投入のあとに呼ぶ）。
func (db *DB) Optimize(ctx context.Context) error {
	for _, t := range []string{"fts", "grams"} {
		if _, err := db.sql.ExecContext(ctx, `INSERT INTO `+t+`(`+t+`) VALUES('optimize')`); err != nil {
			return err
		}
	}
	_, err := db.sql.ExecContext(ctx, `PRAGMA optimize`)
	return err
}

// MetaLastIndexOK は全体の同期（unbox index）が最後に成功した時刻（UNIX 秒）の鍵。
const MetaLastIndexOK = "last_index_ok"

// SetMeta は meta に値を保存する。
func (db *DB) SetMeta(ctx context.Context, key, value string) error {
	_, err := db.sql.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Meta は meta の値を返す。無ければ空。
func (db *DB) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := db.sql.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// MessageIDsByMessageID は Message-ID が一致するメールの ID を、新しい順に返す（通知のリンク用）。
func (db *DB) MessageIDsByMessageID(ctx context.Context, mid string) ([]int64, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT id FROM messages WHERE message_id = ? ORDER BY delivered DESC`, mid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
