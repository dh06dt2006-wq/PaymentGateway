<?php
// Mua và hoàn tiền trọn vẹn với core thật và cổng giả lập: php purchase.php <địa chỉ WHMCS giả>
declare(strict_types=1);
require __DIR__ . '/../../woocommerce/tests/http.php';
[, $site] = $argv;
$kit = function (string $path, ?array $data = null) use ($site): array {
    $r = http($data === null ? 'GET' : 'POST', "$site/kit.php$path", $data === null ? null : json_encode($data), ['Content-Type: application/json']);
    return (json_decode($r['body'], true) ?: ['error' => $r['body']]) + ['http' => $r['status']];
};
$pay = function (string $url, string $action): array {
    $page = http('GET', $url);
    need(preg_match('/name="channel" value="([^"]+)"/', $page['body'], $m) === 1, 'mở trang chọn cổng', $page['body']);
    $gate = http('POST', $url, http_build_query(['channel' => $m[1]]), ['Sec-Fetch-Site: same-origin'])['location'];
    return [$gate, http('POST', $gate, http_build_query(['action' => $action]))['location']];
};
$wait = function (string $order, callable $ok) use ($kit): array {
    for ($i = 0; $i < 90 && !$ok($s = $kit("/orders/$order")); $i++) {
        sleep(1);
    }
    return $s;
};
$out = function (array $s): array {
    return array_values(array_filter(array_column($s['transactions'], 'amountout')));
};

$r = $kit('/orders', ['order_id' => 'a', 'amount' => 300000, 'currency' => 'VND']);
need($kit('/orders/a')['paid'] === false, 'chưa trả thì hoá đơn chưa trả', $r);
need($kit('/orders', ['order_id' => 'a', 'amount' => 300000, 'currency' => 'VND'])['checkout_url'] === $r['checkout_url'], 'bấm lại thì vẫn một thanh toán', $r);
$pay($r['checkout_url'], 'paid');
$s = $wait('a', function ($s) { return $s['paid']; });
need($s['paid'] && $s['times_paid'] === 1 && $s['transactions'][0]['amountin'] == 300000, 'hoá đơn được ghi nhận đúng một lần', $s);
$again = $kit('/orders', ['order_id' => 'a', 'amount' => 300000, 'currency' => 'VND'])['checkout_url'];
need(strpos($again, "$site/viewinvoice.php") === 0 && $kit('/orders/a')['times_paid'] === 1, 'đã trả thì về lại hoá đơn', $again);

$f = $kit('/refund', ['order_id' => 'a', 'amount' => '100000.00']);
need($f['status'] === 'success', 'hoàn một phần', $f);
need($kit('/refund', ['order_id' => 'a', 'amount' => '900000.00'])['status'] === 'declined', 'hoàn quá số còn lại bị từ chối');
$lost = $kit('/refund', ['order_id' => 'a', 'amount' => '50000.00', 'lose' => true]);
need($kit('/refund', ['order_id' => 'a', 'amount' => '70000.00'])['status'] === 'error', 'lần trước chưa ghi thì không hoàn số khác');
$f = $kit('/refund', ['order_id' => 'a', 'amount' => '50000.00']);
need($f['status'] === 'success' && $f['transid'] === $lost['transid'], 'bấm lại thì nhận đúng lần hoàn cũ', $f);
sleep(33); // webhook refund.succeeded được nhường lần đầu, tới lại sau 30 giây
need($out($kit('/orders/a')) == [100000, 50000], 'mỗi lần hoàn ghi một lần', $kit('/orders/a'));

// Trình duyệt tắt giữa chừng: WHMCS không ghi được lần hoàn, webhook ghi thay.
$kit('/refund', ['order_id' => 'a', 'amount' => '25000.00', 'lose' => true]);
need($out($wait('a', function ($s) use ($out) { return count($out($s)) === 3; })) == [100000, 50000, 25000], 'webhook ghi lần hoàn mà WHMCS bỏ lỡ', $kit('/orders/a'));

// Giá bằng USD, thu bằng VND: hoá đơn nhận đúng số USD. Hoàn và khiếu nại ở phía cổng cũng được ghi lại.
$r = $kit('/orders', ['order_id' => 'b', 'amount' => 260000, 'currency' => 'VND', 'base' => 'USD', 'total' => '10.00']);
[$gate] = $pay($r['checkout_url'], 'paid');
$s = $wait('b', function ($s) { return $s['paid']; });
need($s['paid'] && $s['transactions'][0]['amountin'] == 10, 'quy đổi tiền tệ', $s);
http('POST', $gate, 'action=refund');
http('POST', $gate, 'action=dispute');
$s = $wait('b', function ($s) { return count($s['log']) >= 2; });
need(count($out($s)) === 1 && $out($s)[0] > 0 && $out($s)[0] <= 10 && strpos(implode($s['log']), 'khiếu nại') !== false, 'hoàn và khiếu nại ở cổng', $s);
