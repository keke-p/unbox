#!/bin/sh
# IDLE の監視（goimapnotify）と、全フォルダの定期同期を動かす。
# 設定ファイルはボリュームで渡す：/config/mbsyncrc、/config/goimapnotify.yaml
set -eu
export MBSYNCRC=/config/mbsyncrc
ln -sf /config/mbsyncrc "$HOME/.mbsyncrc"

goimapnotify -conf /config/goimapnotify.yaml &

while :; do
	/usr/local/bin/sync-all.sh || echo "sync-all failed: $?" >&2
	sleep "${SYNC_INTERVAL}"
done
