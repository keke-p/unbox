# Unbox

個人用の IMAP Web メールクライアント。Roundcube の置き換え。設計は [SPEC.md](SPEC.md)。

## 進み具合

| 段階 | 内容 | 状態 |
|---|---|---|
| 0 | 専用の認証情報、mbsync ミラー、IDLE 検知 | **完了**（[docs/stage0.md](docs/stage0.md)）。専用パスワード（自宅の IP のみ）、全フォルダのミラー、IDLE による新着の反映を実機で確認 |
| 1 | 索引器・検索 CLI・評価ツール | **完了**。実データ 9.3 万通で受け入れ基準を満たす（下回るのは URL や HTML のタグの中だけのヒット。下記） |
| 2 | 読み取り専用の Web UI、パスキー認証、HTML の安全な表示 | **実装済み**。Traefik 経由でパスキーの登録・ログインまで実機で確認。一覧・検索・表示の実データでの確認は途中 |
| 3 | 操作（既読・フラグ・移動・削除・迷惑メール判定）、作成・送信、判定のシャドーモード | **完了**（[docs/stage3.md](docs/stage3.md)）。操作・送信を VPS に対して確認。判定はシャドーモードで観察中（2026-12-22 開始、2週間をめどに突き合わせ） |
| 4 | 通知（ntfy。apppt と共有）と死活監視 | **完了**（[docs/stage4.md](docs/stage4.md)）。共有の ntfy 経由でスマホへの新着通知と死活監視を実機で確認 |
| 5 | Roundcube の停止 | 未着手 |

## 使い方

```sh
go build -o bin/unbox ./cmd/unbox

export UNBOX_MAILDIR=/data/mail UNBOX_DB=/data/index/unbox.db
export UNBOX_SEARCH_EXCLUDE=Junk,Trash,ゴミ箱

bin/unbox index                 # Maildir と索引を同期（冪等。何度実行してもよい）
bin/unbox index -folder INBOX   # 1フォルダだけ（IDLE で新着を受けたとき）
bin/unbox reindex               # 全件から作り直す（正規化の設定を変えたとき）
bin/unbox search '請求書 after:2025-01-01'
bin/unbox eval testdata/baseline.tsv
bin/unbox diag -field body 請求書
```

設定はすべて環境変数。一覧は [deploy/unbox.env.example](deploy/unbox.env.example)。
Docker Compose での再起動・更新・バックアップの手順は [docs/maintenance.md](docs/maintenance.md)。

### Web UI

```sh
export UNBOX_BASE_URL=http://localhost:8080 UNBOX_STATE_DB=/data/state/state.db
bin/unbox serve &
bin/unbox passkey enroll -name pc     # 登録用の URL（10分・一度だけ）が出る。登録する端末のブラウザで開く
bin/unbox passkey list
bin/unbox passkey remove <ID>         # 端末をなくしたとき。そのパスキーのセッションも消える
bin/unbox logout-all
```

- ログインはパスキーだけ。スマホ・PC・ハードウェアキーなど、複数登録しておく。
  全部なくしたら、サーバーで `unbox passkey enroll` を実行し直せば登録できる（Web 側に復旧の入口はない）。
- 開発時は `http://localhost` で動く（ブラウザは localhost を安全な場所として扱うので、パスキーと Secure Cookie が使える）。
- 公開は Traefik の背後で行う。例は [deploy/compose.yaml](deploy/compose.yaml)。
  前段に認証を挟むときは、`/manifest.webmanifest` `/sw.js` `/static/` `/healthz` を除外する。

### 操作と送信（段階3）

```sh
openssl rand -hex 32 > secrets/ops_token          # Web UI と操作サービスの共有トークン
bin/unbox ops                                     # 操作サービス（IMAP / SMTP の認証情報はここだけが読む）
UNBOX_OPS_URL=http://ops:8081 bin/unbox serve     # Web UI に操作のボタンと「作成」が出る
```

- 既読・未読、フラグ、移動、削除、迷惑メール / 迷惑メールではない、返信・全員に返信・転送・新規作成。開いたメールは既読になる。
- 削除はゴミ箱（`UNBOX_TRASH_FOLDER`）への移動。ゴミ箱の中で削除すると完全に消す。
- 「迷惑メール」は `Learning.Spam`、「迷惑メールではない」は `Learning.Clean` へ移す（既存の cron が学習する）。
- 送信は SMTP submission で行い、送信済み（`UNBOX_SENT_FOLDER`）に保存し、返信元に返信済みの印を付ける。

