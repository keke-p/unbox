package ops

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/mail"
	"strings"
	"time"
)

// Folders は特別な用途のメールボックス（IMAP 名）。
type Folders struct {
	Sent  string // 送信済み
	Trash string // ゴミ箱（削除はここへの移動。ゴミ箱の中で削除すると完全に消す）
	Spam  string // 「迷惑メール」ボタンの移動先（既存の学習フロー：Learning.Spam）
	Ham   string // 「迷惑メールではない」ボタンの移動先（Learning.Clean）
}

// Service は操作の本体。IMAP / SMTP で操作し、該当フォルダを同期する。
type Service struct {
	IMAP       *IMAP
	SMTP       *SMTP
	Sync       *Syncer
	Folders    Folders
	Identities []*mail.Address // 送信に使ってよい差出人
	// LocalFolder は IMAP 名からローカルのフォルダのパスを引く（同期の対象を決めるため）
	LocalFolder func(imapName string) string
	// WaitTimeout は移動・削除のあと、同期を待つ上限
	WaitTimeout time.Duration
}

func (s *Service) sync(ctx context.Context, wait bool, folders ...string) {
	timeout := s.WaitTimeout
	if timeout == 0 {
		timeout = 20 * time.Second
	}
	if wait {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	} else {
		ctx = context.Background()
	}
	for _, f := range folders {
		if f == "" {
			continue
		}
		if err := s.Sync.Sync(ctx, f, wait); err != nil {
			log.Printf("sync after operation (%s): %v", f, err)
		}
	}
}

func (s *Service) local(imapName string) string {
	if s.LocalFolder != nil {
		if p := s.LocalFolder(imapName); p != "" {
			return p
		}
	}
	return imapName
}

// Flags はフラグを付け外しする。同期は待たない（既読の付け外しを軽くするため）。
func (s *Service) Flags(ctx context.Context, ref Ref, add, remove []string) error {
	if err := s.IMAP.SetFlags(ref, add, remove); err != nil {
		return err
	}
	s.sync(ctx, false, ref.Folder)
	return nil
}

// Move は別のフォルダ（ローカルのパス）に移し、両方のフォルダの同期を待つ。
func (s *Service) Move(ctx context.Context, ref Ref, destFolder string) error {
	if destFolder == "" || destFolder == ref.Folder {
		return errors.New("移動先が正しくありません")
	}
	if err := s.IMAP.Move(ref, s.IMAP.MailboxName(destFolder)); err != nil {
		return err
	}
	s.sync(ctx, true, ref.Folder, destFolder)
	return nil
}

// Delete はゴミ箱に移す。ゴミ箱の中のメールなら完全に消す。
func (s *Service) Delete(ctx context.Context, ref Ref) error {
	if s.Folders.Trash == "" {
		return errors.New("ゴミ箱（UNBOX_TRASH_FOLDER）が設定されていません")
	}
	trash := s.local(s.Folders.Trash)
	if ref.Folder == trash {
		if err := s.IMAP.Expunge(ref); err != nil {
			return err
		}
		s.sync(ctx, true, ref.Folder)
		return nil
	}
	if err := s.IMAP.Move(ref, s.Folders.Trash); err != nil {
		return err
	}
	s.sync(ctx, true, ref.Folder, trash)
	return nil
}

// Junk は「迷惑メール」/「迷惑メールではない」として、学習用のフォルダに移す。
func (s *Service) Junk(ctx context.Context, ref Ref, spam bool) error {
	dest := s.Folders.Ham
	if spam {
		dest = s.Folders.Spam
	}
	if dest == "" {
		return errors.New("学習用のフォルダ（UNBOX_SPAM_FOLDER / UNBOX_HAM_FOLDER）が設定されていません")
	}
	if err := s.IMAP.Move(ref, dest); err != nil {
		return err
	}
	s.sync(ctx, true, ref.Folder, s.local(dest))
	return nil
}

// SendRequest は送信の依頼。Raw は組み立て済みのメール（Bcc ヘッダは含めない）。
type SendRequest struct {
	From  string   `json:"from"` // 封筒の差出人（アドレスのみ）
	Rcpt  []string `json:"rcpt"` // 封筒の宛先（To / Cc / Bcc のアドレス）
	Raw   []byte   `json:"raw"`
	Reply *Ref     `json:"reply,omitempty"` // 返信元（\Answered を付ける）
}

// Send は送信し、送信済みに保存する。
func (s *Service) Send(ctx context.Context, req SendRequest) error {
	if !s.allowedFrom(req.From) {
		return fmt.Errorf("差出人 %q は UNBOX_IDENTITIES に登録されていません", req.From)
	}
	if len(req.Rcpt) == 0 {
		return errors.New("宛先がありません")
	}
	for _, r := range req.Rcpt {
		if _, err := mail.ParseAddress(r); err != nil || strings.ContainsAny(r, "\r\n<>") {
			return fmt.Errorf("宛先が正しくありません: %q", r)
		}
	}
	if err := s.SMTP.Send(req.From, req.Rcpt, req.Raw); err != nil {
		return err
	}
	// ここから先が失敗しても、送信はできている。エラーは返さずに記録だけする。
	if s.Folders.Sent != "" {
		if err := s.IMAP.Append(s.Folders.Sent, req.Raw, []string{"seen"}); err != nil {
			log.Printf("append to sent: %v", err)
		}
	}
	if req.Reply != nil {
		if err := s.IMAP.SetFlags(*req.Reply, []string{"answered"}, nil); err != nil {
			log.Printf("mark answered: %v", err)
		}
		s.sync(ctx, false, req.Reply.Folder)
	}
	s.sync(ctx, false, s.local(s.Folders.Sent))
	return nil
}

func (s *Service) allowedFrom(addr string) bool {
	for _, id := range s.Identities {
		if strings.EqualFold(id.Address, addr) {
			return true
		}
	}
	return false
}
