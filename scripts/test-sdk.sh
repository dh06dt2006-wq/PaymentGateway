#!/usr/bin/env bash
# Cho các ứng dụng mẫu dùng SDK chạy qua bộ kiểm thử chung: scripts/test-sdk.sh node python php
# Cần go và ngôn ngữ tương ứng (php: curl, sqlite).
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
app=
trap '[ -z "$app" ] || kill "$app" 2>/dev/null || true; rm -rf "$tmp"' EXIT
go build -o "$tmp/server" ./cmd/server
export CORE_URL=http://127.0.0.1:18099 API_KEY=pgs_KITKEYID_chi-dung-cho-bo-kiem-thu WEBHOOK_SECRET=whsec_chi-dung-cho-bo-kiem-thu PORT=19000
for lang in "$@"; do
	case $lang in
	node) node examples/node/app.js >"$tmp/log" 2>&1 & ;;
	python) PYTHONDONTWRITEBYTECODE=1 python3 examples/python/app.py >"$tmp/log" 2>&1 & ;;
	php) DB_FILE="$tmp/shop.sqlite" PHP_CLI_SERVER_WORKERS=8 php -S 127.0.0.1:19000 examples/php/app.php >"$tmp/log" 2>&1 & ;;
	*) echo "chưa có ứng dụng mẫu cho $lang" >&2; exit 1 ;;
	esac
	app=$!
	echo "== $lang"
	timeout 20 sh -c 'until curl -s -o /dev/null http://127.0.0.1:19000/orders/x; do sleep 0.2; done'
	"$tmp/server" conformance -app http://127.0.0.1:19000 -webhook http://127.0.0.1:19000/webhook
	if grep -iE "warning|fatal|locked|traceback|    at " "$tmp/log"; then echo "ứng dụng mẫu $lang sinh lỗi" >&2; exit 1; fi
	kill "$app"
	wait "$app" 2>/dev/null || true
	app=
done
