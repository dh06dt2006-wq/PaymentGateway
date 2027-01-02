<?php
/*
 * Bấm nút Kết nối như người bán: vào trang cài đặt của WordPress, sang core đăng nhập hai bước, đồng ý, quay về.
 *   php connect.php <địa chỉ cửa hàng> <địa chỉ core> <email> <mật khẩu>
 */
declare(strict_types=1);
require __DIR__ . '/http.php';
[, $shop, $core, $email, $password] = $argv;

/** Theo chuyển hướng cho tới trang đầu tiên không chuyển nữa; trả kèm mọi địa chỉ đã đi qua. */
function follow(array $r, string $base): array
{
    $seen = [];
    for ($i = 0; $i < 10 && $r['location'] !== ''; $i++) {
        $to = $r['location'][0] === '/' ? $base . $r['location'] : $r['location'];
        $base = preg_replace('#^(https?://[^/]+).*#', '$1', $to);
        $seen[] = $to;
        $r = http('GET', $to);
    }
    return $r + ['seen' => $seen, 'base' => $base];
}
/** Mọi ô ẩn, ô chữ và ô đã đánh dấu của form chứa $needle. */
function fields(string $html, string $needle): array
{
    $d = new DOMDocument();
    @$d->loadHTML('<?xml encoding="utf-8">' . $html);
    foreach ($d->getElementsByTagName('form') as $f) {
        if (strpos($d->saveHTML($f), $needle) === false) {
            continue;
        }
        $out = [];
        foreach (['input', 'textarea', 'select'] as $tag) {
            foreach ($f->getElementsByTagName($tag) as $e) {
                if ($e->getAttribute('name') !== '' && ($e->getAttribute('type') !== 'checkbox' || $e->hasAttribute('checked'))) {
                    $out[$e->getAttribute('name')] = $tag === 'textarea' ? $e->textContent : $e->getAttribute('value');
                }
            }
        }
        return $out;
    }
    need(false, "tìm form có $needle", substr(strip_tags($html), 0, 3000));
}
function totp(string $key): string
{
    $bits = '';
    foreach (str_split($key) as $c) {
        $bits .= str_pad(decbin(strpos('ABCDEFGHIJKLMNOPQRSTUVWXYZ234567', $c)), 5, '0', STR_PAD_LEFT);
    }
    $raw = implode('', array_map(function ($b) { return chr(bindec($b)); }, str_split(substr($bits, 0, 160), 8)));
    $h = hash_hmac('sha1', pack('J', intdiv(time(), 30)), $raw, true);
    return str_pad((string) ((unpack('N', $h, ord($h[19]) & 15)[1] & 0x7fffffff) % 1000000), 6, '0', STR_PAD_LEFT);
}

http('GET', "$shop/wp-login.php");
$r = http('POST', "$shop/wp-login.php", http_build_query(['log' => 'admin', 'pwd' => 'admin', 'wp-submit' => 'x', 'testcookie' => 1]));
need($r['status'] === 302, 'đăng nhập WordPress', $r['body']);
$settings = "$shop/wp-admin/admin.php?page=wc-settings&tab=checkout&section=paymentgateway";
$press = function (array $set) use ($settings, $shop): array {
    $page = http('GET', $settings);
    return http('POST', $settings, http_build_query($set + fields($page['body'], 'woocommerce_paymentgateway_core_url')), ["Referer: $settings", "Origin: $shop"]);
};

$r = $press(['woocommerce_paymentgateway_core_url' => $core, 'save' => 'pgw_connect']);
need(strpos($r['location'], "$core/connect?") === 0 && strpos($r['location'], 'verifier') === false, 'bấm Kết nối thì sang PaymentGateway', $r);
$r = follow($r, $core);
need(strpos($r['body'], 'Đăng nhập quản trị') !== false, 'phải đăng nhập trước', $r);
$r = follow(http('POST', "$core/admin/login", http_build_query(['email' => $email, 'password' => $password] + fields($r['body'], 'password'))), $core);
need(preg_match('/\b[A-Z2-7]{32}\b/', $r['body'], $m) === 1, 'phải thiết lập xác thực hai bước', $r['body']);
$r = http('POST', "$core/admin/2fa", http_build_query(['code' => totp($m[0])] + fields($r['body'], 'name="code"')));
need(preg_match('#href="(/admin/connect\?[^"]+)"#', $r['body'], $m) === 1, 'xong hai bước thì quay lại trang đồng ý', $r['body']);
$r = http('GET', $core . html_entity_decode($m[1]));
need(strpos($r['body'], 'Kết nối localhost:8088') !== false, 'trang đồng ý ghi rõ website', $r['body']);
$form = fields($r['body'], 'name="mine"');
$agree = ['merchant' => 'shop', 'mine' => 1, 'refund' => 1, 'refund_vnd' => 10000000] + $form;
$r = http('POST', "$core/admin/connect", http_build_query($agree), ["Origin: $core", 'Sec-Fetch-Site: same-origin']);
need($r['status'] === 303 && strpos($r['location'], "$shop/wp-admin/admin-post.php") === 0 && strpos($r['location'], 'pgs_') === false, 'đồng ý xong thì về website kèm mã', $r);
$back = $r['location'];

