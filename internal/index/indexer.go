package index

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"unbox/internal/config"
	"unbox/internal/maildir"
	"unbox/internal/mailparse"
)

// Indexer はローカル Maildir と索引を同期させる。何度実行しても同じ状態になる（冪等）。
type Indexer struct {
	DB           *DB
	Root         string
	Exclude      []string // 索引しないフォルダのパターン
	SpamRules    []config.SpamRule
	Workers      int
	MaxBodyChars int
	BatchSize    int
	// Progress は進捗の報告先（nil なら報告しない）。メールの中身は渡さない。
	Progress func(folder string, done, total int)
}

// SyncResult は1回の同期の結果。
type SyncResult struct {
	Added    int
	Updated  int // フラグ・パスの変更
	Removed  int
	Failed   int
	NewIDs   []int64 // 今回追加したメールの ID（通知に渡す）
	Duration time.Duration
}

type dbRow struct {
	id   int64
	path string
}

type job struct {
	folderID int64
	entry    maildir.Entry
}

type parsed struct {
	job
	doc *document
	err error
}

// Run は全フォルダを同期する。onlyFolders を指定すると、そのフォルダだけを対象にする
// （削除されたフォルダの掃除は全体実行のときだけ行う）。
func (ix *Indexer) Run(ctx context.Context, onlyFolders ...string) (*SyncResult, error) {
	start := time.Now()
	if ix.Workers < 1 {
		ix.Workers = 1
	}
	if ix.BatchSize < 1 {
		ix.BatchSize = 500
	}
	folders, err := maildir.ListFolders(ix.Root)
	if err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}
	res := &SyncResult{}

	var targets []maildir.Folder
	for _, f := range folders {
		if config.MatchFolder(ix.Exclude, f.Path, f.Name) {
			continue
		}
		if len(onlyFolders) > 0 && !config.MatchFolder(onlyFolders, f.Path, f.Name) {
			continue
		}
		targets = append(targets, f)
	}

	if len(onlyFolders) == 0 {
		if err := ix.removeStaleFolders(ctx, targets, res); err != nil {
			return nil, err
		}
	}
	for _, f := range targets {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if err := ix.syncFolder(ctx, f, res); err != nil {
			return res, fmt.Errorf("folder %s: %w", f.Path, err)
		}
	}
	res.Duration = time.Since(start)
	if len(onlyFolders) == 0 {
		// 全体の同期が成功した時刻（死活監視に使う。フォルダだけの同期では更新しない）
		if err := ix.DB.SetMeta(ctx, MetaLastIndexOK, strconv.FormatInt(time.Now().Unix(), 10)); err != nil {
			return res, err
		}
	}
	return res, nil
}

