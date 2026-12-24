package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"unbox/internal/config"
)

// SearchOptions は検索の範囲と並び。
type SearchOptions struct {
	Limit  int
	Offset int
	// DefaultExclude は folder: の指定がないときに対象外にするフォルダ（Junk / Trash など）
	DefaultExclude []string
	// CountOnly なら件数だけを数える（評価ツール用）
	CountOnly bool
}

// Hit は検索結果の1行。本文は含まない。
type Hit struct {
	ID         int64
	FolderPath string
	FolderName string
	Path       string
	MKey       string // Maildir のキー（判定の記録との照合用。Message のときだけ入る）
	UID        uint32
	Flags      string
	Date       time.Time
	Size       int
	MessageID  string
	Subject    string
	From       string
	FromAddr   string
	To         string
	HasAttach  bool
	Spam       bool
	Preview    string
}

// Result は検索結果。
type Result struct {
	Total   int
	Hits    []Hit
	Elapsed time.Duration
}

// Search は q で検索する。日付の新しい順に返す。
func (db *DB) Search(ctx context.Context, q *Query, opt SearchOptions) (*Result, error) {
	start := time.Now()
	if opt.Limit <= 0 {
		opt.Limit = 50
	}
	from, where, args, err := db.buildSQL(ctx, q, opt)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}

	if err := db.sql.QueryRowContext(ctx, "SELECT count(*) "+from+cond, args...).Scan(&res.Total); err != nil {
		return nil, fmt.Errorf("count: %w", err)
	}
	if opt.CountOnly || res.Total == 0 {
		res.Elapsed = time.Since(start)
		return res, nil
	}

	sel := `SELECT m.id, f.path, f.name, m.path, m.uid, m.flags, m.date, m.size, m.message_id,
		m.subject, m.from_disp, m.from_addr, m.to_disp, m.has_attach, m.spam, m.preview ` +
		from + " JOIN folders f ON f.id = m.folder_id" + cond +
		" ORDER BY m.date DESC, m.id DESC LIMIT ? OFFSET ?"
	rows, err := db.sql.QueryContext(ctx, sel, append(args, opt.Limit, opt.Offset)...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var h Hit
		var date int64
		if err := rows.Scan(&h.ID, &h.FolderPath, &h.FolderName, &h.Path, &h.UID, &h.Flags, &date, &h.Size, &h.MessageID,
			&h.Subject, &h.From, &h.FromAddr, &h.To, &h.HasAttach, &h.Spam, &h.Preview); err != nil {
			return nil, err
		}
		h.Date = time.Unix(date, 0)
		res.Hits = append(res.Hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	res.Elapsed = time.Since(start)
	return res, nil
}

// SearchString は検索文字列を解析して検索する。
func (db *DB) SearchString(ctx context.Context, s string, opt SearchOptions) (*Result, error) {
	q, err := ParseQuery(s, time.Local)
	if err != nil {
		return nil, err
	}
	return db.Search(ctx, q, opt)
}

// buildSQL は FROM 句・WHERE 条件・引数を組み立てる。
//
//   - 3文字以上の語は trigram の表（fts）の MATCH にまとめる。
//   - 3文字未満の語は 1・2文字グラムの表（grams）の MATCH にまとめる（grams.go）。
func (db *DB) buildSQL(ctx context.Context, q *Query, opt SearchOptions) (string, []string, []any, error) {
	var triParts, gramParts []string
	var where []string
	var args []any

	for _, t := range q.Terms {
		n := db.norm.String(t.Text)
		if n == "" {
			continue
		}
		cols := "{" + strings.Join(fieldColumns[t.Field], " ") + "} : "
		table, expr := "fts", cols+ftsQuote(n)
		if utf8.RuneCountInString(n) < 3 {
			table, expr = "grams", cols+gramToken(n)
		}
		switch {
		case t.Neg:
			where = append(where, "m.id NOT IN (SELECT rowid FROM "+table+" WHERE "+table+" MATCH ?)")
			args = append(args, expr)
		case table == "fts":
			triParts = append(triParts, expr)
		default:
			gramParts = append(gramParts, expr)
		}
	}

	from := "FROM messages m"
	var pre []string
	var preArgs []any
	if len(triParts) > 0 {
		from = "FROM fts JOIN messages m ON m.id = fts.rowid"
		pre = append(pre, "fts MATCH ?")
		preArgs = append(preArgs, strings.Join(triParts, " AND "))
	}
	if len(gramParts) > 0 {
		pre = append(pre, "m.id IN (SELECT rowid FROM grams WHERE grams MATCH ?)")
		preArgs = append(preArgs, strings.Join(gramParts, " AND "))
	}
	where = append(pre, where...)
	args = append(preArgs, args...)

	// フォルダ
	include, exclude, err := db.folderFilter(ctx, q, opt)
	if err != nil {
		return "", nil, nil, err
	}
	if include != nil {
		if len(include) == 0 {
			where = append(where, "0")
		} else {
			where = append(where, "m.folder_id IN ("+placeholders(len(include))+")")
			args = append(args, include...)
		}
	}
	if len(exclude) > 0 {
		where = append(where, "m.folder_id NOT IN ("+placeholders(len(exclude))+")")
		args = append(args, exclude...)
	}

	if q.FolderID != 0 {
		where = append(where, "m.folder_id = ?")
		args = append(args, q.FolderID)
	}

	if !q.After.IsZero() {
		where = append(where, "m.date >= ?")
		args = append(args, q.After.Unix())
	}
	if !q.Before.IsZero() {
		where = append(where, "m.date < ?")
		args = append(args, q.Before.Unix())
	}
	if q.HasAttachment != nil {
		where = append(where, "m.has_attach = ?")
		args = append(args, *q.HasAttachment)
	}
	if q.Spam != nil {
		where = append(where, "m.spam = ?")
		args = append(args, *q.Spam)
	}
	if q.Unread != nil {
		if *q.Unread {
			where = append(where, "instr(m.flags, 'S') = 0")
		} else {
			where = append(where, "instr(m.flags, 'S') > 0")
		}
	}
	if q.Flagged != nil {
		if *q.Flagged {
			where = append(where, "instr(m.flags, 'F') > 0")
		} else {
			where = append(where, "instr(m.flags, 'F') = 0")
		}
	}
	return from, where, args, nil
}

// folderFilter は対象にする・除外するフォルダ ID を返す。include が nil なら全フォルダ。
func (db *DB) folderFilter(ctx context.Context, q *Query, opt SearchOptions) (include, exclude []any, err error) {
	excl := q.NotFolders
	if len(q.Folders) == 0 && q.FolderID == 0 {
		excl = append(append([]string(nil), excl...), opt.DefaultExclude...)
	}
	if len(q.Folders) == 0 && len(excl) == 0 {
		return nil, nil, nil
	}
	rows, err := db.sql.QueryContext(ctx, `SELECT id, path, name FROM folders`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	if len(q.Folders) > 0 {
		include = []any{}
	}
	for rows.Next() {
		var id int64
		var p, n string
		if err := rows.Scan(&id, &p, &n); err != nil {
			return nil, nil, err
		}
		if len(q.Folders) > 0 && config.MatchFolder(q.Folders, p, n) {
			include = append(include, id)
		}
		if config.MatchFolder(excl, p, n) {
			exclude = append(exclude, id)
		}
	}
	return include, exclude, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// ftsQuote は FTS5 の文字列リテラルにする（" は二重にする）。
func ftsQuote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// MatchIDs は q に一致するメールの ID をすべて返す（診断ツール用）。
func (db *DB) MatchIDs(ctx context.Context, q *Query, opt SearchOptions) (map[int64]bool, error) {
	from, where, args, err := db.buildSQL(ctx, q, opt)
	if err != nil {
		return nil, err
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := db.sql.QueryContext(ctx, "SELECT m.id "+from+cond, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// MessageRef は診断・表示用のメールの所在。
type MessageRef struct {
	ID         int64
	FolderPath string
	FolderName string
	Path       string
	MessageID  string
	Subject    string
}

// Messages は（除外フォルダを除く）全メールの所在を返す。
func (db *DB) Messages(ctx context.Context, exclude []string) ([]MessageRef, error) {
	_, ex, err := db.folderFilter(ctx, &Query{}, SearchOptions{DefaultExclude: exclude})
	if err != nil {
		return nil, err
	}
	q := `SELECT m.id, f.path, f.name, m.path, m.message_id, m.subject FROM messages m JOIN folders f ON f.id = m.folder_id`
	if len(ex) > 0 {
		q += " WHERE m.folder_id NOT IN (" + placeholders(len(ex)) + ")"
	}
	rows, err := db.sql.QueryContext(ctx, q, ex...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MessageRef
	for rows.Next() {
		var r MessageRef
		if err := rows.Scan(&r.ID, &r.FolderPath, &r.FolderName, &r.Path, &r.MessageID, &r.Subject); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FolderInfo はフォルダ一覧の1行。
type FolderInfo struct {
	ID     int64
	Path   string
	Name   string
	Total  int
	Unread int
}

// Folders はフォルダの一覧と件数・未読数を返す。INBOX を先頭にし、残りは表示名の順。
func (db *DB) Folders(ctx context.Context) ([]FolderInfo, error) {
	rows, err := db.sql.QueryContext(ctx, `SELECT f.id, f.path, f.name,
		count(m.id), coalesce(sum(m.id IS NOT NULL AND instr(m.flags, 'S') = 0), 0)
		FROM folders f LEFT JOIN messages m ON m.folder_id = f.id
		GROUP BY f.id
		ORDER BY f.path = 'INBOX' DESC, f.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FolderInfo
	for rows.Next() {
		var f FolderInfo
		if err := rows.Scan(&f.ID, &f.Path, &f.Name, &f.Total, &f.Unread); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ErrNotFound は指定したメールが索引にないことを示す。
var ErrNotFound = errors.New("not found")

// Message は ID で1通の情報を返す。
func (db *DB) Message(ctx context.Context, id int64) (*Hit, error) {
	var h Hit
	var date int64
	err := db.sql.QueryRowContext(ctx, `SELECT m.id, f.path, f.name, m.path, m.mkey, m.uid, m.flags, m.date, m.size, m.message_id,
		m.subject, m.from_disp, m.from_addr, m.to_disp, m.has_attach, m.spam, m.preview
		FROM messages m JOIN folders f ON f.id = m.folder_id WHERE m.id = ?`, id).Scan(
		&h.ID, &h.FolderPath, &h.FolderName, &h.Path, &h.MKey, &h.UID, &h.Flags, &date, &h.Size, &h.MessageID,
		&h.Subject, &h.From, &h.FromAddr, &h.To, &h.HasAttach, &h.Spam, &h.Preview)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	h.Date = time.Unix(date, 0)
	return &h, nil
}

// Neighbors は、q の一覧（Search と同じ並び）で cur の1つ上（newer）と1つ下（older）のメールを返す。無ければ nil。
// cur 自身が q に一致しなくなっていてもよい（is:unread の結果から開いて既読になったときなど）。
func (db *DB) Neighbors(ctx context.Context, q *Query, opt SearchOptions, cur *Hit) (newer, older *Hit, err error) {
	from, where, args, err := db.buildSQL(ctx, q, opt)
	if err != nil {
		return nil, nil, err
	}
	args = append(args, cur.Date.Unix(), cur.ID)
	one := func(cmp, dir string) (*Hit, error) {
		cond := " WHERE " + strings.Join(append(where[:len(where):len(where)], "(m.date, m.id) "+cmp+" (?, ?)"), " AND ")
		var h Hit
		err := db.sql.QueryRowContext(ctx, "SELECT m.id, m.subject "+from+cond+
			" ORDER BY m.date "+dir+", m.id "+dir+" LIMIT 1", args...).Scan(&h.ID, &h.Subject)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("neighbors: %w", err)
		}
		return &h, nil
	}
	if newer, err = one(">", "ASC"); err != nil {
		return nil, nil, err
	}
	if older, err = one("<", "DESC"); err != nil {
		return nil, nil, err
	}
	return newer, older, nil
}

// Candidate は迷惑メール判定の候補。
type Candidate struct {
	ID         int64
	FolderPath string
	MKey       string
	Path       string
	MessageID  string
	Delivered  int64
	Date       time.Time
	Subject    string
	From       string
	Spam       bool
}

// DeliveredSince は、patterns に一致するフォルダで、since 以降に取り込んだメールを返す。
// 取り込んだ時刻は Maildir のファイル名の時刻で、再索引しても変わらない。
func (db *DB) DeliveredSince(ctx context.Context, patterns []string, since int64) ([]Candidate, error) {
	folders, err := db.Folders(ctx)
	if err != nil {
		return nil, err
	}
	var ids []any
	for _, f := range folders {
		if config.MatchFolder(patterns, f.Path, f.Name) {
			ids = append(ids, f.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := db.sql.QueryContext(ctx, `SELECT m.id, f.path, m.mkey, m.path, m.message_id, m.delivered,
		m.date, m.subject, m.from_disp, m.spam
		FROM messages m JOIN folders f ON f.id = m.folder_id
		WHERE m.folder_id IN (`+placeholders(len(ids))+`) AND m.delivered >= ? ORDER BY m.delivered`, append(ids, since)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Candidate
	for rows.Next() {
		var c Candidate
		var date int64
		if err := rows.Scan(&c.ID, &c.FolderPath, &c.MKey, &c.Path, &c.MessageID, &c.Delivered,
			&date, &c.Subject, &c.From, &c.Spam); err != nil {
			return nil, err
		}
		c.Date = time.Unix(date, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}

// FolderByName は IMAP 名・パス・表示名のどれかでフォルダを探す。無ければ空。
func (db *DB) FolderByName(ctx context.Context, name string) (FolderInfo, bool) {
	folders, err := db.Folders(ctx)
	if err != nil {
		return FolderInfo{}, false
	}
	for _, f := range folders {
		if config.MatchFolder([]string{name}, f.Path, f.Name) {
			return f, true
		}
	}
	return FolderInfo{}, false
}
