# 個人用Webメールソフト Unbox 設計メモ

Roundcube を置き換える、個人用の IMAP Webメールクライアントを自作する。
このメモは Claude Code に実装を依頼するための前提・構成・MVP範囲・受け入れ基準をまとめたもの。
「要確認」と書いた箇所は、実装前に実機で確かめるか、オーナー（alice）に確認すること。

---

## 1. 目的と背景

- **PHP を使わない**：Roundcube（PHP）の脆弱性対応を続けたくない。自作部分は小さく保ち、依存も最小にする。
- **日本語検索を強くする**：Roundcube（＝Dovecot の SEARCH）は日本語の部分一致・表記ゆれに弱く、遅い（全件走査で1検索約60秒）。
- **スマホへのプッシュ通知**：現在は Android の K-9 Mail で IMAP を定期フェッチしている。このクライアント経由で即時に通知を受けたい。
- **利用者は1人**（alice のみ）。グループウェア機能（カレンダー・連絡先共有など）は不要。

### サーバー側FTSを採用しなかった理由（経緯）

Dovecot 2.4.2 の fts-flatcurve（Xapian）を部分一致あり・NFKC正規化で試したが、日本語の取りこぼしが大きかった。

| 検索語 | FTSなし（全件走査） | flatcurve | 拾えた割合 |
|---|---|---|---|
| お知らせ | 29733 | 12162 | 41% |
| 請求書 | 942 | 511 | 54% |
| 見積 | 826 | 679 | 82% |
| 円 | 24799 | 22221 | 90% |

- 日本語のトークナイザは CE 版では使えず（Pro 扱い）、汎用トークナイザ（最大30文字）では語の途中から始まる語が引けない。
- VPS は 1CPU / 1GB RAM で、索引作りの負荷も重い。
- → **索引と検索はクライアント側（自宅）で行う**方針にした。VPS 側の FTS は撤去済み（または撤去予定）。

---

## 2. 環境

### メールサーバー（VPS: vps.example.net）
- 格安VPS：1CPU / 1GB RAM（swap 2.8GB）/ SSD 100GB
- Ubuntu 26.04 LTS、Dovecot 2.4.2（Maildir: `~/Maildir`、Maildir++形式）
- 配送は **procmail が Maildir に直接書き込む**（Dovecot LDA/LMTP 経由ではない）
- 迷惑メール判定（2026-12時点）：
  - **Postfix の milter**：受信時（`smtpd_milters`、ローカルからの送信も `non_smtpd_milters` で同じ）に OpenDKIM → OpenDMARC → SpamAssassin（spamass-milter）の順で通す。
    - OpenDMARC が `Authentication-Results`（authserv-id は `vps.example.net`）を、SpamAssassin が `X-Spam-Status` を付ける。
  - **llmfilter**（自作、Python、`/usr/local/bin/llmfilter`）：procmail の最初の規則で**全メール**に対して実行する。
    - 前処理でシグナル（認証結果、SpamAssassin のテスト名、ブランドの詐称、リンクの最終遷移先、難読化、送信インフラの特徴など）を抽出する。
    - 決定的な規則で確定できないものだけ、外部の LLM API（LiteLLM 経由の OpenAI 互換 API）で判定する。
    - 付けるヘッダ：`X-Spam-Flag`（確率 0.8 以上で Yes。SpamAssassin の同名ヘッダを上書きする）、`X-Spam-Probability`、`X-Spam-Reason`。
    - 設定は `~/.llmfilter/`（allowlist、denylist、brands.json、rules.txt）。
  - **bsfilter**：判定には使っていない。llmfilter で置き換える前の判定器で、いつでも戻せるよう学習だけ続けている。
