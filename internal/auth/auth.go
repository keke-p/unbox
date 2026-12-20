// Package auth は Web メールのログイン（パスキーのみ）とセッションを扱う。
//
//   - パスキーの登録は、CLI（unbox passkey enroll）が発行するワンタイムの URL からだけ行える。
//     Web 側に「パスワードを忘れた」のような復旧の入口は作らない（SPEC 7章）。
//   - セッションは乱数の Cookie（__Host- 付き、Secure / HttpOnly / SameSite）。DB にはハッシュだけを置く。
//   - 状態を変える POST は、Origin の一致と CSRF トークンを確かめる。
//   - ログインの失敗が続いたら、しばらく受け付けない（利用者は1人なので全体で数える）。
package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"unbox/internal/state"
)

// Config は認証の設定。
type Config struct {
	BaseURL    *url.URL // 公開 URL（例: https://mail.example.net）。RP ID と Origin になる
	RPName     string   // パスキーに表示される名前
	UserName   string   // パスキーに表示される利用者名
	SessionTTL time.Duration
	SameSite   http.SameSite
}

// 失敗の回数制限
const (
	failWindow = 15 * time.Minute
	failLimit  = 10
	flowTTL    = 5 * time.Minute
	maxFlows   = 64 // 同時に進行できる登録・ログインの手続きの数（メモリを食い潰されないように）
	maxBody    = 64 << 10
)

// Auth は認証の状態を持つ。
type Auth struct {
	cfg        Config
	st         *state.Store
	wa         *webauthn.WebAuthn
	cookieName string
	secure     bool

	mu    sync.Mutex
	flows map[string]*flow
	fails []time.Time
}

type flow struct {
	kind    string // "register" / "login"
	data    webauthn.SessionData
	token   string // 登録用トークン
	name    string // 登録するパスキーの名前
	expires time.Time
}

// New は Auth を作る。
func New(cfg Config, st *state.Store) (*Auth, error) {
	if cfg.BaseURL == nil || cfg.BaseURL.Host == "" {
		return nil, errors.New("UNBOX_BASE_URL が必要です（例: https://mail.example.net）")
	}
	origin := cfg.BaseURL.Scheme + "://" + cfg.BaseURL.Host
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          cfg.BaseURL.Hostname(),
		RPDisplayName: cfg.RPName,
		RPOrigins:     []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		},
	})
	if err != nil {
		return nil, err
	}
	a := &Auth{cfg: cfg, st: st, wa: wa, flows: map[string]*flow{}}
	// __Host- は Secure が必須。https か localhost（ブラウザが安全な文脈として扱う）なら付ける。
	host := cfg.BaseURL.Hostname()
	if cfg.BaseURL.Scheme == "https" || host == "localhost" || host == "127.0.0.1" || host == "::1" {
		a.secure = true
		a.cookieName = "__Host-unbox_session"
	} else {
		log.Printf("warning: UNBOX_BASE_URL が https ではありません。Cookie に Secure を付けません（開発用）")
		a.cookieName = "unbox_session"
	}
	return a, nil
}

// Origin は公開 URL のオリジン。
func (a *Auth) Origin() string { return a.cfg.BaseURL.Scheme + "://" + a.cfg.BaseURL.Host }

// ---- 利用者（1人）

type user struct {
	id    []byte
	name  string
	creds []webauthn.Credential
}

func (u *user) WebAuthnID() []byte                         { return u.id }
func (u *user) WebAuthnName() string                       { return u.name }
func (u *user) WebAuthnDisplayName() string                { return u.name }
func (u *user) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (a *Auth) loadUser(ctx context.Context) (*user, []state.Passkey, error) {
	id, err := a.st.UserHandle(ctx)
	if err != nil {
		return nil, nil, err
	}
	pks, err := a.st.Passkeys(ctx)
	if err != nil {
		return nil, nil, err
	}
	u := &user{id: id, name: a.cfg.UserName}
	for _, p := range pks {
		u.creds = append(u.creds, p.Cred)
	}
	return u, pks, nil
}

// ---- 失敗の回数制限とフロー

