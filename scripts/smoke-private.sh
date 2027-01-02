#!/usr/bin/env bash
# Cài gói private rồi sao lưu, khôi phục, nâng cấp như người dùng thật: scripts/smoke-private.sh <image> <image mới>
# Dùng project Docker riêng và tự dọn khi xong.
set -euo pipefail
cd "$(dirname "$0")/.."
old=$1 new=$2
work=$(mktemp -d)
export PGW_PROJECT=pgw-smoke PGW_PORT=${PGW_PORT:-18099} PGW_SUBNET=${PGW_SUBNET:-10.213.99.0/24}
cleanup() {
	(cd "$work/paymentgateway" 2>/dev/null && ./pgw compose down --volumes >/dev/null 2>&1) || true
	rm -rf "$work"
}
trap cleanup EXIT
fail() { echo "HỎNG: $*" >&2; exit 1; }
merchants() { ./pgw compose exec -T db psql -qAt -U postgres -d pgw -c "SELECT string_agg(code, ',' ORDER BY code) FROM merchants"; }

scripts/package.sh smoke-1 "$old" "$work/out"
scripts/package.sh smoke-2 "$new" "$work/out"
tar xzf "$work/out/paymentgateway-private-smoke-1.tar.gz" -C "$work"
cd "$work/paymentgateway"
./pgw install --trial
[ "$(stat -c %a secrets)" = 700 ] || fail "thư mục secrets phải đóng với người khác"
key=$(sha256sum secrets/master_keys)
./pgw install --trial >/dev/null
[ "$key" = "$(sha256sum secrets/master_keys)" ] || fail "cài lại không được đổi khoá chính"

./pgw server create-merchant -code truoc -name "Trước"
./pgw backup
file=$(ls backups/*.pgwb)
if grep -aq truoc "$file"; then fail "bản sao lưu chưa mã hoá"; fi
./pgw verify
./pgw server create-merchant -code sau -name "Sau"

head -c $(($(stat -c %s "$file") - 1)) "$file" >"$work/cut.pgwb"
if ./pgw restore "$work/cut.pgwb" --yes; then fail "nhận bản sao lưu bị cắt cụt"; fi
[ "$(merchants)" = sau,truoc ] || fail "khôi phục hỏng mà mất dữ liệu cũ"
curl -fsS "http://localhost:$PGW_PORT/readyz"
./pgw restore "$file" --yes
[ "$(merchants)" = truoc ] || fail "khôi phục sai dữ liệu"

tar xzf "$work/out/paymentgateway-private-smoke-2.tar.gz" --strip-components=1
./pgw upgrade
[ "$(./pgw status | tail -1)" = smoke-2 ] || fail "chưa nâng cấp"
[ "$(merchants)" = truoc ] || fail "nâng cấp làm mất dữ liệu"
curl -fsS "http://localhost:$PGW_PORT/readyz"
echo " — bản private đạt"