### 迷惑メールの判定（シャドーモード）

```sh
bin/unbox judge run       # INBOX の新着を llmfilter --json で判定して記録する（メールは動かさない）
bin/unbox judge report    # VPS 側の結果（X-Spam-Probability）と振り分け先を突き合わせる
```

- 判定を始めた時刻より前に取り込んだメールは判定しない（初回の同期分で API を大量に呼ばない）。
- `X-Unbox-Trusted` が付いたメール（procmail が許可した差出人）は判定しない。
- 判定の記録（`UNBOX_JUDGE_DB`）は作り直せないので、バックアップの対象にする。

### 通知（段階4）

```sh
bin/unbox notify test     # 試しに1件送る
bin/unbox notify run      # INBOX の新着を通知し、同期が止まったら mail-alert に知らせる
```

- ntfy は apppt と共有する（SPEC 8章）。共有の ntfy に Unbox 用のユーザーを作る：
  ```sh
  ntfy user add unbox && ntfy access unbox 'mail-*' write-only && ntfy token add unbox   # → secrets/ntfy_token
  ntfy user add owner && ntfy access owner 'apps-*' read-only && ntfy access owner 'mail-*' read-only
  ```
- 持ち歩くスマホの ntfy アプリには、`phone` ではなく `owner` を登録し、`mail-new` と `mail-alert` を購読する（`apps-*` も引き続き受けられる）。
- 通知には差出人・件名とリンクだけを載せる（`UNBOX_NOTIFY_MINIMAL=1` なら「新着メール」だけ）。本文は載せない。

### 検索の構文

| 書き方 | 意味 |
|---|---|
| `語1 語2` | AND |
| `"語 を 含む 句"` | フレーズ |
| `-語` | 含まない（CLI では `unbox search -- -語`） |
| `from:` `to:` `subject:` `body:` `filename:` | フィールド指定（`to:` は Cc も含む） |
| `folder:INBOX` `in:ML` `folder:Magazine*` | フォルダ（末尾 `*` で前方一致）。指定すると除外フォルダも検索できる |
| `has:attachment` `is:unread` `is:read` `is:flagged` `is:spam` | 状態 |
| `after:2025-01-01` `before:2025-02-01` | 期間（after は当日を含み、before は含まない） |

並びは日付の新しい順。全角・半角、大文字・小文字は区別しない。

## 実データでの評価（段階1の完了条件）

1. 段階0のミラーを作り、`unbox index` を実行する。
2. `unbox eval testdata/baseline.tsv` を実行する。基準件数を下回らず、各検索が1秒以内なら合格。
3. 下回ったケースは `unbox diag -field body 語` で、取りこぼし候補を原因別に分類して表示する。
   Dovecot で当たったメールの Message-ID 一覧があれば、`-expect` で渡すと正確に突き合わせられる。
   一覧の取り方の例（**要確認**：オプションは Dovecot 2.4 で確認すること）：
   ```sh
   doveadm fetch -u alice 'hdr.message-id' NOT mailbox Junk NOT mailbox Trash body 請求書 > expect.txt
   ```
   `diag` の出力にはメールの一部が含まれる。手元で見るだけにして、ログやリポジトリに残さないこと。

合成データでの確認（実メールなしで評価ツールごと試せる）：

```sh
bin/unbox devcorpus -out /tmp/corpus/mail -n 3000
UNBOX_MAILDIR=/tmp/corpus/mail UNBOX_DB=/tmp/corpus/unbox.db bin/unbox index
UNBOX_MAILDIR=/tmp/corpus/mail UNBOX_DB=/tmp/corpus/unbox.db bin/unbox eval /tmp/corpus/mail/expected.tsv
```

合成データ 8.5 万通（Maildir 約 1GB、2 CPU）での結果：14 ケースすべて基準どおりの件数。
件数を数えるだけなら各検索 5〜70ms、一覧表示込みでも 150ms 以下。
索引の作成は約 2 分（初回のみ）、DB は約 870MB。実データは本文が長いので、もっと大きく・遅くなる見込み。

実データでの結果（2026-12、全 93,271 通・20 フォルダ、Junk 等を除く検索）：

