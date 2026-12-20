#!/bin/sh
# LLM の API キーを secrets から読み、llmfilter に環境変数で渡す（ログやコマンドラインには出さない）。
set -eu
if [ -r /run/secrets/llmfilter_key ]; then
	LLMFILTER_KEY=$(cat /run/secrets/llmfilter_key)
	export LLMFILTER_KEY
fi
exec /usr/local/bin/unbox "$@"
