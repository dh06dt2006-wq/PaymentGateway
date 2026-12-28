#!/usr/bin/env bash
# Thử SDK PHP, rồi cho ứng dụng mẫu dùng SDK chạy qua bộ kiểm thử chung. Cần php (curl, sqlite) và go.
set -euo pipefail
cd "$(dirname "$0")/.."
php sdk/php/tests/run.php
tmp=$(mktemp -d)
app=
trap '[ -z "$app" ] || kill "$app" 2>/dev/null || true; rm -rf "$tmp"' EXIT
go build -o "$tmp/server" ./cmd/server
CORE_URL=http://127.0.0.1:18099 API_KEY=pgs_KITKEYID_chi-dung-cho-bo-kiem-thu WEBHOOK_SECRET=whsec_chi-dung-cho-bo-kiem-thu DB_FILE="$tmp/shop.sqlite" \
	PHP_CLI_SERVER_WORKERS=8 php -S 127.0.0.1:19000 examples/php/app.php >"$tmp/log" 2>&1 &
app=$!
timeout 20 sh -c 'until curl -s -o /dev/null http://127.0.0.1:19000/; do sleep 0.2; done'
"$tmp/server" conformance -app http://127.0.0.1:19000 -webhook http://127.0.0.1:19000/webhook
if grep -iE "warning|fatal|locked" "$tmp/log"; then echo "ứng dụng mẫu sinh lỗi PHP" >&2; exit 1; fi
