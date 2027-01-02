#!/usr/bin/env bash
# Cửa sổ thanh toán bật lên và passkey trong trình duyệt thật. Cần go, node, TEST_DATABASE_URL và thư viện playwright
# hoặc playwright-core (đặt PLAYWRIGHT là tên hay đường dẫn, BROWSER_CHANNEL=chrome để dùng Chrome có sẵn).
set -euo pipefail
cd "$(dirname "$0")/.."
: "${TEST_DATABASE_URL:?}"
export POPUP_TEST=$PWD/scripts/browser/popup.js PASSKEY_TEST=$PWD/scripts/browser/passkey.js
go test -count=1 -run '^Test(Popup|Passkey)Browser$' -v ./internal/web ./internal/admin
