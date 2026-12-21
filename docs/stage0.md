# 段階0の手順：VPS の準備と自宅へのミラー

SPEC 11章の段階0（専用の認証情報、mbsync によるミラー、IDLE での新着検知）を実際に行う手順。
終わると、段階1の評価（実データでの検索の受け入れ基準）と、段階2〜4の起動に進める。

- 作業する場所は **VPS（vps）** と **自宅のコンテナ（Docker が動くホスト）** の2つ。見出しに【VPS】【自宅】と書く。
- 「確認済み」は、Dovecot 2.4.5 の公式イメージと isync 1.5.1（同期用イメージ）を相手に、手元で同じ手順を通したもの。
  VPS は Dovecot 2.4.2 なので、【要確認】の箇所は VPS で確かめる。
- 既存の Roundcube と K-9 Mail はそのまま並行して動かす（SPEC 9章）。

## 完了条件（SPEC 11章）

- [ ] Junk を含む全フォルダが自宅のミラーにあり、件数が VPS と一致する
- [ ] INBOX の新着が数秒でミラーと索引に反映される
- [ ] 専用のパスワードが、自宅の固定IP以外からは使えない

---

## 1. 事前に確かめること

### 1-1.【VPS】メールの量と転送量

```sh
du -sh ~/Maildir ~/Maildir/.Junk
doveadm mailbox status -u alice messages '*'
```

初回の同期では `~/Maildir` の全量（Junk を含む）を自宅へ送る。VPS の月間転送量の上限に収まるか確かめる。
収まらなければ、Junk を後回しにする（4-2 の方法）。

### 1-2.【自宅】TLS 証明書の名前

Postfix の証明書は `mail.example.net`（`/etc/letsencrypt/live/mail.example.net/`）。
接続先のホスト名が証明書の名前（SAN）に入っていないと、mbsync も操作サービスも証明書の検証で失敗する。

```sh
for p in 993 465 587; do
  echo "== $p"
  if [ $p = 587 ]; then opt="-starttls smtp"; else opt=""; fi
  openssl s_client -connect mail.example.net:$p -servername mail.example.net $opt </dev/null 2>/dev/null \
    | openssl x509 -noout -subject -ext subjectAltName
done
```

設定例（`deploy/`）は接続先を `mail.example.net` にしてある。SAN に `vps.example.net` しかなければ、設定のホスト名をそちらに変える。

### 1-3.【VPS】送信（SMTP submission）のポート

```sh
postconf -M | grep -E '^(submission|smtps)'
```

- `smtps`（465）があれば `UNBOX_SMTP_ADDR=mail.example.net:465`、`UNBOX_SMTP_SECURITY=tls`。
- `submission`（587）だけなら `:587` と `starttls`。

> vps の結果（2026-12-20）：`submission` だけ。設定例は `:587`・`starttls` にしてある。
> 1-2 で 465 の証明書が取れない（`Could not find certificate`）のはこのため。

Postfix の SMTP AUTH は Dovecot の認証を使っている（`smtpd_sasl_type = dovecot`）ので、2章で作る専用のパスワードは送信にも使え、IP の制限も同じようにかかる。

### 1-4.【VPS】同時接続の上限

```sh
doveconf -n | grep -i userip
```

既定は 10（同じユーザー・同じ IP）。Unbox が使うのは、IDLE の常時接続 1本と、同期・操作のときに一時的に 1〜2本。
自宅から Roundcube や K-9 も同じ IP で使っているなら、その分も足して上限に収まるか確かめる。
何も表示されなければ既定のまま（10本）。

### 1-5.【自宅】外向きの IP

```sh
curl -s https://ifconfig.me; echo
```

自宅のコンテナから出ていくときの IP。2章の `allow_nets` にはこの値を入れる（固定IPと一致することを確かめる）。
コンテナの中から確かめるなら `docker run --rm curlimages/curl -s https://ifconfig.me`。

### 1-6. フォルダの構成で気をつけること

`INBOX.Sent` のように INBOX の下にあるフォルダは、ミラーでは `INBOX/Sent`（`/data/mail/INBOX/Sent/`）になる。
フォルダ1つの同期は `vps:INBOX/Sent`。

> 確認済み（Dovecot 2.4.5・isync 1.5.1）：`INBOX.Sent`・`INBOX.Draft`・`INBOX.PreSent`・日本語名のフォルダを同期し、
> 索引でもそれぞれ別のフォルダとして見えた。

送信済み・ゴミ箱に当たるフォルダが複数ある（`Sent`・`INBOX.Sent`・`送信済み`・`Sent Messages`、`Trash`・`ゴミ箱`）。
Unbox が使うものを `UNBOX_SENT_FOLDER`・`UNBOX_TRASH_FOLDER`（IMAP の名前）で決める（4-1）。