func (a *Auth) blocked() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cut := time.Now().Add(-failWindow)
	i := 0
	for i < len(a.fails) && a.fails[i].Before(cut) {
		i++
	}
	a.fails = a.fails[i:]
	return len(a.fails) >= failLimit
}

func (a *Auth) fail(reason string) {
	a.mu.Lock()
	a.fails = append(a.fails, time.Now())
	a.mu.Unlock()
	log.Printf("auth failure: %s", reason)
}

// putFlow は手続きを覚える。進行中の手続きが多すぎれば空文字を返す。
func (a *Auth) putFlow(f *flow) string {
	id := state.RandomToken(16)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, v := range a.flows {
		if v.expires.Before(now) {
			delete(a.flows, k)
		}
	}
	if len(a.flows) >= maxFlows {
		return ""
	}
	f.expires = now.Add(flowTTL)
	a.flows[id] = f
	return id
}

func (a *Auth) takeFlow(id, kind string) *flow {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.flows[id]
	delete(a.flows, id)
	if f == nil || f.kind != kind || f.expires.Before(time.Now()) {
		return nil
	}
	return f
}

// ---- HTTP ハンドラ

// Register は /auth/ 以下のハンドラを登録する。
func (a *Auth) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /auth/register/begin", a.guard(a.registerBegin))
	mux.HandleFunc("POST /auth/register/finish", a.guard(a.registerFinish))
	mux.HandleFunc("POST /auth/login/begin", a.guard(a.loginBegin))
	mux.HandleFunc("POST /auth/login/finish", a.guard(a.loginFinish))
	mux.Handle("POST /logout", a.Require(http.HandlerFunc(a.logout)))
}

// guard は認証前の API に共通の検査（回数制限・Origin・本文の大きさ）をかける。
func (a *Auth) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.blocked() {
			jsonError(w, http.StatusTooManyRequests, "失敗が続いたため、しばらく受け付けません")
			return
		}
		if r.Header.Get("Origin") != a.Origin() {
			a.fail("origin mismatch")
			jsonError(w, http.StatusForbidden, "origin mismatch")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		h(w, r)
	}
}

func (a *Auth) registerBegin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, http.StatusBadRequest, "bad request")
		return
	}
	name, err := a.st.CheckEnrollToken(r.Context(), req.Token)
	if err != nil {
		a.fail("invalid enroll token")
		jsonError(w, http.StatusForbidden, "登録用の URL が無効か期限切れです。unbox passkey enroll で発行し直してください")
		return
	}
	u, _, err := a.loadUser(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	var exclude []protocol.CredentialDescriptor
	for _, c := range u.creds {
		exclude = append(exclude, c.Descriptor())
	}
	creation, data, err := a.wa.BeginRegistration(u,
		webauthn.WithExclusions(exclude),
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired))
	if err != nil {
		serverError(w, err)
		return
	}
	id := a.putFlow(&flow{kind: "register", data: *data, token: req.Token, name: name})
	if id == "" {
		jsonError(w, http.StatusTooManyRequests, "しばらくしてからやり直してください")
		return
	}
	writeJSON(w, map[string]any{"flow": id, "options": creation})
}

