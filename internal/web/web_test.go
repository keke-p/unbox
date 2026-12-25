package web

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"

	"unbox/internal/auth"
	"unbox/internal/index"
	"unbox/internal/normalize"
	"unbox/internal/state"
)

const origin = "http://localhost"

// ---- ソフトウェアの認証器（テスト用）

type authenticator struct {
	key    *ecdsa.PrivateKey
	credID []byte
	userID []byte
	count  uint32
}

func newAuthenticator(t *testing.T) *authenticator {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	rand.Read(id)
	return &authenticator{key: k, credID: id}
}

var b64u = base64.RawURLEncoding

func clientData(typ, challenge string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

func (a *authenticator) authData(rpID string, flags byte, attested []byte) []byte {
	h := sha256.Sum256([]byte(rpID))
	var b bytes.Buffer
	b.Write(h[:])
	b.WriteByte(flags)
	binary.Write(&b, binary.BigEndian, a.count)
	b.Write(attested)
	return b.Bytes()
}

func (a *authenticator) register(t *testing.T, options map[string]any) map[string]any {
	pk := options["publicKey"].(map[string]any)
	challenge := pk["challenge"].(string)
	rpID := pk["rp"].(map[string]any)["id"].(string)
	a.userID, _ = b64u.DecodeString(pk["user"].(map[string]any)["id"].(string))

	pub, err := a.key.PublicKey.Bytes() // 0x04 || X || Y
	if err != nil {
		t.Fatal(err)
	}
	x, y := pub[1:33], pub[33:65]
	coseKey, _ := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
	var att bytes.Buffer
	att.Write(make([]byte, 16)) // AAGUID
	binary.Write(&att, binary.BigEndian, uint16(len(a.credID)))
	att.Write(a.credID)
	att.Write(coseKey)
	ad := a.authData(rpID, 0x01|0x04|0x40, att.Bytes()) // UP | UV | AT
	obj, _ := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": ad})
	return map[string]any{
		"id": b64u.EncodeToString(a.credID), "rawId": b64u.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]any{
			"attestationObject": b64u.EncodeToString(obj),
			"clientDataJSON":    b64u.EncodeToString(clientData("webauthn.create", challenge)),
			"transports":        []string{"internal"},
		},
		"clientExtensionResults": map[string]any{},
	}
}

func (a *authenticator) login(t *testing.T, options map[string]any, tamper bool) map[string]any {
	pk := options["publicKey"].(map[string]any)
	challenge := pk["challenge"].(string)
	rpID := pk["rpId"].(string)
	a.count++
	ad := a.authData(rpID, 0x01|0x04, nil)
	cd := clientData("webauthn.get", challenge)
	cdh := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), cdh[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	if tamper {
		sig[len(sig)-1] ^= 0xff
	}
	return map[string]any{
		"id": b64u.EncodeToString(a.credID), "rawId": b64u.EncodeToString(a.credID), "type": "public-key",
		"response": map[string]any{
			"authenticatorData": b64u.EncodeToString(ad),
			"clientDataJSON":    b64u.EncodeToString(cd),
			"signature":         b64u.EncodeToString(sig),
			"userHandle":        b64u.EncodeToString(a.userID),
		},
		"clientExtensionResults": map[string]any{},
	}
}

// ---- テスト用のサーバー

type env struct {
	t       *testing.T
	h       http.Handler
	st      *state.Store
	cookies map[string]*http.Cookie
	root    string
	ids     map[string]int64 // 件名 → メール ID
}

const plainMail = "From: 山田 <yamada@example.com>\nTo: me@example.jp\nSubject: 請求書の件\nDate: Mon, 1 Dec 2025 10:00:00 +0900\nMessage-ID: <a@x>\n" +
	"Content-Type: multipart/mixed; boundary=zz\n\n--zz\nContent-Type: text/plain; charset=utf-8\n\n今月の請求書です。<script>alert(1)</script>\nhttps://example.com/pay\n" +
	"--zz\nContent-Type: application/pdf\nContent-Disposition: attachment; filename=\"請求書.pdf\"\nContent-Transfer-Encoding: base64\n\nJVBERi0xLjQK\n--zz--\n"

