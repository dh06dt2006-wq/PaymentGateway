<?php
// php sdk/php/tests/run.php: chữ ký khớp bộ mẫu chung, và mọi địa chỉ SDK gọi đều có trong OpenAPI.
declare(strict_types=1);

namespace PaymentGateway;

foreach (['Error', 'SignatureError', 'Money', 'Webhook', 'Client', 'Connect'] as $c) {
    require __DIR__ . "/../src/$c.php";
}
$docs = __DIR__ . '/../../../docs/api';
$count = 0;
function check(bool $ok, string $name): void
{
    global $count;
    $count++;
    if (!$ok) {
        fwrite(STDERR, "HỎNG: $name\n");
        define('TEST_FAILED', true); // cho scripts/php-coverage.php
        exit(1);
    }
}
function fails(callable $f, string $class): bool
{
    try {
        $f();
    } catch (\Throwable $e) {
        return $e instanceof $class;
    }
    return false;
}

$v = json_decode(file_get_contents("$docs/vectors.json"), true);
foreach ($v['requests'] as $r) {
    check(Client::sign($r['key'], $r['timestamp'], $r['nonce'], $r['method'], $r['uri'], $r['body']) === $r['signature'], $r['name']);
}
foreach ($v['webhooks'] as $w) {
    check(fails(fn() => Webhook::parse($w['header'], $w['body'], $w['secret'], $w['now']), SignatureError::class) !== $w['valid'], $w['name']);
}
$now = 1798300800;
check(fails(fn() => Webhook::parse("t=$now,v1=" . hash_hmac('sha256', "$now.{}", ''), '{}', '', $now), SignatureError::class), 'khoá rỗng');

foreach (['khong-phai-json', '[]', '{"type":1,"data":{}}', '{"type":"a"}'] as $body) {
    check(fails(fn() => Webhook::parse("t=$now,v1=" . hash_hmac('sha256', "$now.$body", 'k'), $body, 'k', $now), SignatureError::class), "khuôn dạng $body");
}

foreach ([['100000', 'VND', 100000], ['100000.00', 'VND', 100000], ['12.34', 'USD', 1234], ['19.99', 'USD', 1999], ['12', 'USD', 1200], ['12.3', 'USD', 1230], ['0.05', 'USD', 5], ['1.50000', 'USD', 150]] as [$s, $cur, $n]) {
    check(Money::toMinor($s, $cur) === $n, "$s $cur");
}
foreach ([['1.5', 'VND'], ['1.234', 'USD'], ['-1', 'USD'], ['1e5', 'VND'], ['1,000', 'VND'], ['', 'VND'], ["1\n", 'VND'], ['1', 'JPY']] as [$s, $cur]) {
    check(fails(fn() => Money::toMinor($s, $cur), \InvalidArgumentException::class), "phải từ chối $s $cur");
}
check(Money::toDecimal(5, 'USD') === '0.05' && Money::toDecimal(1234, 'USD') === '12.34' && Money::toDecimal(100000, 'VND') === '100000', 'toDecimal');

const KEY = 'pgs_ABC_bi-mat';
foreach (['http://pay.example.com', 'https://pay.example.com/x', 'pay.example.com', 'ftp://a', 'https://a@b.com', "https://a.com\n"] as $u) {
    check(fails(fn() => new Client($u, KEY), \InvalidArgumentException::class), "phải từ chối $u");
}
foreach (['', 'pgk_ABC_x', 'pgs_ABC', "pgs_ABC_x\r\nX: y"] as $k) {
    check(fails(fn() => new Client('https://a.com', $k), \InvalidArgumentException::class), "phải từ chối key $k");
}

// Mỗi hàm gọi đúng một địa chỉ có trong OpenAPI, và trường gửi đi là trường core biết.
$api = json_decode(file_get_contents("$docs/openapi.json"), true);
$seen = [];
$answers = [];
$client = new Client('https://a.com/', KEY, function (string $method, string $url, array $headers, string $body) use (&$seen, &$answers): array {
    $seen[] = [$method, substr($url, strlen('https://a.com')), $headers, $body];
    $a = array_shift($answers) ?? [200, '{}'];
    if ($a instanceof \Exception) {
        throw $a;
    }
    return $a;
});
$client->createPayment(['request_id' => 'a', 'amount' => 1, 'currency' => 'VND', 'description' => 'Đơn/1']);
$client->getPayment('pay_1');
$client->listChannels();
$client->quoteCredit(1, 'VND');
$client->ackCredit('pay_1');
$client->createRefund('pay_1', ['request_id' => 'f', 'amount' => 1]);
$client->listRefunds('pay_1');
$client->disconnect();
foreach ($seen as [$method, $uri, $h, $body]) {
    $path = str_replace('pay_1', '{id}', $uri);
    check(isset($api['paths'][$path][strtolower($method)]), "$method $path không có trong openapi.json");
    check($h['X-Signature'] === Client::sign(KEY, $h['X-Timestamp'], $h['X-Nonce'], $method, $uri, $body), "chữ ký $path");
}
check(strpos($seen[0][3], '"Đơn/1"') !== false, 'JSON giữ nguyên tiếng Việt');