---

## 2.【VPS】Unbox 専用のパスワードを足す

既存のログイン（Roundcube・K-9 が使うパスワード）はそのまま残し、**自宅の固定IPからだけ使える2つめのパスワード** を足す。
Dovecot は passdb を上から順に試し、失敗したら次に進む（`result_failure` の既定は `continue`）ので、既存の passdb の後ろに足すだけでよい。

> 確認済み（Dovecot 2.4.5）：下の書き方で、既存のパスワードと専用のパスワードの両方でログインでき、
> `allow_nets` の外の IP からは専用のパスワードだけが拒否される。

### 2-1. パスワードを作る

```sh
umask 077
openssl rand -base64 33 | tr -d '/+=' > ~/unbox-imap-password   # 自宅の secrets/imap_password に写す（4-1）
wc -c ~/unbox-imap-password    # 45 前後なら良い。中身は画面に出さない
```

パスワードはシェルの履歴や画面に残らないよう、いつもファイルから読む。

### 2-2. passwd-file を作る

エディタで貼り付けると、文字が欠けたり余計な文字が入ったりしやすい。コマンドで1行を組み立てて書く。
`203.0.113.10` は 1-5 で確かめた自宅の固定IPに置き換える。

```sh
sudo install -m 640 -o root -g dovecot /dev/null /etc/dovecot/unbox.passwd
h=$(sudo doveadm pw -s SHA512-CRYPT -p "$(cat ~/unbox-imap-password)")
printf 'alice:%s::::::allow_nets=%s/32\n' "$h" 203.0.113.10 | sudo tee /etc/dovecot/unbox.passwd >/dev/null
unset h
```

できあがる行の形（ハッシュのあとにコロンが6つ。間の5つ（uid・gid・gecos・home・shell）は空で、8つめが追加フィールド）：

```
alice:{SHA512-CRYPT}$6$....::::::allow_nets=203.0.113.10/32
```

確かめる：

```sh
sudo awk -F: '{print NF": "$1" / "$NF}' /etc/dovecot/unbox.passwd   # → 8: alice / allow_nets=203.0.113.10/32
sudo doveadm pw -t "$(sudo cut -d: -f2 /etc/dovecot/unbox.passwd)" -p "$(cat ~/unbox-imap-password)"   # → (verified)
```

### 2-3. passdb を足す

既存の passdb を確かめる：

```sh
sudo cp -a /etc/dovecot /etc/dovecot.bak-$(date +%F)
doveconf -n | grep -A6 '^passdb'
```

既存の passdb に `result_failure = return-fail` などが付いていて「失敗したら次に進まない」設定になっていないことを確かめる。
そのうえで、既存の passdb の**後ろ**に次を足す（例：`/etc/dovecot/conf.d/auth-unbox.conf.ext` を作り、既存の auth の設定から読み込む）：

```
passdb unbox {
  driver = passwd-file
  passwd_file_path = /etc/dovecot/unbox.passwd
}
```

userdb は既存のもの（システムのユーザー alice）をそのまま使う。

```sh
sudo doveconf -n > /dev/null && sudo doveadm reload
```

### 2-4. 確かめる

```sh
# 自宅の IP からなら成功する
sudo doveadm auth test -x rip=203.0.113.10 alice "$(cat ~/unbox-imap-password)"
# ほかの IP からは失敗する
sudo doveadm auth test -x rip=192.0.2.1 alice "$(cat ~/unbox-imap-password)"
# 既存のパスワードは今までどおり（Roundcube・K-9 で実際にログインしてもよい）
sudo doveadm auth test alice
```

1つめが `auth succeeded`、2つめが `auth failed` になれば完了。確かめたら `~/unbox-imap-password` は自宅へ写して消す。

### 戻し方

足した passdb の行を消して `doveadm reload`。`/etc/dovecot.bak-*` から戻してもよい。

---

## 3.【VPS】ほかに変えるもの

段階0では **procmail・llmfilter・cron は変えない**（迷惑メールの振り分けを Unbox に移すのは段階3のシャドーモードの後。SPEC 14章）。

任意で、先にやっておくと後が楽になるもの：

- **許可した差出人の印**（SPEC 14章）。procmail の最初に「外から来た `X-Unbox-Trusted` を消す」規則を足し、
  許可した差出人の規則（INBOX に入れるもの）では配送の前に `X-Unbox-Trusted` を付ける。
  シャドーモードの判定がこのメールを飛ばすようになり、API の呼び出しが減る。段階3の作業でまとめて行ってもよい。
  書き方は 3-1。
