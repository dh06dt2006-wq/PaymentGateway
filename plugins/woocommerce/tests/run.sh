#!/usr/bin/env bash
# Thử plugin trên WordPress thật, với core thật và với bộ kiểm thử chung.
#   run.sh <gói plugin .zip> <image core> <image wordpress> <gói woocommerce .zip>
# Đặt KEEP=1 để giữ website lại xem bằng trình duyệt: http://localhost:8088, quản trị admin / admin.
set -euo pipefail
plugin=$(realpath "$1") core=$2 wordpress=$3 woo=$(realpath "$4")
here=$(cd "$(dirname "$0")" && pwd)
mysql=mariadb:11.4@sha256:a106fece95d9c406df814614fb6c7922df0687a04b38810c794223e12758eca0
postgres=postgres:16-alpine@sha256:e7642ac3e515e24afb33f63eb6a21f3326e4c0ae6110129f5ef206ee48502c93
wpcli=wordpress:cli@sha256:50ab25a2d8495c847057edad73787e26b8246c984d238090efe0cc001e93897c
P=pgwwoo
cleanup() { docker rm -fv $P-cli $P-wp $P-core $P-pg $P-db >/dev/null 2>&1 || true; docker volume rm $P-html >/dev/null 2>&1 || true; }
cleanup
[ -n "${KEEP:-}" ] || trap cleanup EXIT
fail() { echo "HỎNG: $*" >&2; docker logs --tail 20 $P-core >&2 || true; docker logs --tail 20 $P-wp >&2 || true; docker exec $P-wp sh -c 'tail -n 20 wp-content/uploads/wc-logs/paymentgateway-*; grep -v "exist for query" /tmp/wp.log | tail -20' >&2 || true; exit 1; }

# Mọi container chung một localhost, để địa chỉ trong trình duyệt và trong container giống nhau.
docker run -d --name $P-db -p 127.0.0.1:8088:8088 -p 127.0.0.1:18077:18077 -e MARIADB_ROOT_PASSWORD=x -e MARIADB_DATABASE=wp --tmpfs /var/lib/mysql "$mysql" >/dev/null
net=(--network "container:$P-db")
docker run -d --name $P-pg "${net[@]}" -e POSTGRES_HOST_AUTH_METHOD=trust --tmpfs /var/lib/postgresql/data "$postgres" >/dev/null
docker run -d --name $P-wp "${net[@]}" -v $P-html:/var/www/html -v "$here:/tests:ro" -e WORDPRESS_DB_HOST=127.0.0.1 -e WORDPRESS_DB_USER=root -e WORDPRESS_DB_PASSWORD=x -e WORDPRESS_DB_NAME=wp \
	-e WORDPRESS_CONFIG_EXTRA="define('PGW_TEST', true); define('WP_DEBUG_LOG', '/tmp/wp.log'); define('WP_DEBUG_DISPLAY', false); define('DISABLE_WP_CRON', true); define('WP_HTTP_BLOCK_EXTERNAL', true); define('WP_ACCESSIBLE_HOSTS', 'localhost');" \
	-e WORDPRESS_DEBUG=1 "$wordpress" bash -c "sed -i 's/80/8088/g' /etc/apache2/ports.conf /etc/apache2/sites-enabled/*.conf && exec docker-entrypoint.sh apache2-foreground" >/dev/null