$seen = [];
$answers = [new \RuntimeException('đứt'), [201, '{"id":"p"}']];
check($client->createPayment(['request_id' => 'a'])['id'] === 'p' && $seen[0][3] === $seen[1][3] && $seen[0][2]['X-Nonce'] !== $seen[1][2]['X-Nonce'], 'gửi lại cùng nội dung, khác nonce');
$seen = [];
$answers = [[502, ''], [200, '{"id":"f"}']];
check($client->createRefund('p', ['request_id' => 'f'])['id'] === 'f' && $seen[0][3] === $seen[1][3], 'hoàn tiền gửi lại nguyên request_id');
foreach ([[400, 1], [409, 1], [429, 1], [500, 2]] as [$status, $times]) {
    $seen = [];
    $answers = array_fill(0, 2, [$status, '{"error":{"code":"x","message":"m"}}']);
    try {
        $client->createPayment([]);
        check(false, "phải báo lỗi $status");
    } catch (Error $e) {
        check($e->status === $status && $e->errorCode === 'x' && $e->getMessage() === 'm' && count($seen) === $times, "lỗi $status");
    }
}
$answers = [[302, ''], [200, '<html>']];
check(fails(fn() => $client->getPayment('a'), Error::class) && fails(fn() => $client->getPayment('a'), Error::class), 'redirect và HTML là lỗi');

// Gửi thật bằng curl: đủ header và nội dung, không đi theo redirect, mất mạng là lỗi tạm thời.
$port = 20000 + getmypid() % 20000;
$server = proc_open(['php', '-S', "127.0.0.1:$port", __DIR__ . '/echo.php'], [2 => ['file', '/dev/null', 'w']], $pipes);
for ($i = 0; $i < 100 && !@fsockopen('127.0.0.1', $port); $i++) {
    usleep(50000);
}
$real = new Client("http://127.0.0.1:$port", KEY);
$r = $real->quoteCredit(7, 'VND');
check($r['method'] === 'POST' && $r['uri'] === '/api/v1/credit_quotes' && json_decode($r['body'], true) === ['amount' => 7, 'currency' => 'VND']
    && $r['signature'] === Client::sign(KEY, $r['timestamp'], $r['nonce'], 'POST', $r['uri'], $r['body']), 'gửi thật');
check($real->getPayment('a')['method'] === 'GET', 'GET thật');
try {
    $real->getPayment('di');
    check(false, 'phải báo lỗi khi bị chuyển hướng');
} catch (Error $e) {
    check($e->status === 302, 'không đi theo redirect');
}
proc_terminate($server);
proc_close($server);
try {
    $real->getPayment('a');
    check(false, 'phải báo lỗi khi mất mạng');
} catch (Error $e) {
    check($e->status === 0 && $e->isTemporary(), 'mất mạng');
}

// Nút Kết nối: verifier không nằm trên URL, và core tính lại được challenge.
$site = ['site' => 'https://shop.example', 'webhook_url' => 'https://shop.example/?a=1&b=2', 'return_url' => 'https://shop.example/về', 'scope' => 'checkout:create payment:read'];
$c = Connect::start('https://a.com/', $site);
parse_str(parse_url($c['url'], PHP_URL_QUERY), $q);
check(strpos($c['url'], 'https://a.com/connect?') === 0 && strpos($c['url'], $c['verifier']) === false && $q['state'] === $c['state'] && $q['webhook_url'] === $site['webhook_url'], 'địa chỉ kết nối');
check(preg_match('/^[A-Za-z0-9_-]{43}$/', $q['challenge']) === 1 && base64_decode(strtr($q['challenge'], '-_', '+/') . '=') === hash('sha256', $c['verifier'], true), 'challenge');
foreach ($api['paths']['/connect']['get']['parameters'] as $x) {
    check(!$x['required'] || isset($q[$x['name']]), 'thiếu tham số ' . $x['name']);
}
check(fails(fn() => Connect::start('http://a.com', $site), \InvalidArgumentException::class), 'kết nối qua http');
$sent = [];
$send = function (...$a) use (&$sent): array {
    $sent = $a;
    return [200, '{"api_key":"pgs_A_b"}'];
};
check(Connect::finish('https://a.com', 'pgc_1', 'v', $send)['api_key'] === 'pgs_A_b' && $sent[0] === 'POST' && $sent[1] === 'https://a.com/connect/token' && json_decode($sent[3], true) === ['code' => 'pgc_1', 'verifier' => 'v'], 'đổi mã');

$paid = ['status' => 'paid', 'request_id' => 'r', 'amount' => 5, 'paid_amount' => 5, 'currency' => 'VND'];
check(Client::isPaid($paid, 'r', 5, 'VND'), 'isPaid');
foreach (['status' => 'review', 'request_id' => 'x', 'amount' => 6, 'paid_amount' => 4, 'currency' => 'USD'] as $k => $bad) {
    check(!Client::isPaid([$k => $bad] + $paid, 'r', 5, 'VND'), "isPaid phải sai khi khác $k");
}
echo "đạt $count mục\n";