const htmlMail = "From: news@magazine.example\nSubject: お知らせ\nDate: Tue, 2 Dec 2025 10:00:00 +0900\nMessage-ID: <b@x>\n" +
	"Content-Type: text/html; charset=utf-8\n\n<p>メンテナンスのお知らせ</p><img src=\"https://tracker.example/p.gif\"><script>alert(1)</script>\n"

func setup(t *testing.T) *env {
	t.Helper()
	e, _ := setupWithServer(t)
	return e
}

func setupWithServer(t *testing.T) (*env, *Server) {
	t.Helper()
	root := t.TempDir()
	write := func(folder, name, body string) {
		for _, s := range []string{"cur", "new", "tmp"} {
			os.MkdirAll(filepath.Join(root, folder, s), 0o755)
		}
		os.WriteFile(filepath.Join(root, folder, "cur", name), []byte(body), 0o644)
	}
	write("INBOX", "100.a,U=1:2,", plainMail)
	write("INBOX", "200.b,U=2:2,S", htmlMail)

	dir := t.TempDir()
	db, err := index.Open(filepath.Join(dir, "i.db"), normalize.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ix := &index.Indexer{DB: db, Root: root, Workers: 1, MaxBodyChars: 1 << 20}
	if _, err := ix.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(filepath.Join(dir, "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	base, _ := url.Parse(origin)
	a, err := auth.New(auth.Config{BaseURL: base, RPName: "Unbox", UserName: "Unbox", SessionTTL: time.Hour, SameSite: http.SameSiteStrictMode}, st)
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{Index: db, Auth: a, MailDir: root, AppName: "Unbox"}
	h, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, h: h, st: st, cookies: map[string]*http.Cookie{}, root: root, ids: map[string]int64{}}
	res, _ := db.Search(context.Background(), &index.Query{}, index.SearchOptions{Limit: 10})
	for _, hit := range res.Hits {
		e.ids[hit.Subject] = hit.ID
	}
	return e, srv
}

func (e *env) do(method, path string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, origin+path, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range e.cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(e.cookies, c.Name)
		} else {
			e.cookies[c.Name] = c
		}
	}
	return rec
}

