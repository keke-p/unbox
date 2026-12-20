// Package ops は IMAP / SMTP で VPS のメールを操作する「操作サービス」（SPEC 3章）。
//
// 認証情報（IMAP / SMTP のパスワード）を持つのはこのパッケージを動かすプロセスだけ。
// Web UI は HTTP API（server.go）で依頼するだけで、認証情報を持たない。
package ops

import (
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"unbox/internal/maildir"
)

// IMAPConfig は IMAP の接続先。
type IMAPConfig struct {
	Addr     string // host:port
	Security string // tls（既定）/ starttls / insecure（テスト用）
	User     string
	Password string
}

// Ref は操作するメールの指定。UID は索引（Maildir のファイル名）から、Message-ID は照合用。
type Ref struct {
	Folder    string `json:"folder"` // ローカルのフォルダのパス（索引の folders.path）
	UID       uint32 `json:"uid"`
	MessageID string `json:"message_id"`
}

// ErrNotFound は VPS 側で対象のメールが見つからないことを示す。
var ErrNotFound = errors.New("VPS 側でメールが見つかりません（同期を待ってからやり直してください）")

// IMAP は IMAP の操作。操作は1本ずつ行う（Dovecot の同時接続の上限に当たらないように）。
type IMAP struct {
	cfg   IMAPConfig
	mu    sync.Mutex
	delim rune
}

// NewIMAP は IMAP の操作を作る。
func NewIMAP(cfg IMAPConfig) *IMAP { return &IMAP{cfg: cfg} }

func (m *IMAP) dial() (*imapclient.Client, error) {
	opts := &imapclient.Options{TLSConfig: &tls.Config{ServerName: hostOf(m.cfg.Addr)}}
	var c *imapclient.Client
	var err error
	switch m.cfg.Security {
	case "starttls":
		c, err = imapclient.DialStartTLS(m.cfg.Addr, opts)
	case "insecure":
		c, err = imapclient.DialInsecure(m.cfg.Addr, opts)
	default:
		c, err = imapclient.DialTLS(m.cfg.Addr, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("imap dial: %w", err)
	}
	if err := c.Login(m.cfg.User, m.cfg.Password).Wait(); err != nil {
		c.Close()
		return nil, fmt.Errorf("imap login: %w", err)
	}
	if m.delim == 0 {
		lists, err := c.List("", "", nil).Collect()
		if err == nil && len(lists) > 0 && lists[0].Delim != 0 {
			m.delim = lists[0].Delim
		} else {
			m.delim = '.'
		}
	}
	return c, nil
}

func hostOf(addr string) string {
	if i := strings.LastIndexByte(addr, ':'); i > 0 {
		return strings.Trim(addr[:i], "[]")
	}
	return addr
}

// with は接続して f を実行し、切断する。
func (m *IMAP) with(f func(c *imapclient.Client) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, err := m.dial()
	if err != nil {
		return err
	}
	defer func() {
		c.Logout().Wait()
		c.Close()
	}()
	return f(c)
}

// MailboxName はローカルのフォルダのパスを IMAP のメールボックス名（UTF-8）にする。
// ディスク上の修正UTF-7 はデコードする（go-imap がエンコードし直す）。区切りは VPS の区切り文字にする。
func (m *IMAP) MailboxName(path string) string {
	if path == "INBOX" {
		return "INBOX"
	}
	d := m.delim
	if d == 0 {
		d = '.'
	}
	return strings.ReplaceAll(maildir.DecodeMUTF7Path(path), "/", string(d))
}

// resolve は対象のメールの UID を確かめる。
//
// UID だけを信じると、UIDVALIDITY が変わったときなどに別のメールを操作してしまう。
// そこで Message-ID があれば「UID かつ Message-ID」で検索して一致を確かめ、
// 一致しなければ Message-ID だけで探し直す（1通に定まらなければ操作しない）。
func resolve(c *imapclient.Client, ref Ref) (imap.UID, error) {
	search := func(crit *imap.SearchCriteria) ([]imap.UID, error) {
		d, err := c.UIDSearch(crit, nil).Wait()
		if err != nil {
			return nil, err
		}
		return d.AllUIDs(), nil
	}
	mid := strings.TrimSpace(ref.MessageID)
	if ref.UID != 0 {
		crit := &imap.SearchCriteria{UID: []imap.UIDSet{imap.UIDSetNum(imap.UID(ref.UID))}}
		if mid != "" {
			crit.Header = []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: mid}}
		}
		uids, err := search(crit)
		if err != nil {
			return 0, err
		}
		if len(uids) == 1 {
			return uids[0], nil
		}
	}
	if mid == "" {
		return 0, ErrNotFound
	}
	uids, err := search(&imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Message-ID", Value: mid}}})
	if err != nil {
		return 0, err
	}
	if len(uids) != 1 {
		return 0, ErrNotFound
	}
	return uids[0], nil
}

