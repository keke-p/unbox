package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Client は Web UI から操作サービスを呼ぶ。
type Client struct {
	URL   string // 例: http://ops:8081
	Token string
	HTTP  *http.Client
}

// NewClient はクライアントを作る。
func NewClient(url, token string) *Client {
	return &Client{URL: strings.TrimRight(url, "/"), Token: token, HTTP: &http.Client{Timeout: 3 * time.Minute}}
}

func (c *Client) post(ctx context.Context, path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.URL+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("操作サービスに接続できません: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK {
		return nil
	}
	var e struct {
		Error string `json:"error"`
	}
	json.NewDecoder(res.Body).Decode(&e)
	if e.Error == "" {
		e.Error = res.Status
	}
	if res.StatusCode == http.StatusConflict {
		return fmt.Errorf("%w", ErrNotFound)
	}
	return errors.New(e.Error)
}

// Flags はフラグを付け外しする。
func (c *Client) Flags(ctx context.Context, ref Ref, add, remove []string) error {
	return c.post(ctx, "/v1/flags", map[string]any{"ref": ref, "add": add, "remove": remove})
}

// Move は移動する。to はローカルのフォルダのパス。
func (c *Client) Move(ctx context.Context, ref Ref, to string) error {
	return c.post(ctx, "/v1/move", map[string]any{"ref": ref, "to": to})
}

// Delete は削除する（ゴミ箱へ。ゴミ箱の中なら完全に消す）。
func (c *Client) Delete(ctx context.Context, ref Ref) error {
	return c.post(ctx, "/v1/delete", map[string]any{"ref": ref})
}

// Junk は迷惑メール / 迷惑メールではない として学習用フォルダに移す。
func (c *Client) Junk(ctx context.Context, ref Ref, spam bool) error {
	return c.post(ctx, "/v1/junk", map[string]any{"ref": ref, "spam": spam})
}

// Send は送信する。
func (c *Client) Send(ctx context.Context, req SendRequest) error {
	return c.post(ctx, "/v1/send", req)
}
