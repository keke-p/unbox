package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"unbox/internal/auth"
	"unbox/internal/config"
	"unbox/internal/judge"
	"unbox/internal/ops"
	"unbox/internal/state"
	"unbox/internal/web"
)

func cmdServe(ctx context.Context, cfg config.Config) error {
	base, err := parseBaseURL(cfg.BaseURL)
	if err != nil {
		return err
	}
	db, err := openDB(cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	st, err := state.Open(cfg.StateDB)
	if err != nil {
		return err
	}
	defer st.Close()

	// 既定は Lax。Strict だと通知のタップでログイン画面になる（SPEC 7章）
	sameSite := http.SameSiteLaxMode
	if cfg.SameSite == "strict" {
		sameSite = http.SameSiteStrictMode
	}
	a, err := auth.New(auth.Config{BaseURL: base, RPName: cfg.AppName, UserName: cfg.AppName,
		SessionTTL: cfg.SessionTTL, SameSite: sameSite}, st)
	if err != nil {
		return err
	}
	srv := &web.Server{Index: db, Auth: a, MailDir: cfg.MailDir, SearchExclude: cfg.SearchExclude, AppName: cfg.AppName,
		TrashFolder: cfg.TrashFolder, MarkReadOnOpen: cfg.MarkReadOnOpen}
	if cfg.OpsURL != "" {
		token, err := config.ReadSecret(cfg.OpsTokenFile)
		if err != nil {
			return fmt.Errorf("UNBOX_OPS_TOKEN_FILE: %w", err)
		}
		srv.Ops = ops.NewClient(cfg.OpsURL, token)
		if srv.Identities, err = parseIdentities(cfg.Identities); err != nil {
			return err
		}
	}
	if _, err := os.Stat(cfg.JudgeDB); err == nil {
		js, err := judge.OpenStore(cfg.JudgeDB)
		if err != nil {
			return err
		}
		defer js.Close()
		srv.Judge = js
	}
	h, err := srv.Handler()
	if err != nil {
		return err
	}
	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := st.Cleanup(ctx); err != nil {
					log.Printf("state cleanup: %v", err)
				}
			}
		}
	}()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}()
	log.Printf("listening on %s (%s)", cfg.Listen, base)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func parseBaseURL(s string) (*url.URL, error) {
	if s == "" {
		return nil, errors.New("UNBOX_BASE_URL を設定してください（例: https://mail.example.net、開発時は http://localhost:8080）")
	}
	u, err := url.Parse(strings.TrimRight(s, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("UNBOX_BASE_URL が正しくありません: %q（スキームとホストだけを指定。パスは付けない）", s)
	}
	return u, nil
}

func cmdPasskey(ctx context.Context, cfg config.Config, args []string) error {
	if len(args) == 0 {
		return errors.New("passkey enroll / list / remove のどれかを指定してください")
	}
	st, err := state.Open(cfg.StateDB)
	if err != nil {
		return err
	}
	defer st.Close()

	switch args[0] {
	case "enroll":
		fs := flag.NewFlagSet("passkey enroll", flag.ExitOnError)
		name := fs.String("name", "", "パスキーの名前（例: phone, pc, yubikey）")
		ttl := fs.Duration("ttl", 10*time.Minute, "URL の有効期間")
		fs.Parse(args[1:])
		base, err := parseBaseURL(cfg.BaseURL)
		if err != nil {
			return err
		}
		if *name == "" {
			*name = time.Now().Format("2006-01-02 15:04")
		}
		tok, err := st.CreateEnrollToken(ctx, *name, *ttl)
		if err != nil {
			return err
		}
		fmt.Printf("次の URL を、登録する端末のブラウザで %s 以内に開いてください（一度だけ使えます）:\n\n  %s/enroll#%s\n\n", ttl, base, tok)
		return nil
	case "list":
		pks, err := st.Passkeys(ctx)
		if err != nil {
			return err
		}
		if len(pks) == 0 {
			fmt.Println("登録済みのパスキーはありません。unbox passkey enroll で登録してください。")
			return nil
		}
		for _, p := range pks {
			used := "未使用"
			if !p.LastUsed.IsZero() {
				used = p.LastUsed.Format("2006-01-02 15:04")
			}
			fmt.Printf("%s  %-20s  登録 %s  最終使用 %s\n", hex.EncodeToString(p.ID), p.Name, p.Created.Format("2006-01-02 15:04"), used)
		}
		return nil
	case "remove":
		if len(args) != 2 {
			return errors.New("削除するパスキーの ID（passkey list の先頭の列）を指定してください")
		}
		id, err := hex.DecodeString(args[1])
		if err != nil {
			return fmt.Errorf("ID が正しくありません: %w", err)
		}
		ok, err := st.RemovePasskey(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("そのパスキーは見つかりません")
		}
		fmt.Println("削除しました（そのパスキーでログインしていたセッションも無効にしました）。")
		return nil
	}
	return fmt.Errorf("unknown passkey command %q", args[0])
}

func cmdLogoutAll(ctx context.Context, cfg config.Config) error {
	st, err := state.Open(cfg.StateDB)
	if err != nil {
		return err
	}
	defer st.Close()
	n, err := st.DeleteAllSessions(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("%d件のセッションを無効にしました。\n", n)
	return nil
}

// cmdHealthcheck は待ち受け中の Web UI の /healthz を確かめる（distroless には curl が無いため）。
func cmdHealthcheck(cfg config.Config) error {
	addr := cfg.Listen
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := &http.Client{Timeout: 3 * time.Second}
	res, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", res.Status)
	}
	return nil
}