- 振り分け（`~/.procmailrc`、上から順に最初に当たった規則で配送）：
  1. llmfilter でヘッダを付ける
  2. ML（List-Id など）→ `ML`
  3. 許可した差出人 → INBOX
  4. メールマガジンの差出人 → `Magazine`
  5. DMARC pass かつ許可ドメイン（`Authentication-Results` の header.from）→ INBOX
  6. DKIM 署名がない → 件名の先頭に `[NODKIM]` を付ける（配送はせず、次の規則へ）
  7. その他の ML・メールマガジンの規則 → `ML` / `Magazine` / `Magazine.Sexy`
  8. `X-Spam-Status: Yes`（SpamAssassin）→ `Junk`
  9. `X-Spam-Probability` が 0.6 以上（llmfilter）→ `Learning.Spam`（翌日の cron で SpamAssassin と bsfilter が学習し、`Junk` へ移る）
  10. `X-Spam-Probability` が 0.5 台 → `Junk-prob`
  11. 残り → INBOX
  - 2〜5 と 7 の規則で配送されたメールは、迷惑メールの振り分け（8〜10）を受けない。
- 学習：cron（毎日 0:05）の `~/bin/bsfilter-learn` が、`Learning.Spam/cur` のメールを bsfilter と sa-learn で迷惑メールとして学習して `Junk/cur` へ、`Learning.Clean/cur` のメールを正常として学習して INBOX の `cur` へ、それぞれ `mv` で移す。
- **今後は llmfilter を Unbox 側に移し、迷惑メールの振り分けも Unbox が行う**（第14章）。VPS 側には SpamAssassin と、フォルダへの振り分け（上の 2〜8）を残す。
- **役割：メールの正本の保管、IMAP での配信、SMTP submission での送信のみ。** 重い処理は置かない。

### 主なメールボックス（2026-12時点のメール数）
| フォルダ | 件数 | 扱い（案） |
|---|---|---|
| INBOX | 39903 | IDLE即時同期・索引・判定・通知 |
| Importants | 220 | 定期同期・索引・通知なし（重要と考えたメールを手で移すフォルダ。新着は来ない） |
| ML | 12743 | 定期同期・索引・通知なし |
| Magazine | 28383 | 定期同期・索引・通知なし |
| Magazine.Sexy | 938 | 定期同期・索引・通知なし |
| Sent / INBOX.Sent / Sent Messages / 送信済み | 少数 | 定期同期・索引 |
| Junk | 62572 | 定期同期・索引（検索の既定では対象外）・通知なし。誤判定の確認と「迷惑メールではない」操作のため、Unbox から見える必要がある |
| Junk-prob | 不明 | Junk と同じ扱い（llmfilter が 0.5 台としたもの） |
| Trash / ゴミ箱 / Learning.* / Drafts 類 | 少数 | 定期同期・索引は任意 |

※ フォルダ名に修正UTF-7（例 `&MLQw33ux-`）やスペースを含むものがある。パスの扱いは必ず引数分割・クォートに注意する。

### クライアント側（自宅）
- Proxmox 上のコンテナ。常時稼働・**固定IP**。
- 既存の Traefik 経由で Docker コンテナのサービスを公開している構成に乗せる。
- スペックは必要に応じて増やせる。

---

## 3. 全体構成

```
[VPS: Dovecot] --IMAP(IDLE/取得)--> [同期] --> [ローカルMaildir] --> [索引器] --> [SQLite (メタデータ + FTS)]
      ^                                                                                  |
      |  IMAP(フラグ/移動/削除) / SMTP submission                                          v
      +----------------------------- [操作サービス] <---- [Web UI / API] <---- ブラウザ / PWA
                                                              |
                                                              +--> [通知] --> ntfy / Web Push --> Android
```

### コンポーネントと責務

