# 段階4の手順：新着の通知と死活監視（共有の ntfy）

SPEC 11章の段階4を実機で動かす手順。終わると、INBOX の新着が数十秒以内にスマホの ntfy アプリに届き、タップでそのメールが開く。
同期が止まったときも ntfy で知らせが来る。

- 前提：段階0〜3が済んでいる（同期の常駐、Web UI とパスキー）。
- ntfy は apppt と共有する、独立した基盤（`~/git/infra/ntfy`）。Unbox は ntfy に「送る」だけで、ntfy の Compose には触れない。
- 作業場所の書き方と `dc` の別名は [stage0.md](stage0.md) と同じ。

## 完了条件（SPEC 11章）

- [ ] 自分宛てに送ったメールが、数十秒以内に持ち歩くスマホに通知される
- [ ] 通知をタップすると、ログイン画面を挟まずにそのメールが開く
- [ ] 同期が止まると `mail-alert` に知らせが来て、戻ると回復の知らせが来る
- [ ] `mail-*` を読めるのは `owner` だけ（ほかの端末やユーザーからは読めない）

---

## 1. 共有の ntfy を用意する（まだなら）

`~/git/infra/ntfy/README.md` に従う。

- 初めて立てる：README の「1. 初めて立てる場合」。
- apppt の Compose の中の ntfy から移す：README の「2. apppt の Compose からの移行」。
  **移す前に、apppt の `compose.yml` を Traefik の host モードに合わせておく**（外部ネットワーク `traefik` の前提をやめ、
  `traefik.docker.network` で apppt 本体が載るネットワークを指定する）。そのままだと、ネットワーク `traefik` が無くて apppt が起動しない。

確かめる：

```sh
docker run --rm --network ntfy curlimages/curl -s http://ntfy:80/v1/health    # {"healthy":true,...}
curl -s https://ntfy.example.net/v1/health                                     # Traefik 経由でも同じ
```

## 2. ユーザーとトークンを作る

infra の README の「3. ユーザーとトピック権限」の `unbox` と `owner` の行（`publisher` と `phone` は apppt 用。済んでいれば触らない）。

```sh
cd ~/git/infra/ntfy
docker compose exec ntfy ntfy user add unbox                    # パスワードはトークンで使うので長い乱数でよい
docker compose exec ntfy ntfy access unbox 'mail-*' write-only
docker compose exec ntfy ntfy token add unbox                   # tk_... が出る
docker compose exec ntfy ntfy user add owner                    # スマホの ntfy アプリに登録するパスワード
docker compose exec ntfy ntfy access owner 'apps-*' read-only
docker compose exec ntfy ntfy access owner 'mail-*' read-only
docker compose exec ntfy ntfy user list
```

【自宅（Unbox の配備先）】トークンを置く（段階0で空のファイルを作ってある）：

```sh
cd /opt/stacks/unbox
sudo sh -c 'umask 077; cat > secrets/ntfy_token'     # tk_... を貼って Enter、Ctrl-D
sudo chown 65532:65532 secrets/ntfy_token && sudo chmod 400 secrets/ntfy_token
sudo wc -c secrets/ntfy_token                         # 33 前後（tk_ と 29 文字、改行）
```

`unbox.env` の段階4の欄は、既定のままでよい：

| 変数 | 既定 | 意味 |
|---|---|---|
| `UNBOX_NOTIFY_TOPIC` / `UNBOX_ALERT_TOPIC` | `mail-new` / `mail-alert` | 新着と警告のトピック |
| `UNBOX_NOTIFY_FOLDERS` | `INBOX` | 通知するフォルダ |
| `UNBOX_NOTIFY_MAX_AGE` | `24h` | これより古い日付のメールは通知しない（`Learning.Clean` から戻ったメールなど） |
| `UNBOX_NOTIFY_MINIMAL` | `0` | `1` にすると差出人・件名を載せず「新着メール」だけ |
| `UNBOX_ALERT_STALE` | `45m` | 全体の同期がこれより長く成功していなければ警告する（同期の間隔より長く） |

通知のタップで開く URL は `UNBOX_BASE_URL` から作る。

## 3. スマホ（持ち歩く1台）

ntfy アプリの設定 → ユーザー管理で、`https://ntfy.example.net` に `owner` を登録する（apppt のために `phone` を登録してあれば、`phone` を消して `owner` を登録し直す。購読はそのまま残る）。
`mail-new` と `mail-alert` を購読する（infra の README の「4. 端末」）。

- `mail-alert` は見逃さないよう、ntfy アプリのトピックの設定で通知の重要度を上げておくとよい（Unbox は優先度 4 で送る）。
- ほかの端末は `phone` のまま。`phone` からは `mail-*` が読めない（403）。

## 4. 起動して試す

```sh
dc up -d notify
dc logs notify | tail
dc exec notify unbox notify test        # mail-new に試しの1件を送る → スマホに届く
```

続けて実際の流れで確かめる：

1. 自分宛てにメールを送る。数十秒以内に「差出人・件名」の通知が届く。
2. 通知をタップする。ブラウザでそのメールが開く。
   - **ログイン画面になったら**（SPEC 7章）：`UNBOX_COOKIE_SAMESITE=strict` になっていないか確かめる。ほかのアプリから開くと、`SameSite=Strict` の Cookie は送られない。
     `unbox.env` を `UNBOX_COOKIE_SAMESITE=lax`（既定）にして、`dc up -d web` で作り直す。
     書き込み（POST）は CSRF トークンと Origin の確認で守っている。
3. 同じメールが2回通知されないこと（同期や再索引のあとも）。

## 5. 死活監視を試す

```sh
dc stop sync            # 同期を止める
# UNBOX_ALERT_STALE（既定 45 分）を過ぎると mail-alert に「Unbox：同期が止まっています」が届く
dc start sync           # 次の全体の同期が成功すると「Unbox：同期が戻りました」が届く
```

待つのが長ければ、一時的に `UNBOX_ALERT_STALE=5m` にして `dc up -d notify` で試し、終わったら戻す
（`5m` は同期の間隔より長くすること。短いと、普段の同期の合間に警告が出る）。

## 6. 権限を確かめる

infra の README の「5. 権限の確認」。`phone` で `mail-new` を読むと 403、`owner` なら 200。
`unbox` のトークンで `apps-all` に送ると 403 になることも確かめておくとよい：

```sh
docker run --rm --network ntfy -u 65532 -v "$PWD/secrets/ntfy_token:/t:ro" --entrypoint sh curlimages/curl -c \
  'curl -s -o /dev/null -w "%{http_code}\n" -H "Authorization: Bearer $(cat /t)" -d test http://ntfy:80/apps-all'   # 403
```

---

## バックアップに足すもの

- `notify` ボリューム（通知済みの記録。消えると、同じメールをもう一度通知することがある）
- `secrets/ntfy_token`
- ntfy 側のユーザーとトークンは infra の `ntfy-data` ボリューム（infra の README）

## 戻し方

```sh
dc stop notify
```

ntfy の `unbox` ユーザーを消すなら `docker compose exec ntfy ntfy user del unbox`（infra の ntfy のディレクトリで）。
