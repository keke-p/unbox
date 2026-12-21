# 段階3の手順：操作・送信と、迷惑メールの判定（シャドーモード）

SPEC 11章の段階3を実機で動かす手順。終わると、Roundcube を開かずに日常の操作（既読・移動・削除・迷惑メール・返信・送信）ができ、
迷惑メールの判定を Unbox 側でも並行して動かして、VPS の判定と突き合わせ始めた状態になる。

- 前提：段階0（ミラー・同期の常駐）と段階2（Web UI・パスキー）が済んでいる。
- ここで初めて **Unbox から VPS に書き込む**（フラグ・移動・削除・送信）。最初は自分宛てのテスト用のメールで試す。
- 作業場所の書き方と `dc` の別名は [stage0.md](stage0.md) と同じ。Roundcube と K-9 は引き続き並行して動かしてよい。

## 完了条件（SPEC 11章）

- [ ] 既読・未読、フラグ、移動、削除、迷惑メール / 迷惑メールではない が Unbox から行え、VPS（Roundcube など）にも反映される
- [ ] 返信・新規作成で送ったメールが届き、送信済みフォルダに残る
- [ ] 判定がシャドーモードで動き、`judge report` で VPS 側と突き合わせられる

---

## 1. 操作サービス（ops）

### 1-1.【自宅】設定を決める

`unbox.env` の段階3の欄を埋める（値はすべて IMAP の名前。区切りは `.`）：

| 変数 | 決め方 |
|---|---|
| `UNBOX_SENT_FOLDER` | 送信済みを保存するフォルダ。Roundcube の `sent_mbox` に合わせると、移行の前後で送信済みが分かれない |
| `UNBOX_TRASH_FOLDER` | 削除したメールの移動先。Roundcube の `trash_mbox` に合わせる |
| `UNBOX_SPAM_FOLDER` / `UNBOX_HAM_FOLDER` | `Learning.Spam` / `Learning.Clean` のまま（翌日 0:05 の cron が学習して Junk / INBOX に移す） |
| `UNBOX_IDENTITIES` | 差出人として使うアドレス。`名前 <アドレス>` をカンマ区切りで。先頭が既定。返信では元のメールの宛先に入っている方を選ぶ |
| `UNBOX_SMTP_ADDR` / `UNBOX_SMTP_SECURITY` | `:587` と `starttls`（stage0.md の 1-3） |

送信も段階0で作った専用のパスワード（`secrets/imap_password`）で認証する。Postfix の SMTP AUTH は Dovecot に問い合わせるので、自宅の IP からだけ通る。

Roundcube の設定は VPS で確かめる（場所は入れ方によって違う）：

```sh
sudo grep -rE "'(sent|trash)_mbox'" /etc/roundcube/ /var/lib/roundcube/config/ 2>/dev/null
```

### 1-2.【自宅】起動する

```sh
dc up -d ops
dc up -d web            # unbox.env を変えたので Web UI も作り直す
dc logs ops | tail
```

Web UI はもともと `UNBOX_OPS_URL=http://ops:8081` で操作サービスを呼ぶ設定になっている。操作サービスが動くと、メールの画面に操作のボタンと「作成」が使えるようになる。

### 1-3. 1つずつ試す

自分宛てにテスト用のメールを1〜2通送っておき、それで試す。各操作のあと、Roundcube（または K-9）で VPS 側にも反映されたかを見る。

