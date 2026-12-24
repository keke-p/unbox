# 保守の手順：再起動・更新・バックアップ

動き始めた Unbox（段階4まで）を保守するときの手順。初めての構築は [stage0.md](stage0.md) から。

コマンドはすべて、Docker ホストの Unbox を置いたディレクトリ（`unbox.env` と `secrets/` がある場所。stage0.md の例は `/srv/unbox`、stage4.md の例は `/opt/stacks/unbox`）で実行する。

```sh
cd /opt/stacks/unbox        # 自分の配備先に合わせる
alias dc='docker compose -f deploy/compose.yaml --project-directory .'
```

## 早見表

| したいこと | コマンド |
|---|---|
| 状態を見る | `dc ps -a` |
| ログを見る | `dc logs --tail 50 <サービス>`（追いかけるなら `-f`） |
| 1つだけ再起動 | `dc restart <サービス>` |
| 全部を再起動 | `dc restart` |
| 全部を止める / 動かす | `dc stop` / `dc up -d` |
| `unbox.env`・`compose.yaml` を変えた | `dc up -d`（`restart` では反映されない） |
| `config/` を変えた | `dc restart sync ops` |
| `secrets/` を変えた | `dc up -d --force-recreate <使うサービス>`（3章） |
| コードを更新した | `dc up -d --build`（4章） |
| 今すぐ全フォルダを同期 | `dc exec sync sync-all.sh` |
| 索引を作り直す | 5章 |

> **`dc down -v` は使わない。** `-v` はボリュームを消す。パスキー・判定の記録・通知の記録は戻せない（6章のバックアップがなければ）。
> `docker system prune --volumes` と `docker volume prune -a` も、Unbox が `dc down` で止まっている間に実行すると同じことになる。

## 1. サービスとデータ

| サービス | 役割 | 止めるとどうなるか |
|---|---|---|
| `web` | Web UI | 画面が開けない。同期と通知は続く |
| `ops` | 操作・送信 | 閲覧だけになる（操作のボタンは失敗する） |
| `sync` | IDLE と、15分ごとの全フォルダの同期 | 新着が入らない。45分で `mail-alert` に警告が来る |
| `judge` | 迷惑メールの判定（シャドーモード） | 記録が止まるだけ。メールの振り分けには影響しない |
| `notify` | 新着の通知と死活監視 | 通知も警告も来ない |

どれを止めても、メールは VPS に届き続ける。

| ボリューム | 中身 | なくしたら |
|---|---|---|
| `unbox_state` | パスキー・セッション | **作り直せない**（パスキーを登録し直す） |
| `unbox_judge` | 判定の記録 | **作り直せない** |
| `unbox_notify` | 通知済みの記録 | 作り直せない（同じメールをもう一度通知することがある） |
| `unbox_mail` | メールのミラー | VPS から同期し直せる（全量の転送になる） |
| `unbox_index` | 検索の索引 | 索引を作り直せる（約4分） |

ボリューム名の `unbox` は配備先のディレクトリ名から付く。違う名前のディレクトリに置いたなら `docker volume ls` で確かめ、以下の `unbox_` を読み替える。
ディレクトリの名前を変えると、空のボリュームで新しく始まってしまうので注意する。

## 2. 再起動と停止

### 2-1. Unbox だけ

```sh
dc restart            # 全部
dc restart sync       # 1つだけ
```

同期の途中で止めてもよい。次の同期で続きから進む。止まっていた間の新着は、起動後の同期で取り込まれて通知される（6件以上なら1件にまとめて通知）。

再起動したら 2-3 で確かめる。

### 2-2. ホストの再起動

```sh
dc ps -a              # 再起動の前に、全部動いているかを見ておく
sudo reboot
```

`restart: unless-stopped` なので、動いていたサービスはホストの起動後に自動で上がる。
**`dc stop` で止めておいたサービスは上がってこない。** 再起動の後で `dc up -d` する。

Unbox のほかに、同じホストの次の2つが動いている必要がある：

- Traefik（止まっていると画面が開けない）
- 共有の ntfy（止まっていると通知が届かない）。外部ネットワーク `ntfy` が消えていると `dc up` が失敗する

### 2-3. 動いているか確かめる

