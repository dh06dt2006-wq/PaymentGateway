<?php
// Kiểm thử từng hàm của module trên WHMCS giả, với câu trả lời của core dựng sẵn. WHMCS_ROOT là nơi đã giải nén gói
// module và chép fake/ vào, xem stage.sh.
declare(strict_types=1);

$root = getenv('WHMCS_ROOT');
putenv('DB_FILE=' . ($dbFile = tempnam(sys_get_temp_dir(), 'whmcs')));
require "$root/init.php";
require "$root/modules/gateways/paymentgateway.php";

use PaymentGatewayWhmcs\Gateway;

$count = 0;
function check(bool $ok, string $name, $detail = null): void
{
    global $count;
    $count++;
    if (!$ok) {
        fwrite(STDERR, "HỎNG: $name " . json_encode($detail, JSON_UNESCAPED_UNICODE) . "\n");
        define('TEST_FAILED', true);
        exit(1);
    }
}

const SECRET = 'whsec_x';
const SITE = 'https://host.example/whmcs';
$settings = ['name' => 'PaymentGateway', 'coreUrl' => 'https://core.example', 'apiKey' => 'pgs_A_b', 'webhookSecret' => SECRET];
run('INSERT INTO tblconfiguration VALUES (?,?)', 'SystemURL', SITE . '/');
run("INSERT INTO tblcurrencies VALUES (1,'VND'),(2,'USD')");
run('INSERT INTO tblclients VALUES (1,1),(2,2)');
run("INSERT INTO tblinvoices VALUES (10,1,250000,'Unpaid','a'),(11,2,10,'Unpaid','b'),(12,9,10,'Unpaid','c')");
$params = function (int $invoice, string $amount, string $currency) use ($settings): array {
    return $settings + ['invoiceid' => $invoice, 'description' => 'Hosting "A" - #' . $invoice, 'amount' => $amount, 'currency' => $currency, 'systemurl' => SITE . '/', 'returnurl' => SITE . "/viewinvoice.php?id=$invoice", 'langpaynow' => 'Trả <ngay>'];
};

// Core giả: mỗi lần gọi lấy câu trả lời kế tiếp.
$answers = $seen = [];
Gateway::$send = function (string $method, string $url, array $headers, string $body) use (&$answers, &$seen): array {
    $seen[] = [$method, substr($url, strlen('https://core.example/api/v1/')), json_decode($body, true)];
    $a = array_shift($answers);
    if ($a === null) {
        throw new RuntimeException('đứt mạng');
    }
    return [$a['http'] ?? 200, json_encode($a)];
};
$core = function (...$a) use (&$answers, &$seen): void {
    $answers = $a;
    $seen = [];
};

// ---- Nút thanh toán ----
$token = function (string $html): string {
    check(preg_match('/name="t" value="([^"]+)"/', $html, $m) === 1, 'có nút', $html);
    return html_entity_decode($m[1]);
};
$html = Gateway::link($params(10, '250000.00', 'VND'));
check(strpos($html, 'action="' . SITE . '/modules/gateways/paymentgateway/start.php"') !== false && strpos($html, 'Trả &lt;ngay&gt;') !== false, 'nút', $html);
$t = $token($html);
$usd = $token(Gateway::link($params(11, '260000.00', 'VND')));
foreach ([[['coreUrl' => ''] + $params(10, '1.00', 'VND'), 'chưa cài đặt'], [$params(10, '1.00', 'EUR'), 'tiền tệ lạ'], [$params(10, '1.50', 'VND'), 'đồng lẻ'], [$params(12, '1.00', 'VND'), 'không rõ tiền tệ của khách']] as [$p, $why]) {
    check(strpos(Gateway::link($p), '<form') === false, $why);
}

$pending = ['id' => 'pay_1', 'status' => 'pending', 'checkout_url' => 'https://core.example/pay/pay_1'];
$core($pending);
check(Gateway::start($settings, $t) === [303, 'https://core.example/pay/pay_1', ''], 'mở trang thanh toán');
$request = $seen[0][2];
check($request['amount'] === 250000 && $request['currency'] === 'VND' && $request['return_url'] === SITE . '/viewinvoice.php?id=10' && preg_match('/^whmcs-[0-9a-f]{8}-10-250000\.00-VND-250000-VND-1$/', $request['request_id']) === 1, 'nội dung gửi core', $request);
$core($pending);
Gateway::start($settings, $usd);
$usdRequest = $seen[0][2];
check(strpos($usdRequest['request_id'], '-11-10.00-USD-260000-VND-1') !== false, 'quy đổi: nhớ số tiền gốc', $usdRequest);

