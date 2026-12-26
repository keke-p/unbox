package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"unbox/internal/compose"
	"unbox/internal/config"
	"unbox/internal/index"
	"unbox/internal/mailview"
	"unbox/internal/ops"
)

const (
	maxUpload = 25 << 20 // 添付ファイルの合計の上限
)

var notices = map[string]string{
	"moved":   "移動しました。",
	"deleted": "削除しました。",
	"spam":    "迷惑メールとして学習用のフォルダに移しました。",
	"ham":     "迷惑メールではないとして学習用のフォルダに移しました。",
	"sent":    "送信しました。",
	"flags":   "変更しました。",
}

func noticeText(key string) string { return notices[key] }

func refOf(h *index.Hit) ops.Ref {
	return ops.Ref{Folder: h.FolderPath, UID: h.UID, MessageID: h.MessageID}
}

func (s *Server) isTrash(path, name string) bool {
	return s.TrashFolder != "" && config.MatchFolder([]string{s.TrashFolder}, path, name)
}

// action はメールの操作（既読・フラグ・移動・削除・迷惑メール判定）を操作サービスに依頼する。
func (s *Server) action(w http.ResponseWriter, r *http.Request) {
	if s.Ops == nil {
		http.Error(w, "操作サービスが設定されていません", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if !s.Auth.CheckCSRF(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h, err := s.Index.Message(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	folders, err := s.Index.Folders(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	back := fmt.Sprintf("/folder/%d", folderIDByPath(folders, h.FolderPath))
	// 検索結果から開いたメールは、操作のあとも検索の文脈（スワイプの順）を保つ
	self := fmt.Sprintf("/m/%d", id)
	if q := r.PostFormValue("q"); q != "" {
		self += "?q=" + url.QueryEscape(q)
	}
	ref := refOf(h)
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	var opErr error
	notice := ""
	switch r.PostFormValue("action") {
	case "read":
		opErr, notice, back = s.Ops.Flags(ctx, ref, []string{"seen"}, nil), "flags", self
	case "unread":
		opErr, notice = s.Ops.Flags(ctx, ref, nil, []string{"seen"}), "flags"
	case "flag":
		opErr, notice, back = s.Ops.Flags(ctx, ref, []string{"flagged"}, nil), "flags", self
	case "unflag":
		opErr, notice, back = s.Ops.Flags(ctx, ref, nil, []string{"flagged"}), "flags", self
	case "move":
		to := r.PostFormValue("to")
		known := false
		for _, f := range folders {
			if f.Path == to {
				known = true
			}
		}
		if !known {
			opErr = errors.New("移動先のフォルダが見つかりません")
			break
		}
		opErr, notice = s.Ops.Move(ctx, ref, to), "moved"
	case "delete":
		opErr, notice = s.Ops.Delete(ctx, ref), "deleted"
	case "spam":
		opErr, notice = s.Ops.Junk(ctx, ref, true), "spam"
	case "ham":
		opErr, notice = s.Ops.Junk(ctx, ref, false), "ham"
	default:
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}
	if a := r.PostFormValue("action"); opErr == nil && (a == "read" || a == "unread") {
		// 同期を待たずに画面に出す
		if err := s.Index.SetSeen(ctx, id, a == "read"); err != nil {
			log.Printf("%s in index: %v", a, err)
		}
	}
	if opErr != nil {
		log.Printf("action %s on %d: %v", r.PostFormValue("action"), id, opErr)
		http.Redirect(w, r, addParam(self, "err", errorCode(opErr)), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, addParam(back, "notice", notice), http.StatusSeeOther)
}

func addParam(u, key, value string) string {
	sep := "?"
	if strings.Contains(u, "?") {
		sep = "&"
	}
	return u + sep + key + "=" + value
}

// エラーは URL にコードだけを載せる（任意の文章を差し込んだリンクを作られないように）。詳細はログに出す。
var errorTexts = map[string]string{
	"notfound": ops.ErrNotFound.Error(),
	"gone":     "通知のメールが見つかりません（移動・削除されたか、まだ同期されていません）。",
	"failed":   "操作できませんでした。時間をおいてやり直してください（詳細はサーバーのログにあります）。",
}

func errorCode(err error) string {
	if errors.Is(err, ops.ErrNotFound) {
		return "notfound"
	}
	return "failed"
}

func errorText(code string) string { return errorTexts[code] }

// ---- 作成と送信

type composeForm struct {
	Mode       string // new / reply / replyall / forward
	ReplyID    int64
	ForwardID  int64
	FromIndex  int
	Identities []string
	To, Cc     string
	Bcc        string
	Subject    string
	Body       string
	FwdAtts    []mailview.Attachment
}

func addrString(list []*mail.Address) string {
	parts := make([]string, len(list))
	for i, a := range list {
		if a.Name == "" {
			parts[i] = a.Address
		} else {
			parts[i] = a.Name + " <" + a.Address + ">"
		}
	}
	return strings.Join(parts, ", ")
}

func (s *Server) identityStrings() []string {
	out := make([]string, len(s.Identities))
	for i, id := range s.Identities {
		out[i] = addrString([]*mail.Address{id})
	}
	return out
}

func (s *Server) identityIndex(a *mail.Address) int {
	for i, id := range s.Identities {
		if a != nil && strings.EqualFold(id.Address, a.Address) {
			return i
		}
	}
	return 0
}

func (s *Server) loadView(ctx context.Context, id int64) (*index.Hit, *mailview.View, error) {
	h, err := s.Index.Message(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	raw, err := readMaildirFile(s.MailDir, h.FolderPath, h.Path)
	if err != nil {
		return nil, nil, err
	}
	return h, mailview.Build(raw), nil
}

func (s *Server) composePage(w http.ResponseWriter, r *http.Request) {
	if s.Ops == nil || len(s.Identities) == 0 {
		http.Error(w, "送信の設定（操作サービス・UNBOX_IDENTITIES）がありません", http.StatusServiceUnavailable)
		return
	}
	d, err := s.base(r, "作成")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f := &composeForm{Mode: "new", Identities: s.identityStrings()}
	q := r.URL.Query()
	var draft *compose.Draft
	switch {
	case q.Get("reply") != "":
		id, _ := strconv.ParseInt(q.Get("reply"), 10, 64)
		_, v, err := s.loadView(r.Context(), id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		all := q.Get("all") == "1"
		draft = compose.Reply(v, all, s.Identities)
		f.Mode, f.ReplyID = "reply", id
		if all {
			f.Mode = "replyall"
		}
		d.Title = "返信"
	case q.Get("forward") != "":
		id, _ := strconv.ParseInt(q.Get("forward"), 10, 64)
		_, v, err := s.loadView(r.Context(), id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		draft = compose.Forward(v, s.Identities)
		f.Mode, f.ForwardID, f.FwdAtts = "forward", id, v.Attachments
		d.Title = "転送"
	}
	if draft != nil {
		f.FromIndex = s.identityIndex(draft.From)
		f.To, f.Cc, f.Subject, f.Body = addrString(draft.To), addrString(draft.Cc), draft.Subject, draft.Body
	}
	d.Compose = f
	s.render(w, "compose", d)
}

// send はフォームからメールを組み立て、操作サービスに送信を依頼する。
func (s *Server) send(w http.ResponseWriter, r *http.Request) {
	if s.Ops == nil || len(s.Identities) == 0 {
		http.Error(w, "送信の設定がありません", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		http.Error(w, "フォームが大きすぎるか、正しくありません", http.StatusRequestEntityTooLarge)
		return
	}
	if !s.Auth.CheckCSRF(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	d, err := s.base(r, "作成")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f := &composeForm{
		Mode: r.PostFormValue("mode"), Identities: s.identityStrings(),
		To: r.PostFormValue("to"), Cc: r.PostFormValue("cc"), Bcc: r.PostFormValue("bcc"),
		Subject: r.PostFormValue("subject"), Body: r.PostFormValue("body"),
	}
	f.FromIndex, _ = strconv.Atoi(r.PostFormValue("from"))
	f.ReplyID, _ = strconv.ParseInt(r.PostFormValue("reply_id"), 10, 64)
	f.ForwardID, _ = strconv.ParseInt(r.PostFormValue("forward_id"), 10, 64)
	d.Compose = f
	fail := func(msg string) {
		d.Error = msg
		if f.ForwardID != 0 {
			if _, v, err := s.loadView(r.Context(), f.ForwardID); err == nil {
				f.FwdAtts = v.Attachments
			}
		}
		w.WriteHeader(http.StatusBadRequest)
		s.render(w, "compose", d)
	}
	if f.FromIndex < 0 || f.FromIndex >= len(s.Identities) {
		fail("差出人が正しくありません")
		return
	}
	draft := &compose.Draft{From: s.Identities[f.FromIndex], Subject: f.Subject, Body: f.Body}
	for _, x := range []struct {
		dst *[]*mail.Address
		src string
	}{{&draft.To, f.To}, {&draft.Cc, f.Cc}, {&draft.Bcc, f.Bcc}} {
		list, err := compose.ParseAddresses(x.src)
		if err != nil {
			fail(err.Error())
			return
		}
		*x.dst = list
	}
	if len(draft.Recipients()) == 0 {
		fail("宛先を入力してください")
		return
	}

	var replyRef *ops.Ref
	if f.ReplyID != 0 {
		h, v, err := s.loadView(r.Context(), f.ReplyID)
		if err != nil {
			fail("返信元のメールが見つかりません")
			return
		}
		rd := compose.Reply(v, false, s.Identities)
		draft.InReplyTo, draft.References = rd.InReplyTo, rd.References
		ref := refOf(h)
		replyRef = &ref
	}
	total := 0
	if f.ForwardID != 0 {
		_, v, err := s.loadView(r.Context(), f.ForwardID)
		if err != nil {
			fail("転送元のメールが見つかりません")
			return
		}
		for _, sel := range r.PostForm["fwd_att"] {
			n, _ := strconv.Atoi(sel)
			if p := v.Part(n); p != nil {
				name := p.Filename
				for _, a := range v.Attachments {
					if a.Index == n {
						name = a.Name
					}
				}
				draft.Attachments = append(draft.Attachments, compose.Attachment{Name: name, Type: p.ContentType, Data: p.Data})
				total += len(p.Data)
			}
		}
	}
	if r.MultipartForm != nil {
		for _, fh := range r.MultipartForm.File["files"] {
			file, err := fh.Open()
			if err != nil {
				fail("添付ファイルを読めませんでした")
				return
			}
			data, err := io.ReadAll(io.LimitReader(file, maxUpload+1))
			file.Close()
			if err != nil {
				fail("添付ファイルを読めませんでした")
				return
			}
			total += len(data)
			ct := fh.Header.Get("Content-Type")
			draft.Attachments = append(draft.Attachments, compose.Attachment{Name: fh.Filename, Type: ct, Data: data})
		}
	}
	if total > maxUpload {
		fail(fmt.Sprintf("添付ファイルの合計が大きすぎます（上限 %d MB）", maxUpload>>20))
		return
	}

	raw, err := draft.Build()
	if err != nil {
		fail(err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if err := s.Ops.Send(ctx, ops.SendRequest{From: draft.From.Address, Rcpt: draft.Recipients(), Raw: raw, Reply: replyRef}); err != nil {
		log.Printf("send: %v", err)
		fail("送信できませんでした: " + err.Error())
		return
	}
	target := "/?notice=sent"
	if f.ReplyID != 0 {
		target = fmt.Sprintf("/m/%d?notice=sent", f.ReplyID)
	} else if f.ForwardID != 0 {
		target = fmt.Sprintf("/m/%d?notice=sent", f.ForwardID)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// open は通知のリンク先。ID のメールの Message-ID が一致すればそれを、
// 一致しなければ（再索引で ID が変わった・移動した）Message-ID で探して開く。
func (s *Server) open(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mid := q.Get("mid")
	if id, err := strconv.ParseInt(q.Get("id"), 10, 64); err == nil {
		if h, err := s.Index.Message(r.Context(), id); err == nil && (mid == "" || h.MessageID == mid) {
			http.Redirect(w, r, fmt.Sprintf("/m/%d", id), http.StatusSeeOther)
			return
		}
	}
	if mid != "" {
		if ids, err := s.Index.MessageIDsByMessageID(r.Context(), mid); err == nil && len(ids) > 0 {
			http.Redirect(w, r, fmt.Sprintf("/m/%d", ids[0]), http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, r, "/?err=gone", http.StatusSeeOther)
}