| 検索語 | 基準 | Unbox | 判断 |
|---|---|---|---|
| 請求書 | 942 | 946 | 合格 |
| お知らせ | 29733 | 29434 | 合格とみなす。足りない 299 件は HTML のタグ・属性の中だけのヒットで説明できる（`alt` を入れる前の diag で 571 件。そのうち `alt` の分が解消し、残りは `<title>` などと見られる） |
| アマゾン / ｱﾏｿﾞﾝ | 1858 | 2096 | 合格（全角・半角が同じ件数） |
| ＡＢＣ / ABC | 4341 | 935 | 合格とみなす。足りない分は URL・ハッシュの中の `abc`（diag で 3417 件と分類） |
| 円 | 24799 | 24904 | 合格 |
| 見積 | 826 | 831 | 合格 |
| from:example.com | 4 | 4 | 合格 |
| invoice | 966 | 885 | 合格とみなす。足りない 81 件はすべて HTML のタグ・URL の中 |

- diag で、Unbox の不具合（索引にあるのに当たらない・解析し直しても見つからない）に分類されたものは 0 件。
- 当初は円・お知らせ・見積も下回ったが、大半が画像の `alt` 属性の中だった。`alt` を本文として索引するようにして解消した。
- 各検索 1〜24ms（上限 1 秒）。索引の作成は約 4 分（Docker ホスト）、DB は約 1.4GB。
- 基準件数は少し前に Dovecot で取ったもので、その後の新着・削除の分だけずれがある。

## 構成

```
cmd/unbox/            CLI（サブコマンド）。serve で Web UI
internal/charset/     文字コードの変換と推定（Shift_JIS は CP932 として扱う）
internal/mailparse/   ヘッダ・RFC 2047・MIME・HTML→テキスト（壊れたメールでも取れるだけ取る）
internal/normalize/   正規化（索引と検索で同じものを使う）
internal/maildir/     Maildir の走査、ファイル名からキー・フラグ・UID、修正UTF-7
internal/index/       SQLite の索引（同期・検索・クエリ構文）
internal/eval/        受け入れ基準の評価
internal/diag/        取りこぼしの診断
internal/testcorpus/  テスト用の合成メール
internal/state/       パスキー・セッション（作り直せない状態。バックアップの対象）
internal/auth/        パスキー（WebAuthn）によるログイン、セッション、CSRF、回数制限
internal/mailview/    表示用の組み立て、HTML のサニタイズ、外部画像のブロック
internal/web/         Web UI（サーバー側レンダリング。JS はパスキーの操作とスワイプだけ）
internal/ops/         操作サービス（IMAP / SMTP、操作のあとの同期、HTTP API とクライアント）
internal/compose/     送信するメールの組み立て（返信・全員に返信・転送）
internal/judge/       迷惑メールの判定（llmfilter を呼ぶ）と、VPS 側との突き合わせ
internal/notify/      新着の通知と死活監視（ntfy）
deploy/               mbsync / goimapnotify / 環境変数の設定例
```

直接の依存は `modernc.org/sqlite`（cgo 不要）、`golang.org/x/text`、`golang.org/x/net`、
`github.com/go-webauthn/webauthn`、`github.com/microcosm-cc/bluemonday`、
`github.com/emersion/go-imap/v2`、`github.com/emersion/go-smtp`。npm の依存はない。

## 実装上の判断

SPEC から一歩踏み込んで決めたこと。変えたい場合は相談してください。

- **3文字未満の語には専用の索引を持つ。** SPEC の案（正規化済みテキストへの `LIKE`）は、合成 8.5 万通で 1 検索約 800ms かかり、
  本文の多い実データでは 1 秒を超える見込みだった。各メールの「1文字・2文字の組」を重複なしで別の FTS5 表（`grams`）に入れ、
  完全一致で引く。全件の走査がなくなり、「円」で 800ms → 30ms 程度になった。結果は `LIKE` と同じく正確。
- **本文は索引 DB に持たない（FTS5 の contentless）。** `LIKE` が要らなくなったので本文を保存する必要がなくなり、DB が約 3 割小さくなった。
  表示やスニペットには Maildir のファイルを読む。
- **multipart/alternative は text/plain と HTML の両方を索引する。** 片方にしかない文言（HTML 版だけの案内文など）を取りこぼさないため。
- **日本語どうしの間にある改行は取り除いて連結する**（正規化）。ハードラップで「請求\n書」のように分断された語も引ける。
  英字の間の改行は空白 1 つにする。
- **フォルダは Maildir ルートからの相対パスで識別する。** 表示名は修正UTF-7 をデコードしたもの。
  除外設定・`folder:` はどちらの名前でも書ける。
