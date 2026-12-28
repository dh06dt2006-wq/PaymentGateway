<?php
/*
 * Mua một đơn trọn vẹn như trình duyệt: bỏ hàng vào giỏ, đặt hàng qua Store API của WooCommerce, chọn
 * cổng trên trang của core thật, trả ở cổng giả lập, quay về cửa hàng.
 *   php purchase.php <địa chỉ cửa hàng> <mã sản phẩm>
 */
declare(strict_types=1);
[, $shop, $product] = $argv;
$jar = tempnam(sys_get_temp_dir(), 'jar');

function http(string $method, string $url, $body = null, array $headers = []): array
{
    global $jar;
    $c = curl_init($url);
    curl_setopt_array($c, [CURLOPT_CUSTOMREQUEST => $method, CURLOPT_RETURNTRANSFER => true, CURLOPT_HEADER => true, CURLOPT_COOKIEJAR => $jar, CURLOPT_COOKIEFILE => $jar, CURLOPT_HTTPHEADER => $headers, CURLOPT_TIMEOUT => 30]);
    if ($body !== null) {
        curl_setopt($c, CURLOPT_POSTFIELDS, $body);
    }
    $r = curl_exec($c);
    if ($r === false) {
        throw new RuntimeException("$method $url: " . curl_error($c));
    }
    [$head, $text] = explode("\r\n\r\n", $r, 2) + [1 => ''];
    preg_match('/^location: (.*)$/mi', $head, $l);
    preg_match('/^nonce: (.*)$/mi', $head, $n);
    curl_close($c);
    return ['status' => (int) explode(' ', $head)[1], 'body' => $text, 'location' => trim($l[1] ?? ''), 'nonce' => trim($n[1] ?? '')];
}
function need(bool $ok, string $what, $detail = ''): void
{
    if (!$ok) {
        fwrite(STDERR, "HỎNG: $what\n" . (is_string($detail) ? $detail : json_encode($detail, JSON_UNESCAPED_UNICODE)) . "\n");
        exit(1);
    }
    echo "đạt   $what\n";
}
$store = function (string $method, string $path, ?array $data = null) use ($shop): array {
    static $nonce = '';
    $r = http($method, "$shop/?rest_route=/wc/store/v1/$path", $data === null ? null : json_encode($data), ['Content-Type: application/json', "Nonce: $nonce"]);
    $nonce = $r['nonce'] ?: $nonce;
    return ['json' => json_decode($r['body'], true)] + $r;
};
$state = function (int $id) use ($shop): array {
    return json_decode(http('GET', "$shop/index.php/kit/orders/wc-$id")['body'], true);
};
$place = function () use ($store, $product): array {
    $store('GET', 'cart');
    $r = $store('POST', 'cart/add-item', ['id' => (int) $product, 'quantity' => 2]);
    need($r['status'] === 201, 'bỏ hàng vào giỏ', $r['body']);
    $who = ['first_name' => 'An', 'last_name' => 'Nguyễn', 'address_1' => '1 Lê Lợi', 'city' => 'Huế', 'state' => '', 'postcode' => '530000', 'country' => 'VN', 'email' => 'an@example.com', 'phone' => '0900000000'];
    $r = $store('POST', 'checkout', ['billing_address' => $who, 'shipping_address' => array_diff_key($who, ['email' => 1]), 'payment_method' => 'paymentgateway']);
    need($r['status'] === 200 && ($r['json']['payment_result']['payment_status'] ?? '') === 'success', 'đặt hàng', $r['body']);
    return [$r['json']['order_id'], $r['json']['payment_result']['redirect_url'], $r['json']];
};
// Chọn kênh đầu tiên ở trang của core, tới cổng giả lập, bấm nút $action, về tới cửa hàng.
$pay = function (string $url, string $action): string {
    $page = http('GET', $url);
    need($page['status'] === 200 && preg_match('/name="channel" value="([^"]+)"/', $page['body'], $m) === 1, 'mở trang chọn cổng', $page['body']);
    $r = http('POST', $url, http_build_query(['channel' => html_entity_decode($m[1])]), ['Sec-Fetch-Site: same-origin', 'Origin: ' . preg_replace('#^(https?://[^/]+).*#', '$1', $url)]);
    need($r['status'] === 303 || $r['status'] === 302, 'chọn cổng', $r['body']);
    $r = http('POST', $r['location'], http_build_query(['action' => $action]));
    for ($i = 0; $i < 5 && $r['location'] !== '' && strpos($r['location'], 'order-received') === false; $i++) {
        $r = http('GET', ($r['location'][0] === '/' ? preg_replace('#^(https?://[^/]+).*#', '$1', $url) : '') . $r['location']);
    }
    if ($action === 'paid' || $action === 'silent') { // chưa trả xong thì khách ở lại trang của core để chọn lại
        need(strpos($r['location'], 'order-received') !== false, 'được đưa về cửa hàng', $r);
    }
    return $r['location'];
};

[$id, $url, $first] = $place();
need($state($id)['paid'] === false, 'chưa trả thì đơn chưa trả');
$back = $pay($url, 'paid');
$page = http('GET', $back);
need($page['status'] === 200 && strpos($page['body'], 'Chưa nhận được xác nhận') === false, 'trang cảm ơn không báo còn chờ', substr(strip_tags($page['body']), 0, 2000));
sleep(8); // chờ cả webhook tới, để thấy nếu bị ghi nhận hai lần
$s = $state($id);
need($s['paid'] === true && $s['times_paid'] === 1 && $s['status'] === 'processing', 'đơn được ghi nhận đúng một lần', $s);