| コンポーネント | 責務 | 認証情報 |
|---|---|---|
| 同期 | VPS の IMAP からローカル Maildir へ一方向ミラー。新着を IDLE で検知 | IMAP（持つ） |
| 索引器 | ローカル Maildir を読み、MIME デコード → 正規化 → SQLite に投入。新着を通知へ渡す | なし |
| Web UI / API | 一覧・閲覧・検索・作成画面。操作は操作サービスに依頼するだけ | **持たない** |
| 操作サービス | フラグ・移動・削除・迷惑メール判定を IMAP で、送信を SMTP で実行し、直後に同期を起動 | IMAP / SMTP（持つ） |
| 判定 | 新着が迷惑メールかを判定し（llmfilter の後継）、迷惑メールなら操作サービスに Junk への移動を依頼する。迷惑メールでなければ通知へ渡す（第14章） | LLM API キー（持つ） |
| 通知 | 新着のうち通知対象のものを ntfy / Web Push で送る | ntfy トークン / VAPID 鍵 |

- **正本は常に VPS の IMAP。** ローカル Maildir と SQLite はキャッシュ。SQLite の索引は全件から作り直せること。
- **認証情報を持つプロセスと Web UI のプロセスを分ける**（UI に脆弱性があっても認証情報を抜かれにくくする）。

---

## 4. 同期

### 方針：まず mbsync（isync）＋ IDLE 監視、必要になったら自作に置き換える
- **mbsync** で取り込み専用のミラーを作る（`Sync Pull`）。ローカルの変更を VPS に書き戻さない。
- 新着の即時検知は **goimapnotify** などの IDLE 監視ツールで、INBOX の IDLE を受けたら mbsync を INBOX だけ実行する。
- それ以外のフォルダは定期実行（例：15分ごと）。
- 操作サービスが IMAP で操作したあとは、該当フォルダの mbsync を即時に実行し、ローカルに反映させる。

mbsync の設定イメージ（**要検証**：isync のバージョンごとのキーワード、Patterns の書き方、修正UTF-7 フォルダ名の扱い）：
```
IMAPAccount vps
Host vps.example.net
User alice
PassCmd "cat /run/secrets/imap_password"
SSLType IMAPS

IMAPStore vps-remote
Account vps

MaildirStore local
Path /data/mail/
Inbox /data/mail/INBOX
SubFolders Verbatim

Channel vps
Far :vps-remote:
Near :local:
Patterns *
Create Near
Expunge Near
Sync Pull
SyncState *
```

### ローカルのメールと IMAP UID の対応
- 操作サービスが IMAP で操作するには、ローカルのメールが VPS のどのフォルダの何番の UID かが分かる必要がある。
- mbsync の Maildir のファイル名には UID（`,U=<uid>`）が入る想定（**要確認**：設定によっては入らない）。入らない場合は、Message-ID で IMAP を検索して特定するフォールバックを用意する。
- UIDVALIDITY が変わったときは、そのフォルダを丸ごと再同期・再索引する。

### VPS への負荷
- 初回同期は接続1本で、夜間に流す。VPS の転送量の上限を事前に確認する（総量は `du -sh ~/Maildir` で確認）。
- Dovecot の同一ユーザー・同一IPの同時接続上限（`mail_max_userip_connections`、デフォルト10。2.4での設定名は要確認）に当たらないよう、IDLE で張るフォルダ数を絞る。
- 全フォルダを毎分走査するような設定にはしない。

### 削除の扱い（要確認）
- `Expunge Near` だと、VPS で削除したメールはローカルからも消える。ローカルを VPS のバックアップとしても使うなら、Proxmox のスナップショットと組み合わせるか、「ローカルでは消さない」アーカイブ方針にする。

---

## 5. 索引と検索（最重要）

### デコード
- MIME のマルチパートを再帰的に処理する。Content-Transfer-Encoding（base64 / quoted-printable）をデコードする。
- 文字コード：UTF-8、ISO-2022-JP、Shift_JIS（**CP932 として扱い、機種依存文字を落とさない**）、EUC-JP、その他。宣言と実際が違う・宣言がないメールは推定してフォールバックする。
- ヘッダ：MIME エンコードされた Subject / From / To（RFC 2047）をデコードする。不正なエンコードにも耐える。
- HTML のみのメールは、テキストに変換してから索引する（タグ・スクリプト・スタイルは除く）。
- 添付ファイル：MVP ではファイル名のみ索引。中身（PDF など）は後回し。

