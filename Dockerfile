# Unbox（Web UI と索引器）のイメージ。cgo を使わない静的バイナリを distroless の nonroot で動かす。
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags="-s -w" -o /out/unbox ./cmd/unbox

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/unbox /usr/local/bin/unbox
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
