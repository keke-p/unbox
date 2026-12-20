# Unbox

個人用の IMAP Web メールクライアント。Roundcube の置き換え。設計は [SPEC.md](SPEC.md)。

## 進み具合

| 段階 | 内容 | 状態 |
|---|---|---|
| 0 | 専用の認証情報、mbsync ミラー、IDLE 検知 | 設定例のみ（[deploy/](deploy/)）。VPS での作業と実機検証が必要 |
| 1 | 索引器・検索 CLI・評価ツール | **実装済み**。合成データで受け入れ基準を満たす。実データでの評価は未実施 |
| 2〜5 | Web UI、操作、通知 | 未着手 |

## 使い方

```sh
go build -o bin/unbox ./cmd/unbox

export UNBOX_MAILDIR=/data/mail UNBOX_DB=/data/index/unbox.db
export UNBOX_INDEX_EXCLUDE=Junk UNBOX_SEARCH_EXCLUDE=Junk,Trash,ゴミ箱

bin/unbox index                 # Maildir と索引を同期（冪等。何度実行してもよい）
bin/unbox index -folder INBOX   # 1フォルダだけ（IDLE で新着を受けたとき）
bin/unbox reindex               # 全件から作り直す（正規化の設定を変えたとき）
bin/unbox search '請求書 after:2025-01-01'
bin/unbox eval testdata/baseline.tsv
bin/unbox diag -field body 請求書
```

設定はすべて環境変数。一覧は [deploy/unbox.env.example](deploy/unbox.env.example)。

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

## 構成

```
cmd/unbox/            CLI（サブコマンド）
internal/charset/     文字コードの変換と推定（Shift_JIS は CP932 として扱う）
internal/mailparse/   ヘッダ・RFC 2047・MIME・HTML→テキスト（壊れたメールでも取れるだけ取る）
internal/normalize/   正規化（索引と検索で同じものを使う）
internal/maildir/     Maildir の走査、ファイル名からキー・フラグ・UID、修正UTF-7
internal/index/       SQLite の索引（同期・検索・クエリ構文）
internal/eval/        受け入れ基準の評価
internal/diag/        取りこぼしの診断
internal/testcorpus/  テスト用の合成メール
deploy/               mbsync / goimapnotify / 環境変数の設定例
```

依存は `modernc.org/sqlite`（cgo 不要）、`golang.org/x/text`、`golang.org/x/net/html` のみ。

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

## 未決事項（SPEC 13章）

段階1の範囲ではどれも決めずに進められた。段階0・2に入る前に決めたい。

1. Junk を同期するか（設定例では同期しない。索引は `UNBOX_INDEX_EXCLUDE` でも外せる）
2. 削除の扱い（設定例は `Expunge Near`）
3. 迷惑メールの学習フロー
4. Web メールの認証方式（パスキー / TOTP）と、Traefik の前段の認証方式
5. フロントエンドの方針（サーバー側レンダリング中心か SPA か）
6. 同期を mbsync で始めることの是非
7. llmfilter が付けるヘッダの名前と値（`UNBOX_SPAM_HEADERS` に入れる）