### 正規化（索引時と検索時の両方に同じ処理をかける）
- Unicode NFKC（全角・半角の英数字とカナを統一）
- 小文字化
- 空白類の整理（全角スペースを含む）
- （オプション）ひらがなとカタカナの同一視

### インデックス
- SQLite の FTS5、`trigram` トークナイザを使う（任意の位置から部分一致で引ける。最大長による切り詰めがない）。
- **3文字未満の検索語**（「円」「見積」など）は trigram で引けないので、正規化済みテキストへの `LIKE` にフォールバックする。遅ければ別にバイグラムの索引を持つ。
- 対象フィールド：subject / from / to・cc / body / 添付ファイル名
- 構造化カラム：フォルダ、日付、フラグ、Message-ID、In-Reply-To / References、サイズ、迷惑メール判定ヘッダ
- Go の SQLite ドライバで FTS5 と trigram が使えるか確認する（mattn/go-sqlite3 は `fts5` ビルドタグ、modernc.org/sqlite は同梱の SQLite のバージョン。trigram は SQLite 3.34 以降）。

### 検索の機能
- 複数語の AND（スペース区切り）、フレーズ（引用符）
- フィールドの指定：`from:` `to:` `subject:` `folder:` `has:attachment`
- 期間：`after:2025-01-01` `before:...`
- 並び順は日付の新しい順（trigram ではスコア順はあまり意味がない）
- 目標：**1検索 1秒以内**（全メールボックス、Junk を除く）

### 受け入れ基準（評価データ）
Dovecot の全件走査（FTSなし、Junk / Trash 除外、`body` 検索）で取った件数を基準値とする。

| フィールド | 検索語 | 基準件数 | 備考 |
|---|---|---|---|
| body | 請求書 | 942 | 漢字・語の途中 |
| body | お知らせ | 29733 | ひらがな混じり |
| body | アマゾン | 1858 | カタカナ |
| body | ｱﾏｿﾞﾝ | 1858 | 半角カナ（全角と同じ件数になること） |
| body | ＡＢＣ | 4341 | 全角英字（半角と同じ件数になること）※下記 |
| body | ABC | 4341 | ※下記 |
| body | 円 | 24799 | 1文字 |
| body | 見積 | 826 | 2文字 |
| from | example.com | 4 | メールアドレス |
| body | invoice | 966 | 英単語 |

- **基準件数を下回らないこと**を合格ラインとする。下回った場合は、取りこぼしたメールの該当箇所を表示する診断ツールで原因を分類する。
- ※ ABC の基準件数の大半は、HTML のタグや URL・長い英数字列の中で小文字の `abc` に当たったもの（Dovecot の全件走査は HTML をタグごと検索している）と見られる。HTML をテキストに変換して索引するなら、件数が減っても正しい。こうした「本文として意味のないヒット」は除外して判定する。
- 追加で用意するテストケース：長い日本語文（30文字超）の後半にある語、ISO-2022-JP のメール、HTML のみのメール、MIME エンコードされた件名、CP932 の機種依存文字（①、㈱ など）。
- 評価用に、「基準値ファイル（TSV）を読み、全ケースを検索して件数と時間を出し、差分を表示する」CLI を最初に作る。

---

## 6. Web UI / API

### MVP の機能
- フォルダ一覧（未読数）、メール一覧（ページング）、閲覧（テキスト / HTML の切り替え、添付ファイルのダウンロード）
- 検索（第5章の検索構文）
- 既読・未読、フラグ、移動、削除
- **迷惑メール / 迷惑メールではない**ボタン → `Learning.Spam` / `Learning.Clean` へ IMAP で移動する（既存の cron が学習し、Junk / INBOX へ移す）。利用者の判定は Unbox にも記録する（第14章）
- Junk の閲覧（最近のものから。誤判定の確認用）
- 作成・返信・全員に返信・転送（SMTP submission で送信し、送信済みフォルダに IMAP APPEND）
- 後回しでよいもの：スレッド表示、下書きの自動保存、宛先の補完、署名の切り替え

