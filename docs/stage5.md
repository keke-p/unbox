# 段階5の手順：Roundcube の停止

SPEC 11章の段階5の手順。終わると、日常のメールは Unbox だけで扱い、Roundcube のコンテナは止まっている。
しばらく様子を見てから、Roundcube のコンテナとデータを片付ける。

- 前提：段階0〜4が済んでいる（同期・検索・Web UI・操作と送信・通知）。
- Roundcube は Unbox と同じ Docker ホストで、コンテナとして動いている。止めるのはそのコンテナ（と、それだけが使う DB のコンテナ）だけ。
  VPS（Dovecot・Postfix・procmail・cron の学習）には触れない。
- 迷惑メールの振り分けを Unbox に移す件（SPEC 14章の「移行」の2）は、この段階とは別に進める。判定のシャドーモードの突き合わせは段階3の 2-5。
- 作業場所の書き方と `dc` の別名は [stage0.md](stage0.md) と同じ。この手順の【Docker ホスト】は Unbox を動かしているマシン。

## 完了条件（SPEC 9章・11章）

- [ ] 2週間ほど Roundcube を開かずに過ごし、閲覧・検索・返信・迷惑メール判定で困ることがない（スマホと PC の両方で）
- [ ] Roundcube から持ち出すもの（連絡先など）を自宅に残した
- [ ] Roundcube のコンテナが止まり、その URL が開けない。ホストを再起動しても上がってこない
- [ ] （様子を見たあと）Roundcube のコンテナ・ボリューム・イメージを片付けた

---

## 1. Unbox だけで過ごす（目安2週間）

Roundcube を開かずに、日常のメールを Unbox だけで扱う。K-9 は今までどおり残してよい（6章）。
判定のシャドーモードの観察期間と重なってかまわない。

スマホと PC の両方で、次をひととおり試す（段階2の実データでの確認もこれで兼ねる）：

| 試すこと | 見るところ |
|---|---|
| 一覧 | INBOX と、よく使うフォルダ・Junk が開ける。件名・差出人が化けない |
| 検索 | 日本語の部分一致、表記ゆれ（全角・半角、カタカナ・ひらがな）、古いメール。1秒以内に返る |
| 表示 | HTML メール、添付ファイルのダウンロード、`cid:` の画像。外部画像は出ず、「画像を表示」を押したときだけ出る |
| 返信・転送・新規 | 宛先・件名・引用が正しい。送信済みフォルダに残り、相手に届く |
| 迷惑メール / 迷惑メールではない | `Learning/Spam`・`Learning/Clean` に移り、cron の学習のあと Junk / INBOX に移る |
| 通知 | 新着の通知が届き、タップで開く |

困ったことはメモしておく。Unbox にまだない機能は次のとおり（SPEC 6章で後回しにしたもの）。止める前に、なくて困るかを決める：

- 宛先の補完（アドレス帳がない。宛先は手で入力する）
- 署名の切り替え・下書きの自動保存・スレッド表示

## 2. Roundcube から持ち出すもの

Roundcube を外すと、Roundcube の DB にだけあるものが消える。メール本体と送信済み・ゴミ箱は IMAP にあるので消えない。

- **連絡先**：Roundcube の「連絡先」→ アドレス帳を選んで「エクスポート」（vCard）。
  自宅の、リポジトリの外に置く（アドレスの一覧は個人情報）。Unbox にはアドレス帳がないので、今は控えとして残すだけ。
- **差出人と署名**：Roundcube の「設定」→「識別情報」。Unbox の `UNBOX_IDENTITIES` に足りない差出人がないか見る。
  署名は Unbox にないので、必要なら控えておく。
- **振り分けのルール**：Roundcube の「設定」→「フィルター」（managesieve）を使っていたなら、その内容を控える。
  VPS の振り分けは procmail なので、たぶん何もない。【VPS】で確かめる：

  ```sh
  doveconf -n | grep -iE 'sieve' ; ls -a ~ | grep -i sieve
  ```

- **下書き**：IMAP の Drafts フォルダにあるので消えない（Unbox では読むだけ）。書きかけを残しているなら、Roundcube で送るか、Unbox で書き直す。

## 3.【Docker ホスト】Roundcube の構成を調べる

```sh
# Roundcube と、その DB らしいコンテナ
docker ps -a --format '{{.Names}}\t{{.Image}}\t{{.Status}}' | grep -iE 'roundcube|maria|mysql|postgres'

# Compose のディレクトリとプロジェクト名（<名前> は上で出たコンテナ名）
docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}  {{index .Config.Labels "com.docker.compose.project"}}' <名前>

# 再起動の方針（always だと、止めても Docker の再起動で上がってくる）
docker inspect -f '{{.HostConfig.RestartPolicy.Name}}' <名前>

# データの置き場所（ボリュームかバインドマウントか）
docker inspect -f '{{range .Mounts}}{{.Type}}  {{.Name}}{{.Source}} -> {{.Destination}}{{println}}{{end}}' <名前>

# DB の種類と IMAP の接続先（パスワードを含む変数は出さない）
docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' <名前> | grep -E '^ROUNDCUBEMAIL_(DB_TYPE|DEFAULT_HOST|SMTP_SERVER|PLUGINS)='
```

