#!/bin/sh
# 定期実行（例：15分ごと）：全フォルダを同期して索引する。
# フォルダ名はシェルに渡さない（mbsync のチャネル全体を同期し、unbox が Maildir を走査する）。
set -eu
mbsync -c "${MBSYNCRC:-/config/mbsyncrc}" -q vps
exec unbox index -q
