#!/usr/bin/env bash
# Đóng gói plugin WooCommerce, module WHMCS và các SDK: scripts/package-sdk.sh <phiên bản> <thư mục ra>
# Cùng mã nguồn và cùng tham số thì luôn ra cùng một file.
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1#v} out=$2
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.]+)?$ ]] || { echo "phiên bản không hợp lệ" >&2; exit 1; }
mkdir -p "$out"
out=$(cd "$out" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

plugin=$stage/paymentgateway-woocommerce
node=$stage/node/package python=$stage/paymentgateway-python-$version
mkdir -p "$plugin/sdk" "$stage/paymentgateway-php" "$node" "$python"
cp -R plugins/woocommerce/{paymentgateway-woocommerce.php,uninstall.php,README.md,includes,assets} "$plugin/"
sed -i "s/^ \* Version: .*/ * Version: $version/" "$plugin/paymentgateway-woocommerce.php"
grep -q "^ \* Version: $version$" "$plugin/paymentgateway-woocommerce.php"
whmcs=$stage/paymentgateway-whmcs
mkdir -p "$whmcs/modules/gateways/paymentgateway/sdk"
cp -R plugins/whmcs/modules "$whmcs/"
cp plugins/whmcs/README.md "$whmcs/modules/gateways/paymentgateway/"
# Đổi namespace của SDK trong plugin, để plugin khác mang bản SDK khác không đụng nhau.
for f in sdk/php/src/*.php; do
	for to in "PaymentGatewayWoo $plugin/sdk" "PaymentGatewayWhmcs $whmcs/modules/gateways/paymentgateway/sdk"; do
		sed "s/^namespace PaymentGateway;$/namespace ${to%% *}\\\\Sdk;/" "$f" >"${to#* }/$(basename "$f")"
		grep -q "^namespace ${to%% *}\\\\Sdk;$" "${to#* }/$(basename "$f")"
	done
done
cp -R sdk/php/{composer.json,README.md,src} "$stage/paymentgateway-php/"
cp sdk/node/{package.json,README.md,index.js,index.d.ts} "$node/"
sed -i "s/^  \"version\": .*/  \"version\": \"$version\",/" "$node/package.json"
grep -q "^  \"version\": \"$version\",$" "$node/package.json"
mkdir "$python/paymentgateway"
cp sdk/python/{pyproject.toml,README.md} "$python/"
cp sdk/python/paymentgateway/{__init__.py,py.typed} "$python/paymentgateway/"
sed -i "s/^version = .*/version = \"$version\"/" "$python/pyproject.toml"
grep -q "^version = \"$version\"$" "$python/pyproject.toml"

find "$stage" -type d -exec chmod 755 {} + -o -type f -exec chmod 644 {} +
TZ=UTC find "$stage" -exec touch -d "@${SOURCE_DATE_EPOCH:-315532800}" {} + # zip không ghi được trước năm 1980
for name in paymentgateway-woocommerce paymentgateway-php; do
	rm -f "$out/$name-$version.zip"
	(cd "$stage" && find "$name" -type f | LC_ALL=C sort | TZ=UTC zip -q -X -9 "$out/$name-$version.zip" -@)
	echo "$out/$name-$version.zip"
done
# Giải nén ngay ở thư mục gốc của WHMCS.
rm -f "$out/paymentgateway-whmcs-$version.zip"
(cd "$whmcs" && find modules -type f | LC_ALL=C sort | TZ=UTC zip -q -X -9 "$out/paymentgateway-whmcs-$version.zip" -@)
echo "$out/paymentgateway-whmcs-$version.zip"
pack() { tar -C "$1" --sort=name --mtime="@${SOURCE_DATE_EPOCH:-0}" --owner=0 --group=0 --numeric-owner -cf - "$2" | gzip -n -9 >"$3" && echo "$3"; }
pack "$stage/node" package "$out/paymentgateway-node-$version.tgz"
pack "$stage" "paymentgateway-python-$version" "$out/paymentgateway-python-$version.tar.gz"