### フロントエンドの方針
- **決定：サーバー側でレンダリングする HTML テンプレート（Go の `html/template`）＋最小限の JS。**
  - JS はビルドの工程を持たない素の JS とし、npm の依存を入れない。既読・フラグ・削除・一覧の続きの読み込みなど、部分的な更新にだけ使う。
  - 理由：攻撃面と依存を最小にする方針、利用者が1人であること、重い処理（検索）はサーバー側にあること。SPA が勝るのはオフライン閲覧と凝った作成画面で、必要になったらその画面だけ後から作り込む。
- 後でスマホからも使えるよう、レスポンシブにし、PWA 化できる構造にしておく（manifest、Service Worker）。

---

## 7. セキュリティ

### 公開と認証
- 全メールのコピーがインターネットから見える場所に置かれる前提で、**二重の認証**にする。
  - Web メール自体：**パスキー（WebAuthn）のみ。TOTP・パスワードは作らない。**
    - パスキーは複数登録する（スマホ、PC、できればハードウェアキー）。
    - 復旧は CLI で行う：コンテナ内で登録用のワンタイム URL（数分で失効）を発行する。シェルに入れることを本人確認の代わりにし、Web 側に復旧の入口を作らない。
  - セッション Cookie は `Secure` / `HttpOnly` / `SameSite=Strict`。ログインの試行回数を制限する。
    - **要検証**：通知のタップ（外部アプリからの遷移）で `Strict` の Cookie が送られず、ログイン画面になるおそれがある。段階2で実機で確かめ、必要なら閲覧用は `Lax`、操作用は `Strict`＋CSRF トークンに分ける。
  - Traefik の前段：forward auth などで認証を挟む。ただし PWA の manifest、Service Worker、Web Push の購読 API がリダイレクトされて壊れないよう、除外するか、セッションを長めに取る。
- 単一ユーザーなので、ユーザー管理機能は作らない。

### 認証情報
- Dovecot に**同期・操作サービス専用のパスワード**を追加し、自宅の固定IPからしか使えないように縛る（passdb の `allow_nets` など。2.4 での書き方は要確認）。
- 認証情報は root だけが読めるファイル（Docker secrets など）に置き、同期と操作サービスだけが読む。ログには出さない。

### HTML メールの表示
- 本文は `sandbox` 属性付きの iframe で表示する（`allow-scripts` と `allow-same-origin` は付けない）。
- 厳しい CSP をかける（スクリプトを禁止、外部リソースはデフォルトで禁止）。
- サニタイズは実績のあるライブラリを使う（Go なら bluemonday）。
- **外部画像はデフォルトでブロック。** 自宅から画像を取りに行くと、トラッカーに自宅の固定IPが漏れる。表示したいときも、自宅から直接取りに行かない（VPS 経由にするか、そもそも取得しない）。
- `cid:` で参照される添付画像はローカルから出す。

### その他
- CSRF 対策（SameSite に加えてトークン）。
- メール本文・件名・アドレスをアプリのログに出さない。
- 依存モジュールは `govulncheck` で定期的に確認し、自動更新（Renovate / Dependabot など）を入れる。
- コンテナは root 以外のユーザーで動かす。

---

## 8. 通知

### 流れ
1. INBOX の IDLE で新着を検知 → 同期 → 索引
2. 索引器が新着メールを判定に渡す（第14章）。迷惑メールは Junk へ移動し、通知しない
3. 迷惑メールでないものを通知ルールで判定し、通知対象ならスマホに送る
4. 通知をタップすると、Web メールのそのメールが開く

### 通知ルール（初期値）
- 対象フォルダ：INBOX
- 判定（第14章）で迷惑メールとされたものは通知しない
- 利用者が判定済みのメール（`Learning.Clean` から INBOX に戻されたもの）は、新しい UID で現れても通知しない
- 内容：差出人、件名、そのメールを開く URL。本文は載せない。