func (a *Auth) registerFinish(w http.ResponseWriter, r *http.Request) {
	f := a.takeFlow(r.URL.Query().Get("flow"), "register")
	if f == nil {
		a.fail("unknown register flow")
		jsonError(w, http.StatusBadRequest, "登録の手続きが期限切れです。やり直してください")
		return
	}
	u, _, err := a.loadUser(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	cred, err := a.wa.FinishRegistration(u, f.data, r)
	if err != nil {
		a.fail("register: " + err.Error())
		jsonError(w, http.StatusBadRequest, "パスキーを確認できませんでした")
		return
	}
	if err := a.st.ConsumeEnrollToken(r.Context(), f.token); err != nil {
		a.fail("enroll token reused")
		jsonError(w, http.StatusForbidden, "登録用の URL はすでに使われています")
		return
	}
	if err := a.st.AddPasskey(r.Context(), f.name, cred); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("passkey registered: %q", f.name)
	if err := a.startSession(w, r, cred.ID); err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (a *Auth) loginBegin(w http.ResponseWriter, r *http.Request) {
	u, _, err := a.loadUser(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	if len(u.creds) == 0 {
		jsonError(w, http.StatusConflict, "パスキーが登録されていません。サーバーで unbox passkey enroll を実行してください")
		return
	}
	assertion, data, err := a.wa.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		serverError(w, err)
		return
	}
	id := a.putFlow(&flow{kind: "login", data: *data})
	if id == "" {
		jsonError(w, http.StatusTooManyRequests, "しばらくしてからやり直してください")
		return
	}
	writeJSON(w, map[string]any{"flow": id, "options": assertion})
}

func (a *Auth) loginFinish(w http.ResponseWriter, r *http.Request) {
	f := a.takeFlow(r.URL.Query().Get("flow"), "login")
	if f == nil {
		a.fail("unknown login flow")
		jsonError(w, http.StatusBadRequest, "ログインの手続きが期限切れです。やり直してください")
		return
	}
	u, _, err := a.loadUser(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	cred, err := a.wa.FinishLogin(u, f.data, r)
	if err != nil {
		a.fail("login: " + err.Error())
		jsonError(w, http.StatusUnauthorized, "パスキーを確認できませんでした")
		return
	}
	if cred.Authenticator.CloneWarning {
		// 署名カウンタが巻き戻った：複製された認証器の疑い
		a.fail("clone warning")
		jsonError(w, http.StatusUnauthorized, "パスキーの署名カウンタが不正です")
		return
	}
	if err := a.st.UpdatePasskey(r.Context(), cred); err != nil {
		serverError(w, err)
		return
	}
	if err := a.startSession(w, r, cred.ID); err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (a *Auth) startSession(w http.ResponseWriter, r *http.Request, credID []byte) error {
	tok, sess, err := a.st.CreateSession(r.Context(), credID, a.cfg.SessionTTL)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     a.cookieName,
		Value:    tok,
		Path:     "/",
		Expires:  sess.Expires,
		Secure:   a.secure,
		HttpOnly: true,
		SameSite: a.cfg.SameSite,
	})
	return nil
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	if !a.CheckCSRF(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(a.cookieName); err == nil {
		a.st.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: a.cookieName, Value: "", Path: "/", MaxAge: -1,
		Secure: a.secure, HttpOnly: true, SameSite: a.cfg.SameSite})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ---- セッションの確認

type ctxKey struct{}

// Require はログインしていなければ、画面なら /login へ、API なら 401 を返す。
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sess *state.Session
		if c, err := r.Cookie(a.cookieName); err == nil {
			s, err := a.st.LookupSession(r.Context(), c.Value)
			if err != nil {
				serverError(w, err)
				return
			}
			sess = s
		}
		if sess == nil {
			if r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html") {
				http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)))
	})
}

// CSRFToken はログイン中のセッションの CSRF トークンを返す。
func CSRFToken(ctx context.Context) string {
	if s, ok := ctx.Value(ctxKey{}).(*state.Session); ok {
		return s.CSRF
	}
	return ""
}

// CheckCSRF は状態を変えるリクエストを確かめる：Origin（あれば）が一致し、
// フォームの csrf か X-CSRF-Token ヘッダがセッションのトークンと一致すること。
func (a *Auth) CheckCSRF(r *http.Request) bool {
	if o := r.Header.Get("Origin"); o != "" && o != a.Origin() {
		return false
	}
	want := CSRFToken(r.Context())
	if want == "" {
		return false
	}
	got := r.Header.Get("X-CSRF-Token")
	if got == "" {
		got = r.PostFormValue("csrf")
	}
	return got == want
}

// SafeNext はログイン後の戻り先を、同じサイト内の相対パスに限る。
func SafeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	return next
}

// ---- 応答

func writeJSON(w http.ResponseWriter, v any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	io.Copy(w, &buf)
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func serverError(w http.ResponseWriter, err error) {
	log.Printf("auth error: %v", err)
	jsonError(w, http.StatusInternalServerError, "internal error")
}