| 操作 | 確かめること |
|---|---|
| 開く | 既読になる（`UNBOX_MARK_READ_ON_OPEN=1`）。Roundcube でも既読 |
| 未読にする・フラグ | Roundcube でも同じ状態になる |
| 移動 | 例：`Importants` に移して、また INBOX に戻す。一覧がすぐ更新される |
| 削除 | ゴミ箱（`UNBOX_TRASH_FOLDER`）に移る。ゴミ箱の中でもう一度削除すると完全に消える |
| 迷惑メールではない | `Learning.Clean` に移る。翌日 0:05 の cron で正常として学習され、INBOX に戻る（テスト用のメールなら害はない） |
| 迷惑メール | **テスト用のメールでは試さない**（翌日の cron で迷惑メールとして学習される）。Junk にある本物の迷惑メールで試す。`Learning.Spam` に移り、cron で学習されて Junk に戻る |
| 新規作成・送信 | 自分の別のアドレス（または自分宛て）に送る。届くこと、送信済みに残ること、差出人が `UNBOX_IDENTITIES` の先頭になることを確かめる |
| 返信 | 元のメールに返信済みの印が付く（Roundcube の一覧の矢印）。件名に `Re:`、引用が入る |
| 転送 | 本文が引用され、元のメールの添付ファイルも付いて送れる |

うまくいかないとき：

- 画面には決まった文言だけが出る。詳しい理由は `dc logs ops` と `dc logs web` を見る（メールの中身はログに出ない）。
- 「見つからない」：VPS 側で先に動かされたか消されたメール。操作は何もしていない（別のメールを消さないための安全策）。同期を待ってから開き直す。
- 送信で認証に失敗する：VPS の `/var/log/mail.log` で `SASL` の行を見る。`allow_nets` の IP と、自宅の外向きの IP が変わっていないか。

---

## 2. 迷惑メールの判定（judge、シャドーモード）

判定は **記録するだけで、メールは動かさない**。VPS の procmail と llmfilter はそのまま動かし、Unbox の判定と VPS の判定（メールに付いた `X-Spam-Probability`）を2週間ほど突き合わせる（SPEC 14章）。

### 2-1. API キーを取り替える（VPS の llmfilter も含めて）

今のキーは llmfilter のソースに既定値として書かれている。新しいキーに替え、ソースからは既定値を消す。
**VPS の procmail が呼ぶ llmfilter も、このキーで動いている** ので、順番を守らないと VPS の判定が止まる。

1. LiteLLM（llmgw）で新しいキーを **2本** 作る：VPS 用と Unbox 用。別にしておくと、片方だけを無効にでき、使った量も分けて見られる。
2. 【VPS】llmfilter がファイルからキーを読むようにする：

   ```sh
   umask 077
   editor ~/.llmfilter/key            # VPS 用のキーを1行で
   chmod 600 ~/.llmfilter/key
   ```

   `~/.procmailrc` の先頭近く（llmfilter を呼ぶ規則より前）に足す。procmail の変数は子プロセスに環境変数として渡る：

   ```procmail
   LLMFILTER_KEY=`cat $HOME/.llmfilter/key`
   ```

3. 【VPS】自分宛てにメールを送り、`X-Spam-Probability` と `X-Spam-Reason` が付いて届くことを確かめる
   （キーが通らなければ llmfilter はエラーになり、ヘッダが付かない）。
4. llmfilter のソースから既定値を消す。VPS の `/usr/local/bin/llmfilter` と、自宅に置く写しの両方：

   ```python
   API_KEY     = os.environ.get("LLMFILTER_KEY", "")
   ```

   消したら 3 をもう一度確かめる。
5. LiteLLM で **古いキーを無効にする**。

### 2-2.【自宅】llmfilter を置く

```sh
mkdir -p llmfilter/conf
scp vps:/usr/local/bin/llmfilter llmfilter/llmfilter         # 既定値を消した版
rsync -a --exclude key vps:.llmfilter/ llmfilter/conf/          # 設定（allowlist など）。key は写さない
grep -n 'LLMFILTER_KEY' llmfilter/llmfilter                    # 既定値が "" になっていること
(umask 077; editor secrets/llmfilter_key)                       # Unbox 用のキーを1行で
sudo chown -R 65532:65532 llmfilter secrets/llmfilter_key
sudo chmod 400 secrets/llmfilter_key
```

`llmfilter/` はリポジトリに入らない（`.gitignore`）。`~/.llmfilter/` の設定ファイルの名前が上と違えば合わせる。

`unbox.env` に、llmfilter の設定を足す（llmfilter のソースの既定値のうち、ホスト名を含むものを環境変数で明示する）：