func (e *env) postJSON(path string, v any, hdr map[string]string) (*httptest.ResponseRecorder, map[string]any) {
	b, _ := json.Marshal(v)
	h := map[string]string{"Content-Type": "application/json", "Origin": origin}
	for k, v := range hdr {
		h[k] = v
	}
	rec := e.do("POST", path, b, h)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func (e *env) get(path string) *httptest.ResponseRecorder {
	return e.do("GET", path, nil, map[string]string{"Accept": "text/html"})
}

func (e *env) enroll(a *authenticator) {
	e.t.Helper()
	tok, err := e.st.CreateEnrollToken(context.Background(), "test", time.Minute)
	if err != nil {
		e.t.Fatal(err)
	}
	rec, begin := e.postJSON("/auth/register/begin", map[string]string{"token": tok}, nil)
	if rec.Code != 200 {
		e.t.Fatalf("register begin: %d %s", rec.Code, rec.Body)
	}
	resp := a.register(e.t, begin["options"].(map[string]any))
	rec, _ = e.postJSON("/auth/register/finish?flow="+begin["flow"].(string), resp, nil)
	if rec.Code != 200 {
		e.t.Fatalf("register finish: %d %s", rec.Code, rec.Body)
	}
	// 同じトークンは二度使えない
	if rec, _ := e.postJSON("/auth/register/begin", map[string]string{"token": tok}, nil); rec.Code != 403 {
		e.t.Errorf("token reuse: %d", rec.Code)
	}
}

func (e *env) login(a *authenticator, tamper bool) int {
	_, begin := e.postJSON("/auth/login/begin", nil, nil)
	resp := a.login(e.t, begin["options"].(map[string]any), tamper)
	rec, _ := e.postJSON("/auth/login/finish?flow="+begin["flow"].(string), resp, nil)
	return rec.Code
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// ---- テスト

func TestAuthFlowAndPages(t *testing.T) {
	e := setup(t)
	a := newAuthenticator(t)

	// 未ログイン
	if rec := e.get("/folder/1"); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login?next=") {
		t.Fatalf("unauth: %d %v", rec.Code, rec.Header())
	}
	if rec := e.do("GET", "/m/1/raw", nil, nil); rec.Code != 401 {
		t.Errorf("unauth api: %d", rec.Code)
	}
	if rec, _ := e.postJSON("/auth/login/begin", nil, nil); rec.Code != http.StatusConflict {
		t.Errorf("login without passkeys: %d", rec.Code)
	}
	if rec, _ := e.postJSON("/auth/register/begin", map[string]string{"token": "nope"}, nil); rec.Code != 403 {
		t.Errorf("bad token: %d", rec.Code)
	}

	// 登録するとログイン状態になる
	e.enroll(a)
	var sess *http.Cookie
	for _, c := range e.cookies {
		sess = c
	}
	if sess == nil || sess.Name != "__Host-unbox_session" || !sess.HttpOnly || !sess.Secure || sess.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie: %+v", sess)
	}

	// 一覧・検索・閲覧
	rec := e.get("/")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("home: %d", rec.Code)
	}
	rec = e.get(rec.Header().Get("Location"))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "請求書の件") || !strings.Contains(body, "お知らせ") {
		t.Fatalf("folder: %d %s", rec.Code, body)
	}
	if rec.Header().Get("Content-Security-Policy") != pageCSP {
		t.Error("page CSP missing")
	}
	// 未読（請求書の件）だけに印が付く
	if n := strings.Count(body, `class="dot"`); n != 1 || strings.Count(body, `class="unread"`) != 1 {
		t.Errorf("unread marks = %d", n)
	}
	rec = e.get("/search?q=" + url.QueryEscape("請求書"))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "請求書の件") || strings.Contains(rec.Body.String(), "メンテナンス") {
		t.Errorf("search: %d", rec.Code)
	}
	if rec := e.get("/search?q=" + url.QueryEscape("after:xx")); rec.Code != 200 || !strings.Contains(rec.Body.String(), "日付が読めません") {
		t.Errorf("search error: %d", rec.Code)
	}

	plain := e.ids["請求書の件"]
	html := e.ids["お知らせ"]
	rec = e.get("/m/" + itoa(plain))
	body = rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "今月の請求書です。&lt;script&gt;") || !strings.Contains(body, `<a href="https://example.com/pay"`) ||
		!strings.Contains(body, "請求書.pdf") {
		t.Errorf("message text: %d %s", rec.Code, body)
	}
	rec = e.get("/m/" + itoa(html))
	if !strings.Contains(rec.Body.String(), `sandbox="allow-popups allow-popups-to-escape-sandbox"`) || !strings.Contains(rec.Body.String(), "外部の画像 1 件") {
		t.Errorf("message html page: %s", rec.Body)
	}
	rec = e.get("/m/" + itoa(html) + "/html")
	if rec.Header().Get("Content-Security-Policy") != frameCSP || rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" ||
		strings.Contains(rec.Body.String(), "tracker.example") || strings.Contains(rec.Body.String(), "<script") ||
		!strings.Contains(rec.Body.String(), "メンテナンスのお知らせ") {
		t.Errorf("frame: %v %s", rec.Header(), rec.Body)
	}
	// 外部画像を今回だけ表示する
	if b := e.get("/m/" + itoa(html)).Body.String(); !strings.Contains(b, `href="?view=html&amp;images=1"`) {
		t.Errorf("images button missing: %s", b)
	}
	rec = e.get("/m/" + itoa(html) + "?view=html&images=1")
	if b := rec.Body.String(); !strings.Contains(b, `src="/m/`+itoa(html)+`/html?images=1"`) || !strings.Contains(b, "ブロックに戻す") {
		t.Errorf("images page: %s", b)
	}
	rec = e.get("/m/" + itoa(html) + "/html?images=1")
	if rec.Header().Get("Content-Security-Policy") != frameCSPImages || rec.Header().Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(rec.Body.String(), `src="https://tracker.example/p.gif"`) || strings.Contains(rec.Body.String(), "<script") {
		t.Errorf("frame with images: %v %s", rec.Header(), rec.Body)
	}

	// 添付
	m := regexp.MustCompile(`/m/\d+/att/(\d+)`).FindStringSubmatch(e.get("/m/" + itoa(plain)).Body.String())
	if m == nil {
		t.Fatal("attachment link not found")
	}
	rec = e.get(m[0])
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment;") || !strings.HasPrefix(rec.Body.String(), "%PDF") {
		t.Errorf("attachment: %d %v", rec.Code, rec.Header())
	}
	if rec := e.get("/m/" + itoa(plain) + "/att/0"); rec.Code != 404 { // 本文パートは添付ではない
		t.Errorf("non-attachment part: %d", rec.Code)
	}
	if rec := e.get("/m/99999"); rec.Code != 404 {
		t.Errorf("missing message: %d", rec.Code)
	}

	// フラグ変更でファイル名が変わっても読める
	os.Rename(filepath.Join(e.root, "INBOX", "cur", "100.a,U=1:2,"), filepath.Join(e.root, "INBOX", "cur", "100.a,U=1:2,S"))
	if rec := e.get("/m/" + itoa(plain)); rec.Code != 200 {
		t.Errorf("renamed file: %d", rec.Code)
	}

	// ログアウト：CSRF トークンなしは拒否
	csrf := csrfRe.FindStringSubmatch(e.get("/folder/1").Body.String())
	if csrf == nil {
		t.Fatal("csrf token not found")
	}
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": origin}
	if rec := e.do("POST", "/logout", []byte("csrf=wrong"), form); rec.Code != 403 {
		t.Errorf("logout without csrf: %d", rec.Code)
	}
	if rec := e.do("POST", "/logout", []byte("csrf="+csrf[1]), form); rec.Code != http.StatusSeeOther {
		t.Errorf("logout: %d", rec.Code)
	}
	if rec := e.get("/folder/1"); rec.Code != http.StatusSeeOther {
		t.Errorf("after logout: %d", rec.Code)
	}

	// ログイン
	if code := e.login(a, false); code != 200 {
		t.Fatalf("login: %d", code)
	}
	if rec := e.get("/folder/1"); rec.Code != 200 {
		t.Errorf("after login: %d", rec.Code)
	}
	pks, _ := e.st.Passkeys(context.Background())
	if len(pks) != 1 || pks[0].Cred.Authenticator.SignCount != 1 || pks[0].LastUsed.IsZero() {
		t.Errorf("passkey after login: %+v", pks)
	}
}

