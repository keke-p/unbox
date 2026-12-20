# 迷惑メール判定（段階3はシャドーモード）。既存の llmfilter（Python、標準ライブラリだけで動く）を呼ぶ。
# llmfilter 本体と設定（~/.llmfilter）はリポジトリに入れず、ボリュームでマウントする（SPEC 14章）。
#   /opt/llmfilter/llmfilter   … llmfilter 本体（API キーの既定値を消したもの）
#   /config/llmfilter/         … allowlist / denylist / brands.json / rules.txt
# API キーは Docker secrets（/run/secrets/llmfilter_key）から渡す。
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags="-s -w" -o /out/unbox ./cmd/unbox

FROM python:3-slim
# UID は全コンテナで 65532 にそろえる（共有ボリュームに書き込むため）
RUN useradd --uid 65532 --create-home unbox \
    && mkdir -p /data/mail /data/index /data/state /data/judge /data/notify && chown -R 65532:65532 /data
COPY --from=build /out/unbox /usr/local/bin/unbox
COPY deploy/judge/entrypoint.sh /usr/local/bin/entrypoint.sh
ENV UNBOX_MAILDIR=/data/mail UNBOX_DB=/data/index/unbox.db UNBOX_JUDGE_DB=/data/judge/judge.db \
    UNBOX_JUDGE_COMMAND="python3 /opt/llmfilter/llmfilter --json" \
    LLMFILTER_CONF=/config/llmfilter TZ=Asia/Tokyo
USER unbox
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
CMD ["judge", "run"]