### 届け方（段階的に）
- **第1段階：ntfy を自前で立てる。** HTTP で POST するだけで通知でき、クリック時の URL も付けられる。Android の ntfy アプリ（F-Droid 版）を自前サーバーに接続する（常時接続になるので、電池への影響は小さいがゼロではない）。
- **第2段階：Web Push（PWA）。** VAPID 鍵を生成し、Service Worker で受ける。スマホ側で常時接続を張らないので電池に優しい。ブラウザを閉じていても届く。

### 注意
- 自宅側が止まると、通知も止まる。移行期間は K-9 を併用する。
- 同期が止まっていることに気づけるよう、死活監視を入れる（第9章）。

---

## 9. 運用

- **デプロイ**：Docker Compose。Traefik のラベルで公開。データ（Maildir ミラー、SQLite、鍵類）はボリュームに置く。
- **死活監視**：「最後に同期が成功してから N 分経った」「索引器が止まっている」を検知したら、ntfy で警告する。
- **ヘルスチェック用エンドポイント**を用意する（認証不要、中身は返さない）。
- **バックアップ**：SQLite は全件から作り直せるので、バックアップは必須ではない。設定・鍵・通知の購読情報は残す。Proxmox のバックアップに全メールのコピーが含まれる点に注意する。
- **再索引のコマンド**：正規化やトークナイザを変えたときのため、全件の再索引を CLI から実行できるようにする。
- **Roundcube の停止**：閲覧・検索・返信・迷惑メール判定がひととおりできるまでは並行して動かし、そのあとで止める。

---

## 10. 技術スタック（案）

- 言語：Go（単一リポジトリ。用途ごとにバイナリを分けるか、1バイナリのサブコマンドを別プロセスで動かす）
- IMAP：`github.com/emersion/go-imap/v2`（操作サービス。将来、同期を自作するときも）
- SMTP：`github.com/emersion/go-smtp`
- MIME：`github.com/emersion/go-message`、文字コードは `golang.org/x/text/encoding/japanese` ほか
- 正規化：`golang.org/x/text/unicode/norm`（NFKC）、`golang.org/x/text/width`
- HTML サニタイズ：`github.com/microcosm-cc/bluemonday`、HTML→テキストは `golang.org/x/net/html` で自前に変換
- DB：SQLite（FTS5 trigram）
- 同期：isync（mbsync）、goimapnotify
- 通知：ntfy（自前）、Web Push（`github.com/SherClockHolmes/webpush-go` など）
- WebAuthn：`github.com/go-webauthn/webauthn`

---

## 11. 開発の段階

| 段階 | 内容 | 完了の条件 |
|---|---|---|
| 0 | Dovecot に専用の認証情報を追加。mbsync でミラーを作り、IDLE で新着を検知 | 全フォルダ（Junk を含む）がローカルにあり、新着が数秒で反映される |
| 1 | 索引器と検索 CLI、評価ツール | 第5章の受け入れ基準を満たす。1検索1秒以内 |
| 2 | 読み取り専用の Web UI（一覧・閲覧・検索）、認証、HTML の安全な表示 | Traefik 経由でスマホと PC から閲覧・検索できる |
| 3 | 操作（フラグ・移動・削除・迷惑メール判定）、作成・送信。判定（第14章）をシャドーモードで動かし始める | Roundcube なしで日常の操作ができる |
|   | ※ 削除は IMAP のゴミ箱（`Trash`）への移動、ゴミ箱の中での削除は完全な削除とした。ローカルのミラーで消えたメールを残すか（13章の未決 1）は別に決める | |
| 4 | 通知（ntfy → Web Push / PWA） | 新着から数十秒以内にスマホに通知が届き、タップでメールが開く |
| 5 | Roundcube の停止。以降の拡張（添付ファイルの中身の索引、ローカル LLM での意味検索・要約など） | — |