```sh
dc ps -a                              # 5つとも Up、web は (healthy)。Restarting があればログを見る
dc top sync                           # goimapnotify が並んでいる（7章）
dc logs --since 10m sync ops judge notify | grep -iE 'error|failed|alert'
dc exec notify unbox notify test      # スマホに届く
```

ブラウザで開けることと、自分宛てのメールの通知が数十秒で届くことを確かめれば十分。

## 3. 設定・秘密値を変える

`dc restart` は、同じコンテナを止めて動かすだけで、`unbox.env` や `compose.yaml` を読み直さない。

| 変えたもの | 反映のしかた |
|---|---|
| `unbox.env`、`deploy/compose.yaml` | `dc up -d`（変更に関わるコンテナだけ作り直される。`unbox.env` は全サービスが読むので全部） |
| `config/mbsyncrc`、`config/goimapnotify.yaml` | `dc restart sync ops` |
| `secrets/imap_password` | `dc up -d --force-recreate sync ops`（VPS 側も変える。stage0.md の2章） |
| `secrets/ops_token` | `dc up -d --force-recreate web ops`（必ず両方） |
| `secrets/llmfilter_key`、`llmfilter/` | `dc up -d --force-recreate judge` |
| `secrets/ntfy_token` | `dc up -d --force-recreate notify` |

- 秘密値のファイルを書き換えたら、所有者と権限を戻す：`sudo chown 65532:65532 secrets/<名前> && sudo chmod 400 secrets/<名前>`
- `UNBOX_FOLD_KANA` を変えたら、`dc up -d` の代わりに5章で索引を作り直す。
- `UNBOX_BASE_URL` のホスト名を変えると、パスキーは登録し直しになる。Traefik のラベルの `Host(...)` も合わせる。

## 4. 更新

### 4-1. Unbox を新しい版にする

```sh
git rev-parse --short HEAD            # 戻すときのために控える
git pull --ff-only --autostash        # compose.yaml のホスト名などの手元の変更は残る
git status                            # 衝突していないか。していれば直してから進む
dc build                              # ここまでは今の版が動いたまま
dc up -d
```

続けて 2-3 で確かめる。`索引の形式が現在の設定と一致しません` というエラーでサービスが再起動を繰り返していたら、5章で索引を作り直す。

`deploy/unbox.env.example` に増えた変数がないかも見ておく：`git diff <控えた版> HEAD -- deploy/unbox.env.example`

**戻し方**：

```sh
git stash                             # 手元の変更（ホスト名など）があれば
git checkout <控えた版>
git stash pop
dc up -d --build                      # 索引の形式が変わっていれば5章も行う
```

次に更新するときは、先に `git switch main` で戻る。

### 4-2. 土台のイメージとパッケージを新しくする（月に1回ほど）

`dc build` だけでは、isync・goimapnotify・Debian・Python は前に取得した版のまま。セキュリティ更新を取り込むには：

```sh
dc build --pull --no-cache
dc up -d
```

goimapnotify は `@latest` で入るので、設定の書式が変わることがある。更新の後は `dc logs sync` を見て、新着の通知が数十秒で届くかを確かめる。

### 4-3. 片付け

作り直すたびに古いイメージが残る。ディスクを見て、ときどき消す：

```sh
docker system df
docker image prune                    # タグのない古いイメージだけ
docker builder prune                  # ビルドのキャッシュ（次のビルドが遅くなるだけ）
```

どちらもホスト全体が対象だが、ボリュームには触れない。

## 5. 索引を作り直す

索引の形式が変わったとき、`UNBOX_FOLD_KANA` を変えたとき、索引が壊れたとき。
動いているサービスは消した古い索引を開いたままになるので、**全部止めてから** 行う。

```sh
dc stop
dc run --rm web reindex               # 約4分
dc run --rm web stats                 # 件数を見る
dc up -d
```

途中で失敗したら、もう一度 `reindex` すればよい。メール本体（ミラー）は変わらない。

## 6. バックアップと復元

残すもの：ボリューム `state`・`judge`・`notify` と、`unbox.env`・`secrets/`・`config/`・`llmfilter/`・`deploy/compose.yaml`（ホスト名などを変えているため）。
ntfy のユーザーとトークンは別のボリュームにある（`~/git/infra/ntfy/README.md`）。

### 6-1. 取る

