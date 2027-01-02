#!/usr/bin/env bash
# Mua hàng qua cửa sổ bật lên trong trình duyệt thật. Cần go, node, TEST_DATABASE_URL và thư viện playwright hoặc
# playwright-core (đặt PLAYWRIGHT là tên hay đường dẫn, BROWSER_CHANNEL=chrome để dùng Chrome có sẵn).
set -euo pipefail
cd "$(dirname "$0")/.."
: "${TEST_DATABASE_URL:?}"
POPUP_TEST=$PWD/scripts/popup/test.js go test -count=1 -run '^TestPopupBrowser$' -v ./internal/web