**段階1（検索）を、UI より先に仕上げる。** このプロジェクトのいちばんの目的なので、評価ツールで基準を満たしてから UI に進む。

---

## 12. 実装時の注意（Claude Code 向け）

- MIME デコードと文字コード変換は、実際のメールを模したテスト用データ（ISO-2022-JP、CP932 の機種依存文字、壊れた MIME ヘッダ、HTML のみ、入れ子のマルチパート）を作ってテストする。実際の個人メールはリポジトリに入れない。
- フォルダ名・ファイルパスは、修正UTF-7、スペース、`&` を含む。シェルを経由して扱わない（外部コマンドを呼ぶときは引数を配列で渡す）。
- 同期と索引は冪等にする（途中で止まっても、再実行で正しい状態に戻る）。
- 設定は環境変数か設定ファイルで渡し、ホスト名・フォルダ名・通知ルールをコードに直書きしない。

---

## 13. 未決事項と決定事項

### 決定（2026-12）
- プロジェクト名：Unbox
- Junk：同期して索引する（検索の既定では対象外）。通知はしない。
- 迷惑メールの判定と振り分け：Unbox が行う（第14章）。VPS 側には SpamAssassin を残す。
- 学習フロー：`Learning.Spam` / `Learning.Clean` への移動（既存の cron をそのまま使う）。
- Web メールの認証方式：パスキーのみ（第7章）。
- フロントエンドの方針：サーバー側レンダリング＋最小限の素の JS（第6章）。
- 運用の方針：今後メールを読むのは Unbox 経由で、IMAP を直接見るのは緊急時だけ。
- Importants：手で移すフォルダなので、IDLE・判定・通知の対象にしない。
- 許可した差出人の印：procmail で `X-Unbox-Trusted` ヘッダを付ける（第14章）。

### 未決（オーナーに確認）
1. 削除の扱い（VPS で消したらローカルも消すか、アーカイブとして残すか）
2. Traefik の前段に挟む認証の方式（パスキーに対応したもの、例：Authelia / Authentik）
3. 同期を mbsync で始めることの是非（最初から自作にするか）

---

## 14. 迷惑メールの判定（Unbox 側）

現状の仕組みは第2章を参照。

### 方針
- **llmfilter を procmail から外し、Unbox の「判定」コンポーネントで動かす。** Junk などへの移動も Unbox が行う。
- **フォルダへの振り分け（ML・Magazine・許可した差出人）と SpamAssassin による Junk への振り分けは、VPS の procmail に残す。** どちらも軽く、決定的で、自宅が止まっていても働くうえ、IMAP を直接見る緊急時にも整理された状態を保てるため。
- 判定は認証情報の分離（第3章）に従う。判定プロセスは LLM API キーだけを持ち、IMAP の認証情報は持たない。フォルダの移動は操作サービスに依頼する。
- 判定に必要な情報（`Authentication-Results`、SpamAssassin のヘッダ、`Received`、本文）はメール自体に入っているので、自宅で同期したあとに判定しても、配送時と同じ結果になる。
  - 信頼境界（自 MX の `Authentication-Results` と最上位の `Received`）も VPS が付けたもの。

### 判定の対象
- 対象は、procmail の規則に当たらずに INBOX へ配送されたメール（第2章の 11）だけ。
  - 今は llmfilter が全メールで API を呼んでいる。対象を絞ることで呼び出しが減る。
- 許可した差出人の規則（第2章の 3・5）で INBOX に入ったメールは、今と同じく判定しない。
  - 見分けるために、procmail でそれらの規則に `formail -A "X-Unbox-Trusted: <規則名>"` を足す。
  - Unbox はこのヘッダを、自 MX（procmail）が付けたものとしてだけ信用する。外から同名のヘッダが付いてきても効かないよう、procmail の最初の規則で `formail -I X-Unbox-Trusted` を使って取り除いておく。
- 判定しないもの：
  - 初回同期で取り込んだ既存のメール
  - 利用者が判定したメール（Message-ID で照合する。cron の `mv` で `Learning.Clean` から INBOX に戻ったメールは新しい UID で現れるため）