SQLite の書き込みの途中を写さないよう、書き込む3つを止めてから写す（1分ほど）。同期は動かしたままでよい。

```sh
B=~/unbox-backup/$(date +%F); mkdir -p "$B" && chmod 700 ~/unbox-backup "$B"

dc stop web judge notify
docker run --rm -v unbox_state:/v/state:ro -v unbox_judge:/v/judge:ro -v unbox_notify:/v/notify:ro \
  -v "$B":/out debian:stable-slim tar czf /out/volumes.tgz -C /v .
dc start web judge notify

sudo tar czf "$B/files.tgz" unbox.env secrets config llmfilter deploy/compose.yaml
sudo tar tzf "$B/volumes.tgz"         # state.db・judge.db・notify.db があること
```

`files.tgz` にはパスワードとトークンがそのまま入る。暗号化した場所に置き、リポジトリには入れない。同じホストに置くだけでは故障に備えられないので、別の場所にも写す。

### 6-2. 戻す

**今の `state`・`judge`・`notify` の中身を消して置き換える。** 今のデータが読めるなら、先に 6-1 で控えを取る。

```sh
B=~/unbox-backup/<日付>
sudo tar tzf "$B/volumes.tgz"         # 中身を確かめてから進む
dc stop
docker run --rm -v unbox_state:/v/state -v unbox_judge:/v/judge -v unbox_notify:/v/notify \
  -v "$B":/in:ro debian:stable-slim sh -c 'find /v -mindepth 2 -delete && tar xzpf /in/volumes.tgz -C /v'
dc up -d
```

### 6-3. 新しいホストに移す

1. リポジトリを **同じ名前のディレクトリ** に clone し、そこで `sudo tar xzpf <files.tgz のパス>` を実行する。
2. 外部ネットワークを用意する：`docker network inspect ntfy >/dev/null 2>&1 || docker network create ntfy`
3. `dc build`、`dc create` でボリュームを作り、6-2 の `docker run` で中身を戻す（`dc up -d` はまだしない）。
4. 初回の同期と索引（stage0.md の5章と6章）を行い、`dc up -d`。
5. 外向きの IP が変わるなら、VPS の `allow_nets` も変える（stage0.md の 2-2）。

移し終わるまで、元のホストの Unbox は `dc stop` しておく（通知が二重に届かないように）。

## 7. 困ったとき

| 症状 | 見るところ |
|---|---|
| 画面が開けない（404・502） | `dc ps -a` で `web` が `healthy` か。なっていれば Traefik 側（ルーターとラベル） |
| サービスが `Restarting` を繰り返す | `dc logs --tail 20 <サービス>`。索引の形式のエラーなら5章、秘密値が読めないなら所有者と権限（3章） |
| `mail-alert` に「同期が止まっています」 | `dc logs --tail 50 sync`。認証の失敗なら、自宅の外向きの IP が変わっていないか（`curl -s https://ifconfig.me`）。手で試すなら `dc exec sync sync-all.sh` |
| 新着が15分ほど遅れる | IDLE が止まっている。`dc top sync` に `goimapnotify` がなければ `dc restart sync`（goimapnotify だけが落ちても、コンテナは動き続け、警告も出ない） |
| 通知が来ない | `dc exec notify unbox notify test`。失敗するなら ntfy が動いているか、トークンが有効か。`notify` が止まっていると死活監視の警告も来ない |
| 操作や送信が失敗する | `dc logs --tail 50 ops`（stage3.md の 1-3） |
| `dc up` が `network ntfy ... not found` で失敗する | 共有の ntfy を先に起動する。すぐ動かせなければ `docker network create ntfy` |
| ディスクが足りない | `docker system df -v`。イメージなら 4-3。ログは Compose で上限を決めていないので、`docker inspect -f '{{.LogPath}}' <コンテナ名>` のファイルの大きさも見る |
| 端末をなくした | `dc exec web unbox passkey list` → `dc exec web unbox passkey remove <ID>` |
| どの端末からも入れない | `dc exec web unbox passkey enroll -name <名前>` で登録用の URL を出す |

## 定期的にすること

| 頻度 | こと |
|---|---|
| 週に1回 | バックアップ（6-1） |
| 月に1回 | 土台のイメージの更新（4-2）、`docker system df`、2-3 の確認 |
| 更新・設定変更の前 | バックアップ（6-1） |
