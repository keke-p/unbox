// Command unbox は個人用 Web メール Unbox の CLI。
//
// 段階1（索引と検索）のサブコマンド：
//
//	unbox index [-folder F]...   ローカル Maildir と索引を同期する（冪等）
//	unbox reindex                索引を捨てて全件から作り直す
//	unbox search [-n N] QUERY    検索する
//	unbox eval FILE.tsv          受け入れ基準を評価する
//	unbox diag [-field body] [-expect FILE] TERM   取りこぼしを診断する
//	unbox stats                  件数を表示する
//	unbox devcorpus -out DIR     テスト用の合成メールを作る
//
// 設定は環境変数で渡す（internal/config、deploy/unbox.env.example）。
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"unbox/internal/config"
	"unbox/internal/diag"
	"unbox/internal/eval"
	"unbox/internal/index"
	"unbox/internal/normalize"
	"unbox/internal/testcorpus"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := config.Load()
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "index":
		err = cmdIndex(ctx, cfg, args, false)
	case "reindex":
		err = cmdIndex(ctx, cfg, args, true)
	case "search":
		err = cmdSearch(ctx, cfg, args)
	case "eval":
		err = cmdEval(ctx, cfg, args)
	case "diag":
		err = cmdDiag(ctx, cfg, args)
	case "stats":
		err = cmdStats(ctx, cfg)
	case "serve":
		err = cmdServe(ctx, cfg)
	case "passkey":
		err = cmdPasskey(ctx, cfg, args)
	case "logout-all":
		err = cmdLogoutAll(ctx, cfg)
	case "healthcheck":
		err = cmdHealthcheck(cfg)
	case "devcorpus":
		err = cmdDevCorpus(args)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		var ex exitCode
		if errors.As(err, &ex) {
			os.Exit(int(ex))
		}
		os.Exit(1)
	}
}

type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func usage() {
	fmt.Fprint(os.Stderr, `usage: unbox <command> [flags]

commands:
  index [-folder F]...                 ローカル Maildir と索引を同期する
  reindex                              索引を作り直す（正規化の設定を変えたとき）
  search [-n N] [-offset N] QUERY      検索する（- で始まる語は "--" の後に書く）
  eval [-limit 1s] FILE.tsv            受け入れ基準を評価する
  diag [-field body] [-expect FILE] TERM   取りこぼしを診断する
  stats                                件数を表示する
  serve                                Web UI を起動する（UNBOX_BASE_URL が必要）
  passkey enroll [-name N] [-ttl 10m]  パスキーの登録用 URL（ワンタイム）を発行する
  passkey list                         登録済みのパスキーを表示する
  passkey remove ID                    パスキーを削除する（そのパスキーのセッションも消える）
  logout-all                           すべての端末をログアウトさせる
  healthcheck                          Web UI の /healthz を確かめる（Docker の HEALTHCHECK 用）
  devcorpus -out DIR [-n N]            テスト用の合成メールと基準値ファイルを作る

environment:
  UNBOX_MAILDIR UNBOX_DB UNBOX_INDEX_EXCLUDE UNBOX_SEARCH_EXCLUDE UNBOX_FOLD_KANA
  UNBOX_SPAM_HEADERS UNBOX_WORKERS UNBOX_MAX_BODY_CHARS
  UNBOX_BASE_URL UNBOX_LISTEN UNBOX_STATE_DB UNBOX_SESSION_TTL UNBOX_COOKIE_SAMESITE UNBOX_APP_NAME
`)
}

func normOpts(cfg config.Config) normalize.Options {
	return normalize.Options{FoldKana: cfg.FoldKana}
}

