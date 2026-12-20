package ops

import (
	"bytes"
	"crypto/tls"
	"fmt"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
)

// SMTPConfig は SMTP submission の接続先。
type SMTPConfig struct {
	Addr     string // host:port（465 なら tls、587 なら starttls）
	Security string // tls（既定）/ starttls / insecure（テスト用）
	User     string
	Password string
}

// SMTP は送信。
type SMTP struct{ cfg SMTPConfig }

// NewSMTP は送信を作る。
func NewSMTP(cfg SMTPConfig) *SMTP { return &SMTP{cfg: cfg} }

// Send は raw を from から rcpt に送る。
func (s *SMTP) Send(from string, rcpt []string, raw []byte) error {
	tc := &tls.Config{ServerName: hostOf(s.cfg.Addr)}
	var c *smtp.Client
	var err error
	switch s.cfg.Security {
	case "starttls":
		c, err = smtp.DialStartTLS(s.cfg.Addr, tc)
	case "insecure":
		c, err = smtp.Dial(s.cfg.Addr)
	default:
		c, err = smtp.DialTLS(s.cfg.Addr, tc)
	}
	if err != nil {
		return fmt.Errorf("smtp dial: %w", err)
	}
	defer c.Close()
	if s.cfg.User != "" {
		if err := c.Auth(sasl.NewPlainClient("", s.cfg.User, s.cfg.Password)); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := c.SendMail(from, rcpt, bytes.NewReader(raw)); err != nil {
		return fmt.Errorf("smtp send: %w", err)
	}
	return c.Quit()
}