func (m *IMAP) selectRef(c *imapclient.Client, ref Ref) (imap.UID, error) {
	if _, err := c.Select(m.MailboxName(ref.Folder), nil).Wait(); err != nil {
		return 0, fmt.Errorf("select %s: %w", ref.Folder, err)
	}
	return resolve(c, ref)
}

// IMAP のフラグ名（画面・API ではこの短い名前を使う）
var flagNames = map[string]imap.Flag{
	"seen":     imap.FlagSeen,
	"flagged":  imap.FlagFlagged,
	"answered": imap.FlagAnswered,
}

// SetFlags はフラグを付け外しする。
func (m *IMAP) SetFlags(ref Ref, add, remove []string) error {
	conv := func(names []string) ([]imap.Flag, error) {
		var out []imap.Flag
		for _, n := range names {
			f, ok := flagNames[n]
			if !ok {
				return nil, fmt.Errorf("unknown flag %q", n)
			}
			out = append(out, f)
		}
		return out, nil
	}
	addF, err := conv(add)
	if err != nil {
		return err
	}
	delF, err := conv(remove)
	if err != nil {
		return err
	}
	return m.with(func(c *imapclient.Client) error {
		uid, err := m.selectRef(c, ref)
		if err != nil {
			return err
		}
		set := imap.UIDSetNum(uid)
		if len(addF) > 0 {
			if err := c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: addF}, nil).Close(); err != nil {
				return fmt.Errorf("store: %w", err)
			}
		}
		if len(delF) > 0 {
			if err := c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsDel, Silent: true, Flags: delF}, nil).Close(); err != nil {
				return fmt.Errorf("store: %w", err)
			}
		}
		return nil
	})
}

// Move はメールを別のメールボックス（IMAP 名）に移す。
func (m *IMAP) Move(ref Ref, dest string) error {
	return m.with(func(c *imapclient.Client) error {
		uid, err := m.selectRef(c, ref)
		if err != nil {
			return err
		}
		if _, err := c.Move(imap.UIDSetNum(uid), dest).Wait(); err != nil {
			return fmt.Errorf("move to %s: %w", dest, err)
		}
		return nil
	})
}

// Expunge はメールを完全に消す（ゴミ箱の中のメールを消すときだけ使う）。
func (m *IMAP) Expunge(ref Ref) error {
	return m.with(func(c *imapclient.Client) error {
		uid, err := m.selectRef(c, ref)
		if err != nil {
			return err
		}
		set := imap.UIDSetNum(uid)
		if err := c.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
			return fmt.Errorf("store deleted: %w", err)
		}
		if err := c.UIDExpunge(set).Close(); err != nil {
			return fmt.Errorf("expunge: %w", err)
		}
		return nil
	})
}

// Append はメールをメールボックス（IMAP 名）に保存する（送信済みへの保存）。
func (m *IMAP) Append(mailbox string, raw []byte, flags []string) error {
	var fl []imap.Flag
	for _, n := range flags {
		if f, ok := flagNames[n]; ok {
			fl = append(fl, f)
		}
	}
	return m.with(func(c *imapclient.Client) error {
		cmd := c.Append(mailbox, int64(len(raw)), &imap.AppendOptions{Flags: fl, Time: time.Now()})
		if _, err := cmd.Write(raw); err != nil {
			return fmt.Errorf("append: %w", err)
		}
		if err := cmd.Close(); err != nil {
			return fmt.Errorf("append: %w", err)
		}
		if _, err := cmd.Wait(); err != nil {
			return fmt.Errorf("append %s: %w", mailbox, err)
		}
		return nil
	})
}