func openDB(cfg config.Config) (*index.DB, error) {
	return index.Open(cfg.DBPath, normOpts(cfg))
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(s string) error { *m = append(*m, s); return nil }

func cmdIndex(ctx context.Context, cfg config.Config, args []string, rebuild bool) error {
	fs := flag.NewFlagSet("index", flag.ExitOnError)
	var folders multiFlag
	fs.Var(&folders, "folder", "このフォルダだけを同期する（複数可、末尾 * で前方一致）")
	quiet := fs.Bool("q", false, "進捗を表示しない")
	fs.Parse(args)

	// IDLE 通知と定期実行が重なっても、索引の更新は1本ずつにする
	unlock, err := lockFile(cfg.DBPath + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	if rebuild {
		if len(folders) > 0 {
			return errors.New("reindex は全フォルダが対象です（-folder は使えません）")
		}
		if err := index.Remove(cfg.DBPath); err != nil {
			return err
		}
	}
	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()

	ix := &index.Indexer{
		DB:           db,
		Root:         cfg.MailDir,
		Exclude:      cfg.IndexExclude,
		SpamRules:    cfg.SpamRules,
		Workers:      cfg.Workers,
		MaxBodyChars: cfg.MaxBodyChars,
	}
	if !*quiet {
		ix.Progress = func(folder string, done, total int) {
			fmt.Fprintf(os.Stderr, "\r%-30s %d/%d", folder, done, total)
			if done == total {
				fmt.Fprintln(os.Stderr)
			}
		}
	}
	res, err := ix.Run(ctx, folders...)
	if res != nil {
		fmt.Printf("added=%d updated=%d removed=%d failed=%d time=%s\n",
			res.Added, res.Updated, res.Removed, res.Failed, res.Duration.Round(time.Millisecond))
	}
	if err != nil {
		return err
	}
	if rebuild || (res != nil && res.Added > 1000) {
		if !*quiet {
			fmt.Fprintln(os.Stderr, "optimizing index...")
		}
		return db.Optimize(ctx)
	}
	return nil
}

func cmdSearch(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	n := fs.Int("n", 20, "表示する件数")
	offset := fs.Int("offset", 0, "先頭から飛ばす件数")
	all := fs.Bool("all", false, "UNBOX_SEARCH_EXCLUDE のフォルダも含める")
	fs.Parse(args)
	query := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(query) == "" {
		return errors.New("検索語を指定してください")
	}
	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	opt := index.SearchOptions{Limit: *n, Offset: *offset}
	if !*all {
		opt.DefaultExclude = cfg.SearchExclude
	}
	res, err := db.SearchString(ctx, query, opt)
	if err != nil {
		return err
	}
	for _, h := range res.Hits {
		flags := h.Flags
		if flags == "" {
			flags = "-"
		}
		att := " "
		if h.HasAttach {
			att = "@"
		}
		fmt.Printf("%6d  %s  %-4s%s %-16s  %-30s  %s\n", h.ID, h.Date.Format("2006-01-02 15:04"), flags, att,
			clip(h.FolderName, 16), clip(h.From, 30), clip(h.Subject, 60))
	}
	fmt.Printf("\n%d件（%s）\n", res.Total, res.Elapsed.Round(time.Microsecond))
	return nil
}

// clip は表示幅ではなく文字数で切る（簡易）。
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func cmdEval(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	limit := fs.Duration("limit", time.Second, "1検索の制限時間")
	warm := fs.Int("warm", 1, "計測前に同じ検索を実行する回数（キャッシュを温める）")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("基準値ファイル（TSV）を1つ指定してください")
	}
	cases, err := eval.ReadTSVFile(fs.Arg(0))
	if err != nil {
		return err
	}
	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	outs := eval.Run(ctx, db, cases, cfg.SearchExclude, *warm)
	if fails := eval.Print(os.Stdout, outs, *limit); fails > 0 {
		return exitCode(1)
	}
	return nil
}

func cmdDiag(ctx context.Context, cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("diag", flag.ExitOnError)
	field := fs.String("field", "body", "body / from / to / subject / filename / any")
	expect := fs.String("expect", "", "Dovecot で当たったメールの Message-ID 一覧（1行1件）")
	max := fs.Int("max", 50, "表示する件数の上限（分類ごとの件数は全件数える）")
	fs.Parse(args)
	term := strings.Join(fs.Args(), " ")
	if term == "" {
		return errors.New("検索語を指定してください")
	}
	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()

	opt := diag.Options{Root: cfg.MailDir, Field: *field, Term: term, Exclude: cfg.SearchExclude, Workers: cfg.Workers}
	if *expect != "" {
		ids, err := readMessageIDs(*expect)
		if err != nil {
			return err
		}
		opt.Expect = ids
	}
	rep, err := diag.Run(ctx, db, opt)
	if err != nil {
		return err
	}
	fmt.Printf("検索で当たった件数: %d\n", rep.Hits)
	if rep.Expected > 0 {
		fmt.Printf("基準の件数: %d\n", rep.Expected)
	}
	fmt.Printf("調べた件数: %d / 取りこぼし候補: %d\n\n", rep.Scanned, len(rep.Misses))
	for cat, n := range rep.ByCat {
		fmt.Printf("  %5d  %s\n", n, cat)
	}
	fmt.Println()
	for i, m := range rep.Misses {
		if i >= *max {
			fmt.Printf("…ほか %d件\n", len(rep.Misses)-*max)
			break
		}
		fmt.Printf("[%s]\n  id=%d %s %s\n  件名: %s\n  %s\n", m.Category, m.Ref.ID, m.Ref.FolderName, m.Ref.MessageID,
			m.Ref.Subject, m.Snippet)
	}
	return nil
}

func readMessageIDs(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		s := strings.TrimSpace(sc.Text())
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		// doveadm fetch の出力（"hdr.message-id: <...>"）にも対応
		if i := strings.IndexByte(s, '<'); i >= 0 {
			if j := strings.IndexByte(s[i:], '>'); j > 0 {
				s = s[i : i+j+1]
			}
		}
		out = append(out, s)
	}
	return out, sc.Err()
}

func cmdStats(ctx context.Context, cfg config.Config) error {
	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	st, err := db.Stats(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("folders=%d messages=%d\n", st.Folders, st.Messages)
	if fi, err := os.Stat(cfg.DBPath); err == nil {
		fmt.Printf("db=%s (%.1f MiB)\n", cfg.DBPath, float64(fi.Size())/(1<<20))
	}
	return nil
}

func cmdDevCorpus(args []string) error {
	fs := flag.NewFlagSet("devcorpus", flag.ExitOnError)
	out := fs.String("out", "", "出力先ディレクトリ（Maildir のルートになる）")
	n := fs.Int("n", 1000, "メールの数")
	seed := fs.Int64("seed", 1, "乱数の種")
	scale := fs.Float64("scale", 1, "本文の長さの倍率")
	fs.Parse(args)
	if *out == "" {
		return errors.New("-out を指定してください")
	}
	counts, err := testcorpus.Generate(*out, testcorpus.Options{N: *n, Seed: *seed, BodyScale: *scale}, testcorpus.DefaultCases)
	if err != nil {
		return err
	}
	tsv := filepath.Join(*out, "expected.tsv")
	if err := testcorpus.WriteTSV(tsv, testcorpus.DefaultCases, counts); err != nil {
		return err
	}
	fmt.Printf("wrote %d messages to %s\nbaseline: %s\n", *n, *out, tsv)
	return nil
}

// lockFile は排他ロックを取る。ほかのプロセスが持っていれば解放を待つ。
func lockFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