check(Gateway::start(['apiKey' => ''] + $settings, $t)[0] === 503, 'đang tắt');
foreach ([$t . 'x', 'x' . $t, '', 'a', str_replace('.', 'A.', $t)] as $bad) {
    check(Gateway::start($settings, $bad)[0] === 400, 'nút bị sửa', $bad);
}
$old = base64_encode(json_encode([10, 1, 'VND', '1', 'VND', 'x', SITE, time() - 1]));
check(Gateway::start($settings, $old . '.' . hash_hmac('sha256', "whmcs|$old", 'pgs_A_b')) === [400, '', 'Trang đã mở quá lâu. Hãy mở lại hoá đơn.'], 'nút quá cũ');

$core(['status' => 'expired'], ['http' => 409, 'error' => ['code' => 'request_id_conflict']], $pending);
check(Gateway::start($settings, $t)[0] === 303 && substr($seen[2][2]['request_id'], -2) === '-3', 'hết hạn hoặc đổi nội dung thì dùng mã kế tiếp', $seen);
$core(...array_fill(0, 50, ['status' => 'failed']));
check(Gateway::start($settings, $t)[0] === 502, 'không thử mãi');
$core(['http' => 400, 'error' => ['code' => 'x', 'message' => 'return_url lạ']]);
check(Gateway::start($settings, $t)[0] === 502 && strpos(run('SELECT data FROM gatewaylog ORDER BY rowid DESC')[0]['data'], 'return_url lạ') !== false, 'core từ chối thì có trong Gateway Log');
$core(['status' => 'review']);
check(Gateway::start($settings, $t)[1] === SITE . '/viewinvoice.php?id=10', 'đang duyệt thì không trả lại');

// ---- Nhận tin ----
$hook = function (string $type, array $data, string $secret = SECRET) use ($settings): array {
    $body = json_encode(['event_id' => 'e', 'type' => $type, 'data' => $data]);
    return Gateway::webhook($settings, 't=' . time() . ',v1=' . hash_hmac('sha256', time() . '.' . $body, $secret), $body);
};
$paid = ['id' => 'pay_1', 'status' => 'paid', 'paid_amount' => 250000, 'provider_txn_id' => 'X'] + $request;
$rows = function (string $transid): int {
    return count(run('SELECT 1 FROM tblaccounts WHERE transid=?', $transid));
};
$activity = function (string $text): int {
    return count(run('SELECT 1 FROM tblactivitylog WHERE description LIKE ?', "%$text%"));
};
check($hook('payment.paid', ['id' => 'pay_1'], 'sai')[0] === 401, 'sai chữ ký');
check(Gateway::webhook(['coreUrl' => ''] + $settings, '', '')[0] === 503, 'nhận tin khi chưa cài đặt');
check($hook('ping', [])[0] === 200 && $hook('payment.failed', [])[0] === 200, 'loại tin khác');
$core();
check($hook('payment.paid', ['id' => 'pay_1'])[0] === 502, 'không hỏi lại được core thì để gửi lại');
foreach ([['status' => 'pending'], ['paid_amount' => 1]] as $bad) {
    $core($bad + $paid);
    check($hook('payment.paid', ['id' => 'pay_1'])[0] === 200 && $rows('pay_1') === 0, 'chưa đủ điều kiện thì không ghi', $bad);
}
foreach ([['amount' => 1, 'paid_amount' => 1], ['currency' => 'USD']] as $bad) {
    $core($bad + $paid);
    check($hook('payment.paid', ['id' => 'pay_1'])[0] === 502 && $rows('pay_1') === 0, 'khác số đã đòi', $bad);
}
putenv('BREAK=addInvoicePayment');
$core($paid);
check($hook('payment.paid', ['id' => 'pay_1'])[0] === 502, 'WHMCS không ghi được thì để gửi lại');
putenv('BREAK');
$core($paid, $paid);
check($hook('payment.paid', ['id' => 'pay_1'])[0] === 200 && $hook('payment.paid', ['id' => 'pay_1'])[0] === 200 && $rows('pay_1') === 1, 'ghi đúng một lần');
$core($paid); // khách bấm trả lại sau khi đã trả
check(Gateway::start($settings, $t)[1] === SITE . '/viewinvoice.php?id=10' && $rows('pay_1') === 1, 'đã trả thì về hoá đơn');
$core(['id' => 'pay_2', 'status' => 'paid', 'paid_amount' => 260000] + $usdRequest);
$hook('payment.paid', ['id' => 'pay_2']);
check(run("SELECT amountin FROM tblaccounts WHERE transid='pay_2'")[0]['amountin'] == 10, 'ghi theo tiền tệ của khách');