- **FTS（fts-flatcurve）の撤去**（SPEC 1章）。済んでいなければ。

### 3-1. 許可した差出人の印の書き方（procmail）

**先頭**（`LOGFILE=…` の直後、llmfilter より前）に、外から来た印を消す規則を足す。
`formail -I` にヘッダ名だけを渡すと、同じ名前のヘッダがすべて消える。

```procmail
# 外から来た X-Unbox-Trusted は信用しない。印は下の規則だけが付ける（Unbox SPEC 14章）
:0 fhw
| formail -I "X-Unbox-Trusted:"
```

**INBOX に入れる規則**は、配送（`./`）を `{ … }` で包み、その中で印を付けてから配送する。

```procmail
# 許可した差出人（From）
:0
* ^From:.*(sender1@example.com|@example.org)
{
  :0 fhw
  | formail -I "X-Unbox-Trusted: from"

  :0
  ./
}

# DMARC pass かつ許可したドメイン
:0
* ^Authentication-Results:.*dmarc=pass.*header.from=(example.com|example.net)
{
  :0 fhw
  | formail -I "X-Unbox-Trusted: dmarc"

  :0
  ./
}
```

- 印の値（`from`、`dmarc` など）は規則の名前にする。判定の記録に `trusted: dmarc` のように残るので、規則ごとに数えられる。
- `f` と `w` の組み合わせでは、`formail` が失敗してもメールは元のまま次の行に進む。印が付かないだけで、INBOX には配送される。
- 印を付けるのは差出人で決まる規則だけにする。件名だけで INBOX に入れる規則は、件名を誰でも書けるので、判定の対象に残す。
- From だけを見る規則は、差出人を偽ったメールにも当たる。ただ、これらの規則は今も迷惑メールの振り分けより前で配送しているので、
  判定を飛ばしても今より甘くはならない。偽装を防ぐなら、DMARC の規則の形（`Authentication-Results` で見る）に寄せる。
- Unbox 側は既定（`UNBOX_TRUSTED_HEADER=X-Unbox-Trusted`）のままでよい。

**本番の前に試す。** llmfilter を除いたコピーを、一時的な Maildir に配送させる。

```sh
mkdir -p ~/rctest
sed -e 's#^MAILDIR=.*#MAILDIR=$HOME/rctest/#' \
    -e 's#^LOGFILE=.*#LOGFILE=$HOME/rctest/log#' \
    -e '/^:0fw$/,/^|llmfilter/d' ~/.procmailrc.new > ~/rctest/rc     # 変更した版を ~/.procmailrc.new に作っておく

# (a) DMARC の規則に当たる既存のメール → 印が付く（example.com は規則のドメインに置き換える）
f=$(grep -l -m1 'dmarc=pass.*header.from=example.com' ~/Maildir/cur/* | head -1)
procmail -m ~/rctest/rc < "$f"

# (b) 偽の印を付けた、どの規則にも当たらないメール → 印が消える
printf 'X-Unbox-Trusted: forged\nFrom: x@example.invalid\nSubject: t\nDKIM-Signature: x\n\nbody\n' \
  | procmail -m ~/rctest/rc

grep -r '^X-Unbox-Trusted' ~/rctest/new ~/rctest/cur 2>/dev/null   # → (a) の X-Unbox-Trusted: dmarc の1行だけ
```

`sed` の3つめの式は、llmfilter の規則が `:0fw` と `|llmfilter …` の2行で書かれている前提。形が違えば合わせる。

結果が良ければ、差し替えて片付ける。procmail は配送のたびに読み直すので、再起動は要らない。

```sh
cp -a ~/.procmailrc ~/.procmailrc.bak-$(date +%F)
mv ~/.procmailrc.new ~/.procmailrc
rm -r ~/rctest
```

戻すときは、`.bak-…` を `~/.procmailrc` に戻す。

---

## 4.【自宅】準備

### 4-1. リポジトリ・秘密値・設定

```sh
git clone https://github.com/keke-p/unbox.git /srv/unbox && cd /srv/unbox
alias dc='docker compose -f deploy/compose.yaml --project-directory .'

cp deploy/unbox.env.example unbox.env          # 値を埋める（下の表）
mkdir -m 700 secrets
mkdir -m 755 config
cp deploy/mbsyncrc.example config/mbsyncrc      # Host を 1-2 の結果に合わせる
cp deploy/goimapnotify.yaml.example config/goimapnotify.yaml
```

秘密値（コンテナは UID 65532 で動くので、その UID だけが読めるようにする）：