// removeStaleFolders はディスクから消えた（または除外された）フォルダの索引を消す。
func (ix *Indexer) removeStaleFolders(ctx context.Context, keep []maildir.Folder, res *SyncResult) error {
	keepSet := map[string]bool{}
	for _, f := range keep {
		keepSet[f.Path] = true
	}
	rows, err := ix.DB.sql.QueryContext(ctx, `SELECT id, path FROM folders`)
	if err != nil {
		return err
	}
	var stale []int64
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			rows.Close()
			return err
		}
		if !keepSet[p] {
			stale = append(stale, id)
		}
	}
	rows.Close()
	for _, id := range stale {
		tx, err := ix.DB.sql.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		r, err := tx.ExecContext(ctx, `DELETE FROM fts WHERE rowid IN (SELECT id FROM messages WHERE folder_id = ?)`, id)
		if err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM grams WHERE rowid IN (SELECT id FROM messages WHERE folder_id = ?)`, id)
		}
		if err == nil {
			r, err = tx.ExecContext(ctx, `DELETE FROM messages WHERE folder_id = ?`, id)
		}
		if err == nil {
			n, _ := r.RowsAffected()
			res.Removed += int(n)
			_, err = tx.ExecContext(ctx, `DELETE FROM folders WHERE id = ?`, id)
		}
		if err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (ix *Indexer) folderID(ctx context.Context, f maildir.Folder) (int64, error) {
	_, err := ix.DB.sql.ExecContext(ctx,
		`INSERT INTO folders(path, name) VALUES (?, ?) ON CONFLICT(path) DO UPDATE SET name = excluded.name`, f.Path, f.Name)
	if err != nil {
		return 0, err
	}
	var id int64
	err = ix.DB.sql.QueryRowContext(ctx, `SELECT id FROM folders WHERE path = ?`, f.Path).Scan(&id)
	return id, err
}

func (ix *Indexer) syncFolder(ctx context.Context, f maildir.Folder, res *SyncResult) error {
	fid, err := ix.folderID(ctx, f)
	if err != nil {
		return err
	}
	entries, err := maildir.List(ix.Root, f)
	if err != nil {
		return err
	}

	existing := map[string]dbRow{}
	rows, err := ix.DB.sql.QueryContext(ctx, `SELECT id, mkey, path FROM messages WHERE folder_id = ?`, fid)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r dbRow
		var key string
		if err := rows.Scan(&r.id, &key, &r.path); err != nil {
			rows.Close()
			return err
		}
		existing[key] = r
	}
	rows.Close()

	var toAdd []maildir.Entry
	type upd struct {
		id          int64
		path, flags string
		keepSeen    bool // ファイル側の既読は変わっていない（索引の既読を残す）
	}
	var toUpdate []upd
	for _, e := range entries {
		r, ok := existing[e.Key]
		if !ok {
			toAdd = append(toAdd, e)
			continue
		}
		delete(existing, e.Key)
		// フラグはファイル名に入っているので、パスが同じならファイル側は変わっていない。
		// 索引の flags とは比べない（Web UI が先に付けた既読を、同期で戻ってくる前に消してしまうため。SetSeen）。
		if r.path != e.Rel {
			keep := maildir.PathSeen(r.path) == e.Seen()
			toUpdate = append(toUpdate, upd{r.id, e.Rel, e.Flags, keep})
		}
	}
	// existing に残ったものはディスクから消えたメール
	var toRemove []int64
	for _, r := range existing {
		toRemove = append(toRemove, r.id)
	}

	if len(toUpdate) > 0 || len(toRemove) > 0 {
		tx, err := ix.DB.sql.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, u := range toUpdate {
			unseen := strings.ReplaceAll(u.flags, "S", "")
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET path = ?,
				flags = CASE WHEN NOT ? THEN ? WHEN instr(flags, 'S') > 0 THEN ? ELSE ? END WHERE id = ?`,
				u.path, u.keepSeen, u.flags, unseen+"S", unseen, u.id); err != nil {
				tx.Rollback()
				return err
			}
		}
		for _, id := range toRemove {
			for _, q := range []string{`DELETE FROM fts WHERE rowid = ?`, `DELETE FROM grams WHERE rowid = ?`} {
				if _, err := tx.ExecContext(ctx, q, id); err != nil {
					tx.Rollback()
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE id = ?`, id); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		res.Updated += len(toUpdate)
		res.Removed += len(toRemove)
	}

	if len(toAdd) == 0 {
		return nil
	}
	return ix.addAll(ctx, f, fid, toAdd, res)
}

// addAll は解析を並列に、書き込みを1本で行う。
func (ix *Indexer) addAll(ctx context.Context, f maildir.Folder, fid int64, entries []maildir.Entry, res *SyncResult) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan job)
	out := make(chan parsed, ix.Workers*4)
	var wg sync.WaitGroup
	for i := 0; i < ix.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				doc, err := ix.parseFile(j.entry)
				select {
				case out <- parsed{job: j, doc: doc, err: err}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, e := range entries {
			select {
			case jobs <- job{folderID: fid, entry: e}:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(out)
	}()

	w := &batchWriter{db: ix.DB, size: ix.BatchSize}
	done := 0
	for p := range out {
		done++
		if p.err != nil {
			// ファイルが同期中に消えた等。次回の実行で整合する。
			res.Failed++
			continue
		}
		id, err := w.add(ctx, p.folderID, p.entry, p.doc)
		if err != nil {
			cancel()
			w.rollback()
			return err
		}
		res.Added++
		res.NewIDs = append(res.NewIDs, id)
		if ix.Progress != nil && done%1000 == 0 {
			ix.Progress(f.Path, done, len(entries))
		}
	}
	if err := w.commit(); err != nil {
		return err
	}
	if ix.Progress != nil {
		ix.Progress(f.Path, done, len(entries))
	}
	return ctx.Err()
}

func (ix *Indexer) parseFile(e maildir.Entry) (*document, error) {
	raw, err := os.ReadFile(filepath.Join(ix.Root, filepath.FromSlash(e.Rel)))
	if err != nil {
		return nil, err
	}
	m := mailparse.Parse(raw)
	d := buildDocument(m, len(raw), ix.DB.norm.String, ix.SpamRules, ix.MaxBodyChars)
	if d.date == 0 {
		d.date = deliveryTime(e.Key)
	}
	return d, nil
}

// deliveryTime は Maildir のファイル名の先頭（配送時刻の UNIX 秒）を返す。取れなければ 0。
func deliveryTime(key string) int64 {
	var t int64
	for i := 0; i < len(key) && key[i] >= '0' && key[i] <= '9'; i++ {
		t = t*10 + int64(key[i]-'0')
		if t > 1<<40 {
			return 0
		}
	}
	return t
}

// document は索引に入れる1通分の値。
type document struct {
	date                                  int64
	size                                  int
	messageID, inReplyTo, refs            string
	subject, fromDisp, fromAddr           string
	toDisp, ccDisp                        string
	hasAttach, spam                       bool
	spamInfo, preview                     string
	nSubject, nSender, nRecipients, nBody string
	nAttachments                          string
}

func buildDocument(m *mailparse.Message, size int, norm func(string) string, rules []config.SpamRule, maxBody int) *document {
	d := &document{
		size:      size,
		messageID: m.MessageID,
		inReplyTo: m.InReplyTo,
		refs:      strings.Join(m.References, " "),
		subject:   m.Subject,
		fromDisp:  m.From,
		fromAddr:  m.FromAddr,
		toDisp:    m.To,
		ccDisp:    m.Cc,
		hasAttach: m.HasAttachment(),
	}
	if !m.Date.IsZero() {
		d.date = m.Date.Unix()
	}
	var spamInfo []string
	for _, r := range rules {
		v := strings.TrimSpace(m.Header.Get(r.Header))
		if v == "" {
			continue
		}
		if r.Prefix == "" || strings.HasPrefix(strings.ToLower(v), strings.ToLower(r.Prefix)) {
			d.spam = true
			spamInfo = append(spamInfo, r.Header+": "+truncate(v, 200))
		}
	}
	d.spamInfo = strings.Join(spamInfo, "\n")

	body := m.BodyText()
	d.preview = makePreview(m)
	d.nSubject = norm(m.Subject)
	d.nSender = norm(m.From)
	d.nRecipients = norm(m.To + " " + m.Cc)
	d.nBody = truncate(norm(body), maxBody)
	d.nAttachments = norm(strings.Join(m.AttachmentNames(), "\n"))
	return d
}

func makePreview(m *mailparse.Message) string {
	var src string
	if len(m.PlainText) > 0 {
		src = m.PlainText[0]
	} else if len(m.HTMLText) > 0 {
		src = m.HTMLText[0]
	}
	if len(src) > 4096 {
		src = src[:4096]
	}
	src = strings.Join(strings.Fields(src), " ")
	return truncate(src, 200)
}

// truncate は s を最大 n 文字に切り詰める（UTF-8 の文字境界を守る）。
func truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for c := 0; c < n; c++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}

// batchWriter は一定件数ごとにトランザクションを確定させる。
type batchWriter struct {
	db    *DB
	size  int
	tx    *sql.Tx
	insM  *sql.Stmt
	insF  *sql.Stmt
	insG  *sql.Stmt
	count int
}

func (w *batchWriter) begin(ctx context.Context) error {
	tx, err := w.db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	insM, err := tx.PrepareContext(ctx, `INSERT INTO messages
		(folder_id, mkey, path, uid, flags, date, size, message_id, in_reply_to, refs,
		 subject, from_disp, from_addr, to_disp, cc_disp, has_attach, spam, spam_info, preview, indexed_at, delivered)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(folder_id, mkey) DO UPDATE SET path = excluded.path, flags = excluded.flags
		RETURNING id`)
	if err != nil {
		tx.Rollback()
		return err
	}
	insF, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO fts(rowid, subject, sender, recipients, body, attachments) VALUES (?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		return err
	}
	insG, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO grams(rowid, subject, sender, recipients, body, attachments) VALUES (?,?,?,?,?,?)`)
	if err != nil {
		tx.Rollback()
		return err
	}
	w.tx, w.insM, w.insF, w.insG, w.count = tx, insM, insF, insG, 0
	return nil
}

func (w *batchWriter) add(ctx context.Context, fid int64, e maildir.Entry, d *document) (int64, error) {
	if w.tx == nil {
		if err := w.begin(ctx); err != nil {
			return 0, err
		}
	}
	var id int64
	err := w.insM.QueryRowContext(ctx, fid, e.Key, e.Rel, e.UID, e.Flags, d.date, d.size, d.messageID, d.inReplyTo, d.refs,
		d.subject, d.fromDisp, d.fromAddr, d.toDisp, d.ccDisp, d.hasAttach, d.spam, d.spamInfo, d.preview, time.Now().Unix(),
		deliveryTime(e.Key)).Scan(&id)
	if err != nil {
		return 0, err
	}
	if _, err := w.insF.ExecContext(ctx, id, d.nSubject, d.nSender, d.nRecipients, d.nBody, d.nAttachments); err != nil {
		return 0, err
	}
	if _, err := w.insG.ExecContext(ctx, id, gramTokens(d.nSubject), gramTokens(d.nSender), gramTokens(d.nRecipients),
		gramTokens(d.nBody), gramTokens(d.nAttachments)); err != nil {
		return 0, err
	}
	w.count++
	if w.count >= w.size {
		if err := w.commit(); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (w *batchWriter) commit() error {
	if w.tx == nil {
		return nil
	}
	w.insM.Close()
	w.insF.Close()
	w.insG.Close()
	err := w.tx.Commit()
	w.tx = nil
	return err
}

func (w *batchWriter) rollback() {
	if w.tx != nil {
		w.tx.Rollback()
		w.tx = nil
	}
}