foreach ([['whmcs-00000000-10-1-VND-250000-VND-1', 'website khác'], ['don-9', 'ứng dụng khác']] as [$rid, $why]) {
    $core(['id' => 'pay_9', 'request_id' => $rid] + $paid, ['id' => 'pay_9', 'request_id' => $rid, 'status' => 'pending'] + $paid);
    check($hook('payment.paid', ['id' => 'pay_9'])[0] === 200 && $hook('payment.paid', ['id' => 'pay_9'])[0] === 200 && $rows('pay_9') === 0 && $activity('tiền về pay_9') === 1, $why);
}
$gone = ['id' => 'pay_3', 'request_id' => str_replace('-10-', '-99-', $paid['request_id'])] + $paid;
$core($gone, $gone);
check($hook('payment.paid', ['id' => 'pay_3'])[0] === 200 && $hook('payment.paid', ['id' => 'pay_3'])[0] === 200 && $activity('tiền về pay_3') === 1, 'hoá đơn đã xoá thì báo người bán một lần');
$odd = ['duplicate_amount' => 5000, 'disputes' => [['id' => 'dp_1', 'status' => 'open', 'amount' => 250000, 'currency' => 'VND']]] + $paid;
$core($odd, $odd);
$hook('payment.disputed', ['id' => 'pay_1']);
$hook('payment.duplicate', ['id' => 'pay_1']);
check($activity('khiếu nại dp_1 open') === 1 && $activity('trả thừa pay_1 5000') === 1, 'khiếu nại và trả thừa');

// Tiến trình khác đang giữ khoá quá lâu thì để core gửi lại.
$lock = fopen("$dbFile.pgw_" . substr(hash('sha256', 'pay_1'), 0, 32) . '.lock', 'c');
flock($lock, LOCK_EX);
$core($paid);
check($hook('payment.paid', ['id' => 'pay_1'])[0] === 502, 'đang bận');
flock($lock, LOCK_UN);

// ---- Hoàn tiền ----
$refund = function (string $amount, string $currency = 'VND', string $transid = 'pay_1') use ($params): array {
    return Gateway::refund(['transid' => $transid] + $params(10, $amount, $currency));
};
$f = function (int $n, string $status, int $amount, string $finished = '2026-01-01T00:00:00Z'): array {
    return ['id' => "rf_$n", 'request_id' => "whmcs-hoan-pay_1-$n", 'status' => $status, 'amount' => $amount, 'currency' => 'VND', 'finished_at' => $finished, 'failure_reason' => 'hết tiền'];
};
$list = function (...$f): array {
    return ['data' => $f];
};
$core($paid, $list(['request_id' => 'don-hoan'] + $f(9, 'succeeded', 1)), $f(1, 'succeeded', 1000));
check($refund('1000.00') === ['status' => 'success', 'transid' => 'rf_1', 'rawdata' => $f(1, 'succeeded', 1000)] && $seen[2][1] === 'payments/pay_1/refunds' && $seen[2][2]['request_id'] === 'whmcs-hoan-pay_1-1', 'hoàn tiền', $seen);
$core($paid, $list($f(1, 'succeeded', 1000)));
check($refund('1000.00')['transid'] === 'rf_1' && count($seen) === 2, 'đã hoàn mà chưa ghi thì trả lại lần cũ');
$core($paid, $list($f(1, 'succeeded', 1000)));
check($refund('2000.00')['status'] === 'error', 'chưa ghi lần trước thì chưa hoàn số khác');
$core($paid, $list($f(1, 'pending', 1000)));
check($refund('1000.00')['status'] === 'error' && count($seen) === 2, 'đang chờ thì không hoàn thêm');
run("INSERT INTO tblaccounts (invoiceid, transid, amountout) VALUES (10,'rf_1',1000)");
$core($paid, $list($f(1, 'succeeded', 1000), $f(2, 'failed', 1000)), $f(3, 'pending', 1000));
check($refund('1000.00')['status'] === 'error' && $seen[2][2]['request_id'] === 'whmcs-hoan-pay_1-3', 'lần sau dùng mã kế tiếp', $seen);
$core($paid, $list(), $f(1, 'failed', 1000));
check($refund('1000.00') === ['status' => 'declined', 'rawdata' => 'Cổng từ chối: hết tiền'], 'cổng từ chối');
$core();
check($refund('1000.00')['status'] === 'error', 'mất mạng');
$core(['http' => 404, 'error' => ['code' => 'not_found', 'message' => 'không có']]);
check($refund('1000.00')['status'] === 'declined', 'core từ chối');
$core($paid);
check($refund('1.00', 'USD')['status'] === 'declined', 'khác tiền tệ');
$core($paid);
check($refund('1.50')['status'] === 'declined', 'đồng lẻ');

