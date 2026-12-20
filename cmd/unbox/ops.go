package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"time"

	"unbox/internal/config"
	"unbox/internal/index"
	"unbox/internal/judge"
	"unbox/internal/ops"
)

func parseIdentities(s string) ([]*mail.Address, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	list, err := mail.ParseAddressList(s)
	if err != nil {
		return nil, fmt.Errorf("UNBOX_IDENTITIES が正しくありません: %w", err)
	}
	return list, nil
}

// cmdOps は操作サービスを起動する。IMAP / SMTP の認証情報を読むのはこのコマンドだけ。
func cmdOps(ctx context.Context, cfg config.Config) error {
	token, err := config.ReadSecret(cfg.OpsTokenFile)
	if err != nil {
		return fmt.Errorf("UNBOX_OPS_TOKEN_FILE: %w", err)
	}
	if len(token) < 32 {
		return errors.New("操作サービスの共有トークン（UNBOX_OPS_TOKEN_FILE）は32文字以上にしてください")
	}
	if cfg.IMAPAddr == "" || cfg.IMAPUser == "" || cfg.SMTPAddr == "" {
		return errors.New("UNBOX_IMAP_ADDR / UNBOX_IMAP_USER / UNBOX_SMTP_ADDR を設定してください")
	}
	imapPass, err := config.ReadSecret(cfg.IMAPPasswordFile)
	if err != nil {
		return fmt.Errorf("UNBOX_IMAP_PASSWORD_FILE: %w", err)
	}
	smtpPass, err := config.ReadSecret(cfg.SMTPPasswordFile)
	if err != nil {
		return fmt.Errorf("UNBOX_SMTP_PASSWORD_FILE: %w", err)
	}
	ids, err := parseIdentities(cfg.Identities)
	if err != nil {
		return err
	}
	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()

	ix := &index.Indexer{DB: db, Root: cfg.MailDir, Exclude: cfg.IndexExclude, SpamRules: cfg.SpamRules,
		Workers: cfg.Workers, MaxBodyChars: cfg.MaxBodyChars}
	svc := &ops.Service{
		IMAP: ops.NewIMAP(ops.IMAPConfig{Addr: cfg.IMAPAddr, Security: cfg.IMAPSecurity, User: cfg.IMAPUser, Password: imapPass}),
		SMTP: ops.NewSMTP(ops.SMTPConfig{Addr: cfg.SMTPAddr, Security: cfg.SMTPSecurity, User: cfg.SMTPUser, Password: smtpPass}),
		Sync: &ops.Syncer{
			Command: cfg.SyncCommand,
			Index: func(ctx context.Context, folder string) error {
				unlock, err := index.Lock(cfg.DBPath)
				if err != nil {
					return err
				}
				defer unlock()
				_, err = ix.Run(ctx, folder)
				return err
			},
		},
		Folders:    ops.Folders{Sent: cfg.SentFolder, Trash: cfg.TrashFolder, Spam: cfg.SpamFolder, Ham: cfg.HamFolder},
		Identities: ids,
		LocalFolder: func(name string) string {
			if f, ok := db.FolderByName(context.Background(), name); ok {
				return f.Path
			}
			return ""
		},
	}
	hs := &http.Server{Addr: cfg.OpsListen, Handler: ops.Handler(svc, token), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}()
	log.Printf("ops listening on %s (imap %s, smtp %s)", cfg.OpsListen, cfg.IMAPAddr, cfg.SMTPAddr)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// cmdJudge は迷惑メールの判定（シャドーモード）を動かす。
func cmdJudge(ctx context.Context, cfg config.Config, args []string) error {
	sub := "run"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("judge "+sub, flag.ExitOnError)
	fs.Parse(args)

	st, err := judge.OpenStore(cfg.JudgeDB)
	if err != nil {
		return err
	}
	defer st.Close()
	if sub == "report" {
		vs, err := st.All(ctx)
		if err != nil {
			return err
		}
		judge.MakeReport(vs, judge.DefaultThresholds).Print(os.Stdout, judge.DefaultThresholds)
		return nil
	}

	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	j := &judge.Judge{Index: db, Store: st, MailDir: cfg.MailDir, Command: cfg.JudgeCommand,
		Folders: cfg.JudgeFolders, TrustedHeader: cfg.TrustedHeader}
	since, err := st.Since(ctx)
	if err != nil {
		return err
	}
	switch sub {
	case "once":
		n, err := j.RunOnce(ctx)
		fmt.Printf("judged=%d\n", n)
		return err
	case "run":
		log.Printf("judge (shadow mode) started: folders=%v since=%s", cfg.JudgeFolders, time.Unix(since, 0).Format(time.RFC3339))
		return j.Loop(ctx, cfg.JudgeInterval)
	}
	return fmt.Errorf("unknown judge command %q（run / once / report）", sub)
}