func TestLoginRejections(t *testing.T) {
	e := setup(t)
	a := newAuthenticator(t)
	e.enroll(a)
	e.cookies = map[string]*http.Cookie{}

	// 別のオリジンからは受け付けない
	if rec, _ := e.postJSON("/auth/login/begin", nil, map[string]string{"Origin": "https://evil.example"}); rec.Code != 403 {
		t.Errorf("cross origin: %d", rec.Code)
	}
	// 署名が不正
	if code := e.login(a, true); code != 401 {
		t.Errorf("tampered signature: %d", code)
	}
	// 未知のフロー
	if rec, _ := e.postJSON("/auth/login/finish?flow=nope", map[string]any{}, nil); rec.Code != 400 {
		t.Errorf("unknown flow: %d", rec.Code)
	}
	// 失敗が続くと受け付けない（正しい署名でも）
	for i := 0; i < 10; i++ {
		e.postJSON("/auth/login/finish?flow=nope", map[string]any{}, nil)
	}
	if rec, _ := e.postJSON("/auth/login/begin", nil, nil); rec.Code != http.StatusTooManyRequests {
		t.Errorf("rate limit: %d", rec.Code)
	}
	if len(e.cookies) != 0 {
		t.Error("no session should be issued")
	}
}

func TestPasskeyRemovalRevokesSessions(t *testing.T) {
	e := setup(t)
	a := newAuthenticator(t)
	e.enroll(a)
	if rec := e.get("/folder/1"); rec.Code != 200 {
		t.Fatalf("before: %d", rec.Code)
	}
	if ok, err := e.st.RemovePasskey(context.Background(), a.credID); !ok || err != nil {
		t.Fatalf("remove: %v %v", ok, err)
	}
	if rec := e.get("/folder/1"); rec.Code != http.StatusSeeOther {
		t.Errorf("after removal: %d", rec.Code)
	}
}

