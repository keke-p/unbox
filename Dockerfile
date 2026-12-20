# Unbox（Web UI と索引器）のイメージ。cgo を使わない静的バイナリを distroless の nonroot で動かす。
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags="-s -w" -o /out/unbox ./cmd/unbox
# 名前付きボリュームは、イメージ内のディレクトリの所有者を引き継いで作られる。
# 全コンテナで同じ UID（65532）にそろえ、共有するボリュームに書き込めるようにする。
RUN mkdir -p /out/data/mail /out/data/index /out/data/state /out/data/judge /out/data/notify

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/unbox /usr/local/bin/unbox
COPY --from=build --chown=65532:65532 /out/data /data
ENV UNBOX_MAILDIR=/data/mail \
    UNBOX_DB=/data/index/unbox.db \
    UNBOX_STATE_DB=/data/state/state.db \
    UNBOX_LISTEN=:8080 \
    TZ=Asia/Tokyo
USER nonroot
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s CMD ["/usr/local/bin/unbox", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/unbox"]
CMD ["serve"]
