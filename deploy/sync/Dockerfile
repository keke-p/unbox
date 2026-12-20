# 同期コンテナ（段階0）：mbsync + goimapnotify + unbox index。
# 要検証：実機（VPS）に対して動かしていない。isync / goimapnotify のバージョンと設定の書式を確かめること。
# IMAP の認証情報はこのコンテナだけが持つ（Docker secrets の /run/secrets/imap_password）。
FROM golang:1.27 AS build
RUN CGO_ENABLED=0 go install gitlab.com/shackra/goimapnotify/cmd/goimapnotify@latest
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags="-s -w" -o /out/unbox ./cmd/unbox

FROM debian:stable-slim
# UID は全コンテナで 65532 にそろえる（共有ボリュームに書き込むため）
RUN apt-get update && apt-get install -y --no-install-recommends isync ca-certificates tini \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --uid 65532 --create-home unbox \
    && mkdir -p /data/mail /data/index /data/state /data/judge /data/notify && chown -R 65532:65532 /data
COPY --from=build /go/bin/goimapnotify /usr/local/bin/goimapnotify
COPY --from=build /out/unbox /usr/local/bin/unbox
COPY deploy/sync/entrypoint.sh /usr/local/bin/entrypoint.sh
COPY deploy/sync-all.sh /usr/local/bin/sync-all.sh
ENV UNBOX_MAILDIR=/data/mail UNBOX_DB=/data/index/unbox.db TZ=Asia/Tokyo SYNC_INTERVAL=900
USER unbox
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/entrypoint.sh"]