```sh
(umask 077; ssh vps cat unbox-imap-password > secrets/imap_password)            # 2-1 のパスワード（貼り付けずに直接写す）
wc -c secrets/imap_password                                                       # VPS の wc -c と同じ数になること
openssl rand -hex 32 > secrets/ops_token                                         # Web UI と操作サービスの共有トークン
touch secrets/ntfy_token secrets/llmfilter_key                                    # 段階3・4で埋める。今は空でよい
sudo chown 65532:65532 secrets/* config/*
sudo chmod 400 secrets/* && sudo chmod 444 config/*
# secrets/ はディレクトリごと 700 のままでよい（ファイル単位でコンテナに渡すため）。config/ はディレクトリごと渡すので 755
```

写したら、VPS 側のファイルは消してよい（`shred -u ~/unbox-imap-password`）。なくしたら 2-1・2-2 で作り直す。

`unbox.env` で最低限決める値：

| 変数 | 値 |
|---|---|
| `UNBOX_INDEX_EXCLUDE` | 空（Junk も索引する。SPEC 2章） |
| `UNBOX_SEARCH_EXCLUDE` | `Junk,Junk-prob,Trash,ゴミ箱` |
| `UNBOX_SPAM_HEADERS` | `X-Spam-Status=yes,X-Spam-Flag=yes` |
| `UNBOX_IMAP_ADDR` / `UNBOX_SMTP_ADDR` / `UNBOX_SMTP_SECURITY` | 1-2・1-3 の結果 |
| `UNBOX_BASE_URL` | 段階2で自宅の Traefik から公開する URL（例 `https://unbox.example.net`。VPS の `mail.example.net` とは別のホスト名）。パスキーはこの名前に結び付くので、後から変えると登録し直しになる |

外部ネットワーク（Compose が存在を前提にしている）：

```sh
docker network inspect ntfy >/dev/null 2>&1 || docker network create ntfy   # 共有の ntfy（段階4）。先に作っておく
```

Traefik は `network_mode: host` で動かす前提。Traefik はホストからコンテナの IP に直接つなぐので、Traefik と共有するネットワークは要らない。
Web UI は Compose が作る専用のネットワーク `unbox-proxy` で受け、ラベル `traefik.docker.network=unbox-proxy` で Traefik にそれを使わせる。
`deploy/compose.yaml` の Web UI のラベルのうち、次の3つは自宅の Traefik の設定に合わせる。

- ホスト名（`Host(...)`）：`UNBOX_BASE_URL` と同じ
- エントリポイント（`websecure`）
- 証明書リゾルバ（`myresolver`）

> 確認済み（Traefik v3.7、host モード）：Web UI が `unbox-proxy` と内部ネットワークの両方に載っていても、Traefik は `unbox-proxy` 経由でつながる。

### 4-2. mbsync の設定

`config/mbsyncrc` は設定例のままでよい（確認済み：isync 1.5.1 でそのまま通る）。決めておくこと：

- `Expunge Near`：VPS で消したメールをミラーからも消す。ミラーに残したいなら外す（SPEC 13章の未決 1。迷ったら今のままでよい）。
- Junk を後回しにしたいとき（1-1）：最初は `Patterns * !Junk` で同期し、夜間に `Patterns *` に戻してもう一度同期する。

isync 1.5.1 での振る舞い（確認済み）：

- ファイル名に `,U=<uid>` が入る（例 `1797768302.1_1.host,U=1:2,`）。操作サービスはこの UID と Message-ID で VPS のメールを特定する。
- 入れ子のフォルダはディレクトリになる（`Magazine.Sexy` → `Magazine/Sexy`）。日本語のフォルダ名は UTF-8 のまま（`送信済み`）。
- フォルダだけの同期は `mbsync vps:Magazine/Sexy` のように**ローカルのパス**で書く（`vps:Magazine.Sexy` は失敗する）。`UNBOX_SYNC_COMMAND` の `{folder}` はこの形になる。
- 暗号化なしの接続ではパスワードを送らない（本番は TLS なので問題ない）。

### 4-3. イメージを作る

```sh
dc build web sync
```

---

## 5.【自宅】初回の同期（夜間に）

```sh
dc run --rm --entrypoint mbsync sync -c /config/mbsyncrc -V vps
```

- 接続は1本。途中で止まっても、もう一度実行すれば続きから同期する（`SyncState *`）。
- 時間がかかるので `tmux` などの中で実行する。進み具合は別の端末で：
  ```sh
  dc run --rm --entrypoint sh sync -c 'find /data/mail -type f | wc -l'
  ```

### 5-1. 確かめる