- **索引の更新はロックで 1 本ずつにする**（IDLE からの起動と定期実行が重なっても安全）。
- Date ヘッダが無い・壊れているメールは、Received の日時、それも無ければ Maildir のファイル名の配送時刻を使う。

### Web UI（段階2）

- **HTML メールは sandbox 付きの iframe で、専用の CSP（外部リソースをすべて禁止）の下で表示する。**
  サニタイズは bluemonday。表示が崩れないよう、`<style>` とインラインのスタイルは残す（外部への読み込みは CSP が止める）。
- **`cid:` の画像は data: URI にして本文に埋め込む。** sandbox の iframe からのリクエストには SameSite の Cookie が付かず、
  認証付きの URL から画像を読めないため。その結果、iframe から外へは何も取りに行かない。SVG は埋め込まない。
- 外部の画像は取り除き、件数だけを表示する。「画像を表示」を押したときだけ、そのメールの今回の表示に限って、ブラウザが直接読み込む（SPEC 7章）。
- `Referrer-Policy` は `same-origin`。`no-referrer` だと Chrome がフォームの POST に `Origin: null` を付け、
  CSRF 対策の Origin 検査と両立しないため。外部のサイトにはリファラーを送らない点は同じ。
- パスキーの登録用トークンは URL の `#` 以降に置く（サーバーや Traefik のアクセスログに残らない）。
  アクセスログには検索語（クエリ文字列）を出さない。
- 添付ファイルは常に `application/octet-stream` のダウンロードとして返す（ブラウザに解釈させない）。
- **前後のメールへのスワイプは、横スクロール（scroll-snap）で作る。** 右へスワイプで新しいメール（一覧で1つ上）、左へスワイプで古いメール（1つ下）。
  sandbox の iframe の中のタッチは親の画面に届かないが、スクロールは親に伝わるので、sandbox を緩めずに本文の上からでも効く。
  PC（マウスの端末）では、代わりに「新しいメール」「古いメール」のボタンを出す。
  検索結果から開いたメールは検索結果の順、それ以外はフォルダの順に進む。
- iframe の高さは固定（画面の高さに合わせる）。中身のスクリプトを禁じているため、本文の高さに自動で合わせられない。

### 操作と送信（段階3）

- **プロセスを3つに分ける。** Web UI（認証情報なし）、操作サービス（IMAP / SMTP の認証情報）、判定（LLM の API キー）。
  Web UI と操作サービスの間は内部ネットワークだけで、32文字以上の共有トークンで認証する。
- **IMAP で操作する前に、UID と Message-ID が一致するかを確かめる。** 一致しなければ Message-ID だけで探し直し、
  1通に定まらなければ何もしない。UIDVALIDITY が変わったときなどに、別のメールを消す事故を防ぐため。
- **操作のあとは、そのフォルダだけを同期（`UNBOX_SYNC_COMMAND`）して索引する。** 同じフォルダへの依頼が重なったら1回にまとめる。
  移動・削除は同期が終わるまで待ってから画面を戻す。既読・フラグは待たない（開くたびに待たされないように）。
- **既読・未読は、索引を先に変えて画面にすぐ出す。** VPS へは裏で送る。索引器は、Maildir のファイル側の既読が変わったときだけ
  索引の既読を合わせる（同期で戻ってくる前に未読に戻さないため）。VPS へ送れなかったときは、次にそのメールを開いたときに送り直す。
- **メールの組み立ては Web UI で行う。** 操作サービスには、封筒の宛先と組み立て済みのバイト列だけを渡す。
  操作サービスは、差出人が `UNBOX_IDENTITIES` に含まれることと、宛先の形を確かめてから送る。
  本文は UTF-8（quoted-printable）。Bcc は封筒の宛先にだけ入れ、ヘッダには書かない。ヘッダに入る入力の改行は取り除く。
- **画面に出すエラーは、決まった文言だけにする。** URL にはエラーのコードだけを載せる（任意の文章を差し込んだリンクを作られないように）。詳細はログに出す。
- **判定の対象は、Maildir のファイル名の時刻で選ぶ。** 索引に入れた時刻だと、再索引のたびに全メールが新着に見え、API を大量に呼んでしまうため。
- **llmfilter の終了コード 1 は「迷惑メールではない」であって、エラーではない。** API の失敗（`"error": true`）は「未判定」として記録し、3回まで再試行する。

## 未決事項

[SPEC.md の13章](SPEC.md) を参照。迷惑メールの判定を Unbox に移す設計は14章。