docker run -d --name $P-cli "${net[@]}" --user 33:33 --volumes-from $P-wp -v "$plugin:/tmp/plugin.zip:ro" -v "$woo:/tmp/woo.zip:ro" -e HOME=/tmp -e WORDPRESS_DB_HOST=127.0.0.1 -e WORDPRESS_DB_USER=root -e WORDPRESS_DB_PASSWORD=x -e WORDPRESS_DB_NAME=wp "$wpcli" sleep 3600 >/dev/null
wp() { docker exec $P-cli php -d memory_limit=512M /usr/local/bin/wp "$@"; }
until docker exec $P-db mariadb -h127.0.0.1 -px -e 'select 1' wp >/dev/null 2>&1 && docker exec $P-wp test -f /var/www/html/wp-config.php 2>/dev/null; do sleep 1; done
wp core install --url=http://localhost:8088 --title="Shop thử" --admin_user=admin --admin_password=admin --admin_email=a@example.com --skip-email
wp plugin install /tmp/woo.zip --activate
wp transient delete _wc_activation_redirect # còn cờ này thì lệnh quản trị kế tiếp bị chuyển hướng rồi thoát êm
wp plugin install /tmp/plugin.zip --activate
docker exec -i $P-wp sh -c 'mkdir -p wp-content/mu-plugins && cat > wp-content/mu-plugins/kit.php' <"$here/kit.php"
for o in woocommerce_currency=VND woocommerce_price_num_decimals=2 woocommerce_default_country=VN woocommerce_coming_soon=no woocommerce_calc_taxes=no woocommerce_onboarding_opt_in=no; do wp option update "${o%%=*}" "${o#*=}" --quiet; done
product=$(wp wc product create --name="Áo dài" --regular_price=250000 --virtual=true --user=admin --porcelain)

settings() { # <địa chỉ core> <API key> <khoá webhook>
	wp option update woocommerce_paymentgateway_settings --format=json --quiet "{\"enabled\":\"yes\",\"title\":\"Chuyển khoản, ví điện tử hoặc thẻ\",\"description\":\"Bạn sẽ được chuyển sang trang chọn cách trả tiền.\",\"core_url\":\"$1\",\"api_key\":\"$2\",\"webhook_secret\":\"$3\"}"
}

webhook=$(wp eval 'echo PaymentGatewayWoo\Settings::webhookUrl();') # đúng địa chỉ mà trang cài đặt bảo người bán chép
echo "== Bộ kiểm thử chung"
settings http://localhost:18099 pgs_KITKEYID_chi-dung-cho-bo-kiem-thu whsec_chi-dung-cho-bo-kiem-thu
docker run --rm "${net[@]}" "$core" conformance -app http://localhost:8088/index.php/kit -webhook "$webhook" -quiet 1500ms || fail "bộ kiểm thử chung"

echo "== Mua hàng với core thật"
wp option update woocommerce_price_num_decimals 0 --quiet # như một cửa hàng bán bằng VND; ở trên cần 2 vì có đơn USD
docker run -d --name $P-core "${net[@]}" -e DATABASE_URL='postgres://postgres@127.0.0.1/postgres?sslmode=disable' -e MASTER_KEYS="k1:$(head -c 32 /dev/urandom | base64)" \
	-e PUBLIC_URL=http://localhost:18077 -e LISTEN_ADDR=:18077 -e ENABLE_MOCK=true -e WEBHOOK_ALLOW_PRIVATE=true "$core" >/dev/null
until docker exec $P-core /server healthcheck 2>/dev/null; do sleep 1; done
core() { docker exec -i $P-core /server "$@" 2>/dev/null; }
password=$(core create-admin -email chu@example.com | sed -n 's/^mật khẩu: //p')
core create-merchant -code shop -name "Shop thử" -email chu@example.com
echo '{"secret":"x"}' | core create-channel -merchant shop -code thu -name "Ví điện tử" -provider mock >/dev/null
settings "" "" "" # nút Kết nối phải lo hết: key, webhook, tên miền
docker exec $P-wp php /tests/connect.php http://localhost:8088 http://localhost:18077 chu@example.com "$password" || fail "kết nối"
docker exec $P-wp php /tests/purchase.php http://localhost:8088 "$product" || fail "mua hàng"

if docker exec $P-wp grep -i "paymentgateway" /tmp/wp.log; then fail "plugin sinh cảnh báo PHP"; fi
echo "plugin đạt"
