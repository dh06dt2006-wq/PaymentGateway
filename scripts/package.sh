#!/usr/bin/env bash
# Đóng gói bản private: scripts/package.sh <phiên bản> <image, nên có @sha256:…> <thư mục ra>
# Cùng mã nguồn và cùng tham số thì luôn ra cùng một file.
set -euo pipefail
cd "$(dirname "$0")/.."
version=$1 image=$2 out=$3
[[ $version =~ ^[A-Za-z0-9._-]+$ ]] || { echo "phiên bản không hợp lệ" >&2; exit 1; }
name=paymentgateway-private-$version
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$out" "$stage/paymentgateway/docs/api" "$stage/paymentgateway/examples/python" "$stage/paymentgateway/sdk/python/paymentgateway"
install -m 755 deploy/private/pgw deploy/private/db-init.sh "$stage/paymentgateway/"
install -m 644 deploy/private/compose.yaml deploy/private/Caddyfile deploy/private/README.md "$stage/paymentgateway/"
install -m 644 docs/INTEGRATION.md "$stage/paymentgateway/docs/"
install -m 644 docs/api/*.json "$stage/paymentgateway/docs/api/"
install -m 644 examples/python/app.py "$stage/paymentgateway/examples/python/"
install -m 644 sdk/python/paymentgateway/{__init__.py,py.typed} "$stage/paymentgateway/sdk/python/paymentgateway/"
printf 'PGW_VERSION=%s\nPGW_IMAGE=%s\n' "$version" "$image" >"$stage/paymentgateway/image.env"
chmod 644 "$stage/paymentgateway/image.env"
tar -C "$stage" --sort=name --mtime="@${SOURCE_DATE_EPOCH:-0}" --owner=0 --group=0 --numeric-owner -cf - paymentgateway | gzip -n -9 >"$out/$name.tar.gz"
echo "$out/$name.tar.gz"
