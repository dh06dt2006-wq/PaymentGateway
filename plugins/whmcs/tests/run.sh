#!/usr/bin/env bash
# Thử module WHMCS trên WHMCS giả (xem fake/init.php): kiểm thử từng hàm, bộ kiểm thử chung, rồi mua hàng với core thật.
#   run.sh <gói module .zip>    Cần go, php, psql, unzip; TEST_DATABASE_URL trỏ tới PostgreSQL có quyền tạo database.
# shellcheck disable=SC2016 # $ trong nháy đơn là của PHP
set -euo pipefail
zip=$(realpath "$1")
cd "$(dirname "$0")/../../.."
here=plugins/whmcs/tests
tmp=$(mktemp -d)
pids=()
trap 'kill "${pids[@]}" 2>/dev/null || true; wait 2>/dev/null || true; rm -rf "$tmp"; psql -q "$TEST_DATABASE_URL" -c "DROP DATABASE IF EXISTS pgw_whmcs_test WITH (FORCE)" || true' EXIT
go build -o "$tmp/server" ./cmd/server
$here/stage.sh "$zip" "$tmp/whmcs"
WHMCS_ROOT=$tmp/whmcs php $here/unit.php
site=http://127.0.0.1:19100 core=http://127.0.0.1:18078
export DB_FILE=$tmp/whmcs.sqlite
up() { timeout 30 sh -c "until curl -s -o /dev/null $1; do sleep 0.2; done"; }
settings() { # <địa chỉ core> <API key> <khoá webhook>
	php -r 'require $argv[1]; run("DELETE FROM gateway"); foreach (["coreUrl", "apiKey", "webhookSecret"] as $i => $k) { run("INSERT INTO gateway VALUES (?,?)", $k, $argv[$i + 2]); }' "$tmp/whmcs/init.php" "$@"
}
php -r 'require $argv[1]; run("INSERT INTO tblconfiguration VALUES (?,?)", "SystemURL", $argv[2]); foreach (["VND", "USD"] as $i => $c) { run("INSERT INTO tblcurrencies VALUES (?,?)", $i + 1, $c); run("INSERT INTO tblclients VALUES (?,?)", $i + 1, $i + 1); }' "$tmp/whmcs/init.php" $site
PHP_CLI_SERVER_WORKERS=8 php -d error_log="$tmp/php.log" -S 127.0.0.1:19100 -t "$tmp/whmcs" >"$tmp/access.log" 2>&1 &
pids+=($!)
up $site/

echo "== Bộ kiểm thử chung"
settings http://127.0.0.1:18099 pgs_KITKEYID_chi-dung-cho-bo-kiem-thu whsec_chi-dung-cho-bo-kiem-thu
"$tmp/server" conformance -app $site/kit.php -webhook $site/modules/gateways/callback/paymentgateway.php

echo "== Mua hàng với core thật"
psql -q "$TEST_DATABASE_URL" -c "DROP DATABASE IF EXISTS pgw_whmcs_test WITH (FORCE)" -c "CREATE DATABASE pgw_whmcs_test"
DATABASE_URL=${TEST_DATABASE_URL/\/postgres\?//pgw_whmcs_test?}
MASTER_KEYS="k1:$(head -c 32 /dev/urandom | base64)"
export DATABASE_URL MASTER_KEYS PUBLIC_URL=$core LISTEN_ADDR=127.0.0.1:18078 ENABLE_MOCK=true WEBHOOK_ALLOW_PRIVATE=true
core() { "$tmp/server" "$@" 2>>"$tmp/core.log"; }
core create-admin -email a@example.com >/dev/null
core create-merchant -code shop -name "Hosting thử" -email a@example.com >/dev/null
echo '{"secret":"x"}' | core create-channel -merchant shop -code thu -name "Ví điện tử" -provider mock >/dev/null
key=$(core create-api-key -merchant shop -name whmcs -scopes checkout:create,payment:read,payment:refund -refund-limit VND=10000000 | grep -o 'pgs_[^ ]*')
secret=$(core set-webhook -merchant shop -url $site/modules/gateways/callback/paymentgateway.php | grep -o 'whsec_[^ ]*')
core set-origins -merchant shop -origins $site >/dev/null
settings $core "$key" "$secret"
"$tmp/server" serve 2>>"$tmp/core.log" &
pids+=($!)
up $core/healthz
php $here/purchase.php $site || { tail -20 "$tmp/core.log" "$tmp/access.log"; php -r 'require $argv[1]; print_r(run("SELECT * FROM gatewaylog"));' "$tmp/whmcs/init.php"; exit 1; } >&2
if grep -iE "warning|fatal|notice|deprecated" "$tmp/access.log" "$tmp/php.log" 2>/dev/null; then echo "module sinh cảnh báo PHP" >&2; exit 1; fi
echo "module đạt"
