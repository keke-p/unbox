// Package state は作り直せない「状態」（パスキー、セッション、登録用トークン）を SQLite に保存する。
//
// 索引（internal/index）は Maildir から作り直せるキャッシュだが、ここにあるものは作り直せない。
// バックアップの対象にすること（SPEC 9章）。
package state

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS credentials (
	id        BLOB PRIMARY KEY,      -- WebAuthn の credential ID
	name      TEXT NOT NULL,         -- 登録時に付けた名前（例: phone）
	data      TEXT NOT NULL,         -- webauthn.Credential の JSON
	created   INTEGER NOT NULL,
	last_used INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash BLOB PRIMARY KEY,     -- Cookie の値の SHA-256（値そのものは保存しない）
	csrf       TEXT NOT NULL,
	credential BLOB NOT NULL,        -- ログインに使ったパスキー（削除時にセッションも消す）
	created    INTEGER NOT NULL,
	expires    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS enroll_tokens (
	token_hash BLOB PRIMARY KEY,
	name       TEXT NOT NULL,
	expires    INTEGER NOT NULL
);
`

// Store は状態 DB。
type Store struct {
	db *sql.DB
}

// Open は状態 DB を開く（無ければ作る）。ファイルは所有者だけが読めるようにする。
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	q := url.Values{}
	for _, p := range []string{"journal_mode(WAL)", "synchronous(FULL)", "busy_timeout(10000)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("state schema: %w", err)
	}
	os.Chmod(path, 0o600)
	return &Store{db: db}, nil
}

// Close は DB を閉じる。
func (s *Store) Close() error { return s.db.Close() }

// RandomToken は URL に使える乱数のトークンを返す。
func RandomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// UserHandle は WebAuthn のユーザー ID（乱数 32 バイト）を返す。初回に作る。
func (s *Store) UserHandle(ctx context.Context) ([]byte, error) {
	var v []byte
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'user_handle'`).Scan(&v)
	if err == nil {
		return v, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	v = make([]byte, 32)
	if _, err := rand.Read(v); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO meta(key, value) VALUES ('user_handle', ?)`, v); err != nil {
		return nil, err
	}
	return s.UserHandle(ctx)
}

// Passkey は登録済みのパスキー。
type Passkey struct {
	ID       []byte
	Name     string
	Cred     webauthn.Credential
	Created  time.Time
	LastUsed time.Time
}

// Passkeys は登録済みのパスキーを返す。
func (s *Store) Passkeys(ctx context.Context) ([]Passkey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, data, created, last_used FROM credentials ORDER BY created`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Passkey
	for rows.Next() {
		var p Passkey
		var data string
		var created, used int64
		if err := rows.Scan(&p.ID, &p.Name, &data, &created, &used); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &p.Cred); err != nil {
			return nil, fmt.Errorf("credential %x: %w", p.ID, err)
		}
		p.Created = time.Unix(created, 0)
		if used > 0 {
			p.LastUsed = time.Unix(used, 0)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AddPasskey はパスキーを保存する。
func (s *Store) AddPasskey(ctx context.Context, name string, c *webauthn.Credential) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO credentials(id, name, data, created) VALUES (?, ?, ?, ?)`,
		c.ID, name, string(data), time.Now().Unix())
	return err
}

// UpdatePasskey はログイン後の署名カウンタなどを保存する。
func (s *Store) UpdatePasskey(ctx context.Context, c *webauthn.Credential) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE credentials SET data = ?, last_used = ? WHERE id = ?`,
		string(data), time.Now().Unix(), c.ID)
	return err
}

// RemovePasskey はパスキーと、それでログインしたセッションを消す。
func (s *Store) RemovePasskey(ctx context.Context, id []byte) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	r, err := tx.ExecContext(ctx, `DELETE FROM credentials WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE credential = ?`, id); err != nil {
		return false, err
	}
	n, _ := r.RowsAffected()
	return n > 0, tx.Commit()
}

// CreateEnrollToken はパスキー登録用のワンタイムトークンを作る。
func (s *Store) CreateEnrollToken(ctx context.Context, name string, ttl time.Duration) (string, error) {
	tok := RandomToken(32)
	_, err := s.db.ExecContext(ctx, `INSERT INTO enroll_tokens(token_hash, name, expires) VALUES (?, ?, ?)`,
		hash(tok), name, time.Now().Add(ttl).Unix())
	return tok, err
}

// ErrInvalidToken はトークンが無い・期限切れ・使用済みであることを示す。
var ErrInvalidToken = errors.New("invalid or expired token")

// CheckEnrollToken はトークンが有効なら、登録するパスキーの名前を返す（消費しない）。
func (s *Store) CheckEnrollToken(ctx context.Context, tok string) (string, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `SELECT name FROM enroll_tokens WHERE token_hash = ? AND expires > ?`,
		hash(tok), time.Now().Unix()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrInvalidToken
	}
	return name, err
}

// ConsumeEnrollToken はトークンを使用済みにする。すでに無ければ ErrInvalidToken。
func (s *Store) ConsumeEnrollToken(ctx context.Context, tok string) error {
	r, err := s.db.ExecContext(ctx, `DELETE FROM enroll_tokens WHERE token_hash = ? AND expires > ?`, hash(tok), time.Now().Unix())
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrInvalidToken
	}
	return nil
}

// Session はログイン中のセッション。
type Session struct {
	CSRF    string
	Expires time.Time
}

// CreateSession はセッションを作り、Cookie に入れる値を返す。
func (s *Store) CreateSession(ctx context.Context, credID []byte, ttl time.Duration) (string, *Session, error) {
	tok := RandomToken(32)
	sess := &Session{CSRF: RandomToken(24), Expires: time.Now().Add(ttl)}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(token_hash, csrf, credential, created, expires) VALUES (?, ?, ?, ?, ?)`,
		hash(tok), sess.CSRF, credID, time.Now().Unix(), sess.Expires.Unix())
	if err != nil {
		return "", nil, err
	}
	return tok, sess, nil
}

// LookupSession は Cookie の値からセッションを引く。無効なら nil。
func (s *Store) LookupSession(ctx context.Context, tok string) (*Session, error) {
	if tok == "" {
		return nil, nil
	}
	var sess Session
	var exp int64
	err := s.db.QueryRowContext(ctx, `SELECT csrf, expires FROM sessions WHERE token_hash = ? AND expires > ?`,
		hash(tok), time.Now().Unix()).Scan(&sess.CSRF, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sess.Expires = time.Unix(exp, 0)
	return &sess, nil
}

// DeleteSession はログアウトする。
func (s *Store) DeleteSession(ctx context.Context, tok string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, hash(tok))
	return err
}

// DeleteAllSessions はすべてのセッションを消す（全端末からログアウト）。
func (s *Store) DeleteAllSessions(ctx context.Context) (int64, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM sessions`)
	if err != nil {
		return 0, err
	}
	return r.RowsAffected()
}

// Cleanup は期限切れのセッションとトークンを消す。
func (s *Store) Cleanup(ctx context.Context) error {
	now := time.Now().Unix()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires <= ?`, now); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM enroll_tokens WHERE expires <= ?`, now)
	return err
}