```sh
LLMFILTER_API=https://llmgw.example.net/...     # VPS の llmfilter が使っている API の URL と同じ
LLMFILTER_AUTHSERV=vps.example.net              # 自 MX の authserv-id（Authentication-Results の先頭）
# シャドーモードでは、VPS が迷惑メールに振り分けた側も判定して、一致率を両側で測る
UNBOX_JUDGE_FOLDERS=INBOX,Learning/Spam,Junk-prob
```

- `UNBOX_JUDGE_FOLDERS` はローカルのフォルダ名（`/` 区切り）。`Learning/Spam` は翌日 0:05 に cron が Junk へ移すが、判定は 15 秒ごとなので、その前に判定される。
- シャドーモードの間は、VPS と Unbox の両方が API を呼ぶ（ただし Unbox は、`X-Unbox-Trusted` の付いたメールと、ML・Magazine などのフォルダは判定しない）。

### 2-3.【自宅】API に届くか確かめる

LLM API は同じ Docker のホストで Traefik の後ろにある。判定のコンテナから公開のホスト名で届くか、1通だけ判定させて確かめる：

```sh
dc build judge
f=$(dc run --rm -T --entrypoint sh judge -c 'ls /data/mail/INBOX/cur | tail -1')
dc run --rm -T --entrypoint sh judge -c \
  "LLMFILTER_KEY=\$(cat /run/secrets/llmfilter_key) python3 /opt/llmfilter/llmfilter --json < '/data/mail/INBOX/cur/$f'; echo exit=\$?"
```

- JSON（`probability` など）が出て `exit=0`（迷惑メール）か `exit=1`（迷惑メールではない）なら良い。
- `"error": true` やタイムアウトなら、コンテナから API のホスト名に届いていない。家のルーターが自分の公開 IP への折り返し（ヘアピン）を通さないと起きる。
  その場合は、ホストの Traefik に直接向ける。`deploy/compose.yaml` の judge に次を足す（ホスト名は `LLMFILTER_API` のもの）：

  ```yaml
      extra_hosts:
        - "llmgw.example.net:host-gateway"
  ```

### 2-4.【自宅】起動して見守る

```sh
dc up -d judge
dc logs judge | tail          # judge (shadow mode) started: folders=[...] since=...
```

- 起動した時刻より前に届いたメールは判定しない（初回の同期分で API を大量に呼ばない）。
- 数日おきに突き合わせる：

  ```sh
  dc exec judge unbox judge report
  ```

  判定の件数（完了・失敗・対象外）、VPS 側との振り分け先の一致率、確率の差の最大が出る。
  Web UI のメールの画面にも、そのメールの判定（Unbox と VPS の両方）が出る。
- 失敗（API のエラー）は「未判定」として残り、3回まで再試行する。失敗が続くなら 2-3 に戻る。

### 2-5. 2週間後の判断

一致率が十分なら（目安：振り分け先の不一致が、確率が境目（0.5・0.6）に近いものだけ）、SPEC 14章の次の段に進む：
procmail から llmfilter と迷惑メールの確率の規則（`Learning.Spam`・`Junk-prob` へ振り分けるもの）を外し、Unbox の振り分けを有効にする。
この切り替えは別の作業として行う（Unbox 側の実装も、そのときに足す）。

あわせて、[stage0.md](stage0.md) の 3-1（許可した差出人の印 `X-Unbox-Trusted`）を済ませておくと、判定の対象が「規則に当たらずに INBOX に来たもの」に絞られる。

---

## 3. バックアップに足すもの

- `judge` ボリューム（判定の記録。作り直せない）
- `llmfilter/`（llmfilter の写しと設定）、`secrets/llmfilter_key`

## 戻し方

```sh
dc stop judge ops        # 判定と操作を止める。Web UI は読み取り専用で動き続ける（操作のボタンは失敗する）
```

VPS 側は何も変えていない（2-1 のキーの取り替えを除く）。Roundcube で操作すれば今までどおり。