// Người khác nhặt được địa chỉ quay về cũng không làm gì được, và địa chỉ có state lạ bị từ chối.
$mine = $jar;
$jar = tempnam(sys_get_temp_dir(), 'jar');
$r = http('GET', $back);
need($r['status'] !== 200 || strpos($r['body'], 'Đã kết nối') === false, 'không đăng nhập thì không kết nối được', $r);
$jar = $mine;

$r = follow(http('GET', $back), $shop);
need(strpos($r['body'], 'Đã kết nối với <strong>Shop thử</strong>') !== false && strpos($r['body'], 'Kết nối được. Khách sẽ trả qua: Ví điện tử') !== false, 'về trang cài đặt, thấy đã kết nối', strip_tags($r['body']));
need(preg_match('/pgs_[A-Z0-9]+_|whsec_[A-Z0-9]/', $r['body']) === 0, 'trang cài đặt không in khoá');
$r = follow(http('GET', $back), $shop);
need(strpos($r['body'], 'Phiên kết nối đã hết hạn') !== false && strpos($r['body'], 'Đã kết nối với') !== false, 'mở lại địa chỉ cũ thì không đổi gì', strip_tags($r['body']));

// Bản sao của website mang theo key thật: ngắt ở bản sao không được ngắt website thật.
{
    $wp = function (string $code): string {
        return (string) shell_exec('php -r ' . escapeshellarg('$_SERVER["HTTP_HOST"]="localhost:8088"; require "/var/www/html/wp-load.php"; ' . $code) . ' 2>/dev/null');
    };
    $left = $wp('$s = get_option("woocommerce_paymentgateway_settings"); $c = get_option("pgw_connection"); update_option("pgw_connection", ["site" => "https://that.example"] + $c);
        PaymentGatewayWoo\Connector::disconnect(); $gone = PaymentGatewayWoo\Settings::get("api_key") === "" && !get_option("pgw_connection");
        update_option("woocommerce_paymentgateway_settings", $s); update_option("pgw_connection", $c); PaymentGatewayWoo\Settings::client()->listChannels(); echo $gone ? "ok" : "chưa xoá";');
    need($left === 'ok', 'ngắt ở bản sao không đụng website thật', $left);
}

// Ngắt rồi kết nối lại; lần này phiên bên core còn nên chỉ phải đồng ý.
$r = $press(['save' => 'pgw_disconnect']);
need(strpos($r['body'], 'Đã ngắt kết nối.') !== false && strpos($r['body'], 'Hoặc nhập khoá bằng tay') !== false, 'ngắt kết nối', strip_tags($r['body']));
$r = follow($press(['save' => 'pgw_connect']), $core);
$cancel = preg_match('#href="([^"]*error=access_denied[^"]*)"#', $r['body'], $m) ? html_entity_decode($m[1]) : '';
$r = follow(http('GET', $cancel), $shop);
need(strpos($r['body'], 'Bạn đã huỷ kết nối.') !== false, 'huỷ ở trang đồng ý', strip_tags($r['body']));
$r = follow($press(['save' => 'pgw_connect']), $core);
$r = http('POST', "$core/admin/connect", http_build_query(['merchant' => 'shop', 'mine' => 1, 'refund' => 1, 'refund_vnd' => 10000000] + fields($r['body'], 'name="mine"')), ["Origin: $core", 'Sec-Fetch-Site: same-origin']);
$r = follow($r, $shop);
need(strpos($r['body'], 'Hoàn tiền được ngay trong trang đơn hàng') !== false, 'kết nối lại', strip_tags($r['body']));