$told = function (array $p, array $f) use ($core, $list, $hook): array {
    $core($p, $list($f));
    return $hook('refund.succeeded', ['id' => $f['id'], 'payment_id' => $p['id']]);
};
check($told($paid, $f(4, 'pending', 1000)) === [200, 'bỏ qua'], 'core nói chưa xong');
check($told(['request_id' => 'don-9'] + $paid, $f(4, 'succeeded', 1000)) === [200, 'bỏ qua'], 'thanh toán của ứng dụng khác');
check($told($paid, $f(1, 'succeeded', 1000)) === [200, 'đã ghi'], 'đã ghi rồi');
check($told($paid, $f(4, 'succeeded', 1000, gmdate('Y-m-d\TH:i:s\Z')))[0] === 503, 'nhường WHMCS tự ghi');
check($told($paid, $f(4, 'succeeded', 1000)) === [200, 'ok'] && $rows('rf_4') === 1 && $activity('hoàn tiền rf_4') === 1, 'ghi thay WHMCS');
check($told(['id' => 'pay_2', 'status' => 'paid'] + $usdRequest, ['request_id' => 'rieng'] + $f(5, 'succeeded', 130000)) === [200, 'ok'] && run("SELECT amountout FROM tblaccounts WHERE transid='rf_5'")[0]['amountout'] == 5, 'hoàn một nửa theo tiền tệ của khách');
putenv('BREAK=AddTransaction');
check($told($paid, $f(6, 'succeeded', 1000))[0] === 502, 'WHMCS không ghi được lần hoàn');
putenv('BREAK');

// ---- Các file WHMCS hoặc trình duyệt gọi thẳng ----
check(paymentgateway_MetaData()['APIVersion'] === '1.1' && array_diff(['coreUrl', 'apiKey', 'webhookSecret'], array_keys(paymentgateway_config())) === [], 'ô cài đặt');
check(strpos(paymentgateway_link($params(10, '1.00', 'VND')), '<form') !== false, 'hàm link');
$core();
check(paymentgateway_refund(['transid' => 'x'] + $params(10, '1.00', 'VND'))['status'] === 'error', 'hàm refund');
foreach (array_slice($settings, 1) as $k => $v) {
    run('INSERT INTO gateway VALUES (?,?)', $k, $v);
}
$page = function (string $file) use ($root): array {
    ob_start();
    require "$root/modules/gateways/$file";
    return [http_response_code(), ob_get_clean()];
};
$_POST['t'] = $t;
$core($pending);
check($page('paymentgateway/start.php') === [303, ''], 'trang bấm nút');
$_POST['t'] = 'x';
check($page('paymentgateway/start.php')[0] === 400, 'trang bấm nút, nút hỏng');
$_SERVER['HTTP_X_SIGNATURE'] = 'x';
check($page('callback/paymentgateway.php')[0] === 401, 'trang nhận tin');
array_map('unlink', glob("$dbFile*"));
echo "đạt $count mục\n";