### 判定と振り分け（現状のしきい値を引き継ぐ。値は設定で変えられる）
| 判定の確率 | 移動先 | 通知 |
|---|---|---|
| 0.6 以上 | `Learning.Spam`（cron で SpamAssassin と bsfilter が学習し、`Junk` へ移る） | しない |
| 0.5 以上 0.6 未満 | `Junk-prob` | しない |
| 0.5 未満 | INBOX のまま | する |

- 判定の結果（確率、理由、確定の規則か LLM か、モデル名、日時）は Unbox に記録し、一覧や閲覧の画面に出す。
  - 配送後のメールにはヘッダを追加できない。今の `X-Spam-*` ヘッダの代わりになる。
- **判定の記録は索引の DB とは別のファイルに置く。** 索引は作り直せるキャッシュだが、判定の記録は作り直せない「状態」なので、パスキー・通知の購読情報と同じくバックアップの対象にする（第9章）。
- 同じメールで API を二度呼ばない（冪等。費用と負荷のため）。

### 実装の段階
1. **既存の llmfilter をそのまま呼ぶ。**
   - 判定コンテナに Python 3 と llmfilter（標準ライブラリだけで動く）を入れる。
   - メールを標準入力で渡して `llmfilter --json` を実行し、結果の JSON を読む。シェルは経由せず、引数を配列で渡す。
   - **終了コードは「迷惑メールなら 0、そうでなければ 1」なので、1 をエラーとして扱わない。**
   - llmfilter の改良を続けやすく、VPS での判定と同じコードなので比べやすい。
2. **Go に移植する（任意）。**
   - 第5章の MIME 解析を使い回せる。
   - 同じメールについて、`llmfilter --explain` が出すシグナルとプロンプトが一致することを確かめながら移す。
   - llmfilter の改良が落ち着いてからでよい。

### 認証情報
- **API キーをソースに直書きしない。**
  - 今の llmfilter は API キーを既定値として直書きしており、`/usr/local/bin` にあるため VPS の誰でも読める。この設計メモを作るときのやりとりにも、そのソースが貼られている。
  - **キーを作り直し**、環境変数（`LLMFILTER_KEY`）または Docker secrets で渡す。
  - 直書きの既定値を消すまで、llmfilter のソースをこのリポジトリに入れない。
- `~/.llmfilter/`（allowlist など）は判定コンテナにボリュームでマウントする。バックアップの対象にする。

### 失敗したとき
- API のタイムアウト・エラー：INBOX に残し、通知に「未判定」と付けて、あとで判定し直す。
  - 今の llmfilter は確率 0.0 として素通しする。Unbox では「未判定」として記録し、判定済みと区別する。
- 自宅側が止まっている間は判定も止まり、迷惑メールが INBOX に残る（SpamAssassin で Junk に振り分けられるものは除く）。Unbox が戻ったら未判定のものから順に判定する。

### 学習
- 「迷惑メール」ボタン → `Learning.Spam` へ移動。「迷惑メールではない」→ `Learning.Clean` へ移動。既存の cron が bsfilter と sa-learn で学習し、Junk / INBOX へ移す。
- Unbox は利用者の判定を記録する。llmfilter の allowlist / denylist への追加や、rules.txt の見直しの材料にする（後回しでよい）。
- （要確認）cron のスクリプトは `cur/` しか見ていない。IMAP で移動したメールが `new/` に置かれる場合は学習されないので、実機で確かめる。

### 移行
1. 段階3：**シャドーモード。** VPS の procmail はそのまま（llmfilter も動かす）。Unbox は INBOX の新着を判定して記録するだけにし、メールに付いている VPS 側の `X-Spam-Probability` と突き合わせる。
2. 一致を確かめたら（目安：2週間）、procmail から llmfilter と第2章の 9・10 の規則を外し、`X-Unbox-Trusted` の規則を足して、Unbox の振り分けを有効にする。