// Hoàn tiền trong trang đơn hàng: một phần, quá số còn lại, rồi phần còn lại.
$refund = function (int $id, string $amount, bool $lose = false) use ($shop): array {
    return json_decode(http('POST', "$shop/index.php/kit/orders", json_encode(['id' => $id, 'refund' => $amount, 'lose' => $lose]), ['Content-Type: application/json'])['body'], true) ?: ['error' => 'không đọc được'];
};
$r = $refund($id, '200000');
need($r['error'] === '' && (float) $r['refunded'] === 200000.0, 'hoàn một phần', $r);
need(strpos(implode($state($id)['notes']), 'Cổng đã hoàn 200000 VND') !== false, 'đơn có ghi chú đã hoàn', $state($id));
$r = $refund($id, '400000');
need($r['error'] !== '' && (float) $r['refunded'] === 200000.0, 'hoàn quá số còn lại bị từ chối', $r);
$r = $refund($id, '100000', true);
need(strpos($r['error'], 'Chưa biết') !== false && (float) $r['refunded'] === 200000.0, 'mất câu trả lời thì chưa ghi sổ', $r);
$r = $refund($id, '50000');
need(strpos($r['error'], 'chưa rõ kết quả') !== false, 'chưa rõ lần trước thì không hoàn số khác', $r);
$r = $refund($id, '100000');
need($r['error'] === '' && (float) $r['refunded'] === 300000.0, 'bấm lại thì nhận đúng lần hoàn cũ', $r);
$r = $refund($id, '200000');
need($r['error'] === '' && $r['status'] === 'refunded', 'hoàn nốt phần còn lại', $r);
sleep(6); // webhook refund.succeeded tới sau không được ghi chú lần nữa
need(substr_count(implode($state($id)['notes']), 'Cổng đã hoàn') === 3, 'mỗi lần hoàn một ghi chú', $state($id));

// Sửa trạng thái trên URL khách quay về không được tính là đã trả.
[$id, $url, $order] = $place();
$url2 = str_replace([$first['order_key'], (string) $first['order_id']], [$order['order_key'], (string) $id], explode('&payment_id', $back)[0]);
$fake = http('GET', $url2 . '&status=paid&payment_id=pay_x');
need(strpos($fake['body'], 'Chưa nhận được xác nhận') !== false, 'trang quay về nói đang chờ', $url2 . ' ' . $fake['status']);
need($state($id)['paid'] === false, 'sửa URL quay về không làm đơn thành đã trả');

// Trả thiếu: giữ đơn lại cho người bán xem, không giao.
$pay($url, 'short');
sleep(4); // trang quay về chỉ hỏi core vài giây một lần cho mỗi đơn
http('GET', $url2); // core chờ người duyệt nên chưa báo; cửa hàng tự hỏi khi khách quay về, hoặc theo lịch
$s = $state($id);
need($s['paid'] === false && $s['times_paid'] === 0 && $s['status'] === 'on-hold', 'trả thiếu thì đơn bị giữ lại', $s);

// Khách huỷ ở cổng rồi trả lại.
[$id, $url] = $place();
$pay($url, 'failed');
need($state($id)['paid'] === false, 'huỷ thanh toán thì đơn chưa trả');
$pay($url, 'silent'); // cổng không báo cho core: core tự hỏi lại cổng, cửa hàng nhận webhook dù khách chưa quay về
for ($i = 0; $i < 20 && !($s = $state($id))['paid']; $i++) {
    sleep(1);
}
need($s['paid'] === true && $s['times_paid'] === 1, 'trả lại sau khi huỷ, cổng không báo', $s);

$do = function (array $what) use ($shop): void {
    $r = http('POST', "$shop/index.php/kit/orders", json_encode($what), ['Content-Type: application/json']);
    need($r['status'] === 200, 'việc của người bán', $r);
};
$wait = function (int $id, callable $ok) use ($state): array {
    for ($i = 0; $i < 20 && !$ok($s = $state($id)); $i++) {
        sleep(1);
    }
    return $s;
};

// WooCommerce muốn tự huỷ đơn quá hạn, nhưng khách còn đang trả.
[$id, $url] = $place();
$do(['id' => $id, 'auto_cancel' => true]);
$s = $state($id);
need($s['status'] === 'pending', 'không tự huỷ đơn khách đang trả', $s);

// Người bán huỷ đơn rồi tiền mới về: đơn sống lại.
$do(['id' => $id, 'set_status' => 'cancelled']);
$pay($url, 'paid');
$s = $wait($id, function ($s) { return $s['paid']; });
need($s['status'] === 'processing' && $s['times_paid'] === 1, 'tiền về sau khi đơn bị huỷ thì đơn sống lại', $s);

// Đơn đã chuyển sang cách trả khác và đang giao: chỉ ghi chú, không tính là trả lần nữa.
[$id, $url] = $place();
$do(['id' => $id, 'set_status' => 'processing']);
$before = $state($id);
$pay($url, 'paid');
$s = $wait($id, function ($s) { return strpos(implode($s['notes']), 'đối chiếu') !== false; });
need(strpos(implode($s['notes']), 'đối chiếu') !== false && $s['times_paid'] === $before['times_paid'] && $s['status'] === 'processing', 'tiền về khi đơn không còn chờ thì ghi chú cho người bán', $s);
echo "đã mua trọn vẹn đơn hàng\n";
