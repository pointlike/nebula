#!/bin/sh
dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd) || exit 1
exec node "$dir/playground.mjs" scenario "$@"