func TestReadMaildirFileStaysInsideRoot(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"../../etc/passwd", "/etc/passwd", "INBOX/../../x"} {
		if _, err := readMaildirFile(root, "INBOX", rel); err == nil {
			t.Errorf("%q should be rejected", rel)
		}
	}
	if _, err := readMaildirFile(root, "../..", "INBOX/cur/missing"); err == nil {
		t.Error("folder outside root should be rejected")
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{"/folder/1": "/folder/1", "//evil.example": "/", "https://evil.example": "/", "/\\evil": "/", "": "/"} {
		if got := auth.SafeNext(in); got != want {
			t.Errorf("SafeNext(%q) = %q", in, got)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestFlowLimit(t *testing.T) {
	e := setup(t)
	e.enroll(newAuthenticator(t))
	e.cookies = map[string]*http.Cookie{}
	last := 0
	for i := 0; i < 70; i++ {
		rec, _ := e.postJSON("/auth/login/begin", nil, nil)
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("flow limit: %d", last)
	}
}

func TestOpenFromNotification(t *testing.T) {
	e := setup(t)
	e.enroll(newAuthenticator(t))
	id := e.ids["請求書の件"]
	cases := []struct{ q, want string }{
		{"?id=" + itoa(id) + "&mid=%3Ca%40x%3E", "/m/" + itoa(id)},            // ID と Message-ID が一致
		{"?id=99999&mid=%3Ca%40x%3E", "/m/" + itoa(id)},                       // ID が変わった（再索引）→ Message-ID で探す
		{"?id=" + itoa(e.ids["お知らせ"]) + "&mid=%3Ca%40x%3E", "/m/" + itoa(id)}, // 別のメールの ID → Message-ID を優先
		{"?id=99999&mid=%3Cnone%40x%3E", "/?err=gone"},
	}
	for _, c := range cases {
		rec := e.get("/open" + c.q)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != c.want {
			t.Errorf("open%s: %d %s, want %s", c.q, rec.Code, rec.Header().Get("Location"), c.want)
		}
	}
	// 未ログインならログインのあとに戻る
	e.cookies = map[string]*http.Cookie{}
	rec := e.get("/open?id=1&mid=%3Ca%40x%3E")
	if !strings.HasPrefix(rec.Header().Get("Location"), "/login?next=%2Fopen%3Fid%3D1") {
		t.Errorf("unauth open: %s", rec.Header().Get("Location"))
	}
}

func TestSwipeNeighbors(t *testing.T) {
	e := setup(t)
	e.enroll(newAuthenticator(t))
	older, newer := itoa(e.ids["請求書の件"]), itoa(e.ids["お知らせ"])
	pane := func(id, q string) string { return `<a class="swipe-pane" hidden href="/m/` + id + q + `">` }

	// フォルダの順：端ではパネルを出さない
	b := e.get("/m/" + newer).Body.String()
	if !strings.Contains(b, pane(older, "")) || !strings.Contains(b, "<b>古いメール") || strings.Contains(b, "<b>新しいメール") {
		t.Errorf("newer: %s", b)
	}
	// 新しいメールは article の左（右へスワイプで出る）、古いメールは右
	if strings.Index(b, "<b>古いメール") < strings.Index(b, "</article>") {
		t.Error("older pane must be on the right")
	}
	b = e.get("/m/" + older).Body.String()
	if !strings.Contains(b, pane(newer, "")) || strings.Contains(b, "<b>古いメール") || strings.Index(b, "<b>新しいメール") > strings.Index(b, "<article") {
		t.Errorf("older: %s", b)
	}

	// PC 用のボタン：端では押せない表示にする
	if !strings.Contains(b, `<a class="btn" href="/m/`+newer+`" title="お知らせ">← 新しいメール</a>`) || !strings.Contains(b, `<span class="btn disabled">古いメール →</span>`) {
		t.Errorf("nav buttons: %s", b)
	}

	// 検索結果の順：1件だけなら前後はない。文脈はリンクで引き継ぐ
	q := "?q=" + url.QueryEscape("請求書")
	if b := e.get("/search" + q).Body.String(); !strings.Contains(strings.ToLower(b), strings.ToLower(`href="/m/`+older+q+`"`)) {
		t.Errorf("search link: %s", b)
	}
	b = e.get("/m/" + older + q).Body.String()
	if strings.Contains(b, "swipe-pane") || !strings.Contains(b, `name="q" value="請求書"`) || !strings.Contains(b, "?view=text&amp;q=") {
		t.Errorf("search context: %s", b)
	}
	// 自分が条件に合わなくなっても前後を引ける（お知らせは既読なので is:unread に入らない）
	if b := e.get("/m/" + newer + "?q=is:unread").Body.String(); !strings.Contains(b, pane(older, "?q=is%3aunread")) {
		t.Errorf("unread context: %s", b)
	}
}
