package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"unbox/internal/config"
	"unbox/internal/notify"
)

// cmdNotify は新着メールの通知と死活監視を動かす。持つ認証情報は ntfy の発行トークンだけ。
func cmdNotify(ctx context.Context, cfg config.Config, args []string) error {
	sub := "run"
	if len(args) > 0 {
		sub = args[0]
	}
	if cfg.NtfyURL == "" {
		return errors.New("UNBOX_NTFY_URL を設定してください（例: http://ntfy:80）")
	}
	if cfg.BaseURL == "" {
		return errors.New("UNBOX_BASE_URL を設定してください（通知のリンクに使う）")
	}
	token, err := config.ReadSecret(cfg.NtfyTokenFile)
	if err != nil {
		return fmt.Errorf("UNBOX_NTFY_TOKEN_FILE: %w", err)
	}
	nt := &notify.Ntfy{URL: cfg.NtfyURL, Token: token}
	if sub == "test" {
		if err := nt.Publish(ctx, notify.Message{Topic: cfg.NotifyTopic, Title: "Unbox", Message: "通知のテストです",
			Click: cfg.BaseURL, Tags: []string{"email"}}); err != nil {
			return err
		}
		fmt.Printf("%s に送りました\n", cfg.NotifyTopic)
		return nil
	}

	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	st, err := notify.OpenStore(cfg.NotifyDB)
	if err != nil {
		return err
	}
	defer st.Close()
	n := &notify.Notifier{Index: db, Store: st, Ntfy: nt, BaseURL: cfg.BaseURL, Topic: cfg.NotifyTopic,
		Folders: cfg.NotifyFolders, MaxAge: cfg.NotifyMaxAge, Minimal: cfg.NotifyMinimal,
		AlertTopic: cfg.AlertTopic, Stale: cfg.AlertStale}
	switch sub {
	case "once":
		sent, err := n.RunOnce(ctx)
		fmt.Printf("notified=%d\n", sent)
		if err != nil {
			return err
		}
		return n.CheckHealth(ctx)
	case "run":
		since, err := st.Since(ctx)
		if err != nil {
			return err
		}
		log.Printf("notify started: topic=%s folders=%v since=%s", cfg.NotifyTopic, cfg.NotifyFolders, time.Unix(since, 0).Format(time.RFC3339))
		return n.Loop(ctx, cfg.NotifyInterval)
	}
	return fmt.Errorf("unknown notify command %q（run / once / test）", sub)
}