- 公式イメージ（`roundcube/roundcubemail`）なら、`ROUNDCUBEMAIL_DB_TYPE` が無いときは sqlite で、DB は `/var/roundcube/db` にある。
- Roundcube は自宅の固定IPから、普段使いのパスワードで VPS の IMAP にログインしている。止めると、自宅の IP からの IMAP の接続数（段階0の 1-2 で見た上限）にも余裕ができる。

## 4.【Docker ホスト】コンテナを止める（戻せる）

3章で分かった Compose のディレクトリで：

```sh
cd <Compose のディレクトリ>
docker compose stop
```

再起動の方針が `always` なら、Docker やホストの再起動で上がってこないように変える：

```sh
docker update --restart=no <名前>      # DB のコンテナも同じように
```

Compose のファイルも `restart: "no"` にしておく（あとで `docker compose up` したときに戻らないように）。

確かめる：

```sh
docker ps --format '{{.Names}}' | grep -i roundcube      # 何も出ない
curl -sS -o /dev/null -w '%{http_code}\n' https://<Roundcube の URL>/   # 404（Traefik にルートがない）。ログイン画面の 200 が返らない
```

Unbox は Roundcube に頼っていないので、メールの受信・送信・通知は今までどおりのはず。自分宛てに1通送って確かめる。

## 5.【Docker ホスト】片付ける（目安1か月後）

4章のあと、Roundcube がなくて困らないことを確かめてから行う。ボリュームの削除は戻せない。

1. データの控えを取る（2章で持ち出し忘れたものがあったときのため）。名前付きボリュームなら、使い捨てのコンテナで tar にする：

   ```sh
   docker run --rm -v <ボリューム名>:/v:ro -v "$PWD":/out debian:stable-slim tar czf /out/roundcube-<ボリューム名>.tgz -C /v .
   ```

   バインドマウントなら、そのディレクトリを tar にする。控えはリポジトリの外に置く（連絡先などの個人情報を含む）。
2. コンテナとネットワークを外す（ボリュームは残る）：

   ```sh
   cd <Compose のディレクトリ>
   docker compose down
   ```

3. ボリュームとイメージを外す。1 の控えができていることを確かめてから：

   ```sh
   docker volume ls | grep -i <プロジェクト名>     # 消すボリュームを確かめる
   docker volume rm <ボリューム名>
   docker image rm roundcube/roundcubemail:<タグ>  # DB のイメージも、ほかで使っていなければ
   ```

4. Roundcube 専用のホスト名を使っていたなら、DNS のレコードも消す（Traefik の証明書は、ルートがなくなれば更新されなくなるだけ）。
5. Compose のファイルをリポジトリなどで管理しているなら、そちらからも外す。

## 6. IMAP の入口と K-9 を決める

Roundcube を止めると、普段使いのパスワード（専用パスワードではない方）を使うのは K-9 だけになる。
専用パスワードは自宅の固定IPに縛ってあるので、外からの入口は普段のパスワードだけ。
SPEC 13章の決定は「IMAP を直接見るのは緊急時だけ」。次のどれにするかを決める：

| 案 | 内容 |
|---|---|
| A. 緊急用に残す（おすすめ） | IMAP（993）と普段のパスワードはそのまま。K-9 は定期の取得を止め（「同期しない」）、アカウントだけ残す。自宅が止まったときに K-9 から読める |
| B. K-9 も使い続ける | 自宅が丸ごと止まると、Unbox の通知も死活監視の知らせも来ない。その間の新着に気づく手段として、K-9 の取得を長い間隔（例：1時間）で残す |
| C. 外から使えなくする | 普段のパスワードも IP で縛るか無効にする。緊急時に読む手段がなくなる |

993 番自体は、自宅の Unbox が使うので閉じられない。

【VPS】どこからログインしているかは、Dovecot のログで見られる：

```sh
sudo grep -h 'imap-login: Login: user=<alice>' /var/log/mail.log /var/log/mail.log.1 2>/dev/null \
  | grep -oE 'rip=[^,]+' | sort | uniq -c
# journald だけに出ているなら
sudo journalctl -u dovecot --since -7d | grep 'imap-login: Login: user=<alice>' | grep -oE 'rip=[^,]+' | sort | uniq -c
```

自宅の固定IP（Unbox と、止める前の Roundcube）と K-9（スマホの回線の IP）のほかに出てきたら、そのクライアントを確かめる。
ログではどちらのパスワードを使ったかは区別できないので、IP で見る。

## 7. 終わったら

- README の進み具合の段階5を「完了」にする。
- SPEC 9章の「Roundcube の停止」に、止めた日と 6章で選んだ案を書く。
- SPEC 13章の未決（削除の扱い、Traefik の前段の認証、同期を mbsync で続けるか）は、この段階とは別に決める。

## 戻し方

- 4章のあと：Compose のディレクトリで `docker compose start`（`docker update --restart=no` を戻すなら `--restart=unless-stopped` など元の値に）。
- 5章のあと：Compose のファイルで `docker compose up -d` し直し、1 の控えをボリュームに戻す
  （`docker run --rm -v <ボリューム名>:/v -v "$PWD":/in debian:stable-slim tar xzf /in/roundcube-<ボリューム名>.tgz -C /v`）。