```sh
# フォルダごとの件数（cur と new の合計）
dc run --rm --entrypoint sh sync -c \
  'find /data/mail -type d -name cur | sort | while IFS= read -r c; do d=${c%/cur}; echo "$(find "$d/cur" "$d/new" -type f | wc -l) ${d#/data/mail/}"; done'
# ファイル名に ,U= が入っているか
dc run --rm --entrypoint sh sync -c 'ls /data/mail/INBOX/cur | head -3'
```

【VPS】の `doveadm mailbox status -u alice messages '*'`（1-1）と件数を比べる。フォルダ名は `.` が `/` に変わっている。

フォルダだけの同期が通ることも確かめる（操作サービスが使う形）：

```sh
dc run --rm --entrypoint mbsync sync -c /config/mbsyncrc -q vps:INBOX && echo ok
dc run --rm --entrypoint mbsync sync -c /config/mbsyncrc -q 'vps:Magazine/Sexy' && echo ok
```

---

## 6.【自宅】索引と評価（段階1の完了確認）

```sh
dc run --rm web index          # 初回は数分〜十数分
dc run --rm web stats
dc run --rm -v "$PWD/testdata:/testdata:ro" web eval /testdata/baseline.tsv
```

- 基準件数を下回らず、各検索が1秒以内なら段階1は完了。
- 下回ったら原因を分類する。`-max 0` なら分類ごとの件数だけを出す（例を出すとメールの一部が出るので、手元で見るだけにする）：
  ```sh
  dc run --rm web diag -max 0 -field body 請求書
  ```
- 分類の読み方：
  - 「索引にあるのに当たらない」「解析し直しても見つからない」は Unbox の不具合。`-max 5` で例を見て直す。
  - 「HTML のタグ・属性・URL・スタイルの中だけ」「ヘッダにある」は正しく除外したもの。足りない件数がこの件数で説明できれば合格とする。
    Dovecot の全件走査は HTML をタグごと検索するので、URL やハッシュの中の `abc` なども数えている。
  - 画像の `alt` 属性の文字は本文として索引する（2026-12 の評価で、円・お知らせの取りこぼしの大半が `alt` の中だった）。
- 索引の作り方（本文の取り出し方など）を変えた版に上げたときは、`dc run --rm web reindex` で作り直す。
- 結果（件数・時間・DB の大きさ）を README の「実データでの評価」に書き残す。

---

## 7.【自宅】同期を常駐させる

```sh
dc up -d sync
dc logs -f sync
```

`sync` は goimapnotify（INBOX の IDLE）と、15分ごとの全フォルダの同期（`SYNC_INTERVAL`）を動かす。

### 7-1. 新着の反映を確かめる

1. スマホなどから自分宛てにメールを送る。
2. `dc logs -f sync` に goimapnotify の反応が出て、数秒で同期と索引が走る。
3. 届いたことを確かめる：
   ```sh
   dc run --rm web search -n 3 "after:$(date +%F)"
   ```

goimapnotify の設定の書式（`passwordCMD`、`boxes`、`onNewMail`）は版によって違うことがある【要確認】。
動かなければ `dc run --rm --entrypoint goimapnotify sync -conf /config/goimapnotify.yaml` を前面で動かしてエラーを見る。

### 戻し方

`dc down`（**`-v` を付けない**。付けるとミラーと索引のボリュームが消える）。VPS 側は2章の「戻し方」。

---

## 8. このあと（段階2〜4を動かす順）

| 段階 | やること |
|---|---|
| 2 | `dc up -d web` → `dc exec web unbox passkey enroll -name phone` の URL をスマホで開いて登録。PC・予備のキーも登録しておく。Traefik 経由で開けること、通知のタップで開くときにログイン画面にならないか（SPEC 7章の要検証）を確かめる |
| 3 | `dc up -d ops` → 既読・移動・削除・送信を1通ずつ試す。llmfilter の API キーを作り直して `secrets/llmfilter_key` に入れ、直書きの既定値を消した llmfilter を `llmfilter/` に置いて `dc up -d judge`。2週間ほど `dc exec judge unbox judge report` で突き合わせる |
| 4 | 共有の ntfy を立てたら（apppt 側の作業）、`unbox`・`owner` のユーザーを作り、トークンを `secrets/ntfy_token` に入れて `dc up -d notify` → `dc exec notify unbox notify test` |

バックアップの対象（作り直せないもの）：`state`（パスキー）、`judge`（判定の記録）、`notify`（通知の記録）の各ボリューム、`unbox.env`、`secrets/`、`config/`。
`mail`（ミラー）と `index`（索引）は VPS から作り直せる。
