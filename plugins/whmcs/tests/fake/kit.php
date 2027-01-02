<?php
// Điều khiển WHMCS giả: hai đường dẫn của bộ kiểm thử chung, và vài việc của người bán. Không có trong gói cài.
require __DIR__ . '/init.php';
require __DIR__ . '/modules/gateways/paymentgateway.php';

$path = (string) ($_SERVER['PATH_INFO'] ?? '');
$in = json_decode(file_get_contents('php://input'), true) ?: [];
header('Content-Type: application/json');
$params = function (array $i, string $amount, string $currency): array {
    $site = run("SELECT value FROM tblconfiguration WHERE setting='SystemURL'")[0]['value'];
    return getGatewayVariables('paymentgateway') + ['invoiceid' => $i['id'], 'description' => "Hoá đơn #{$i['id']}", 'amount' => $amount, 'currency' => $currency, 'systemurl' => $site, 'returnurl' => "$site/viewinvoice.php?id={$i['id']}", 'langpaynow' => 'Trả ngay'];
};
if ($path === '/orders') { // khách mở hoá đơn rồi bấm nút
    $client = run('SELECT c.id FROM tblclients c JOIN tblcurrencies m ON m.id=c.currency WHERE m.code=?', $in['base'] ?? $in['currency'])[0]['id'];
    $amount = $in['currency'] === 'VND' ? $in['amount'] . '.00' : number_format($in['amount'] / 100, 2, '.', '');
    run("INSERT OR IGNORE INTO tblinvoices (userid, total, status, kit) VALUES (?,?,'Unpaid',?)", $client, $in['total'] ?? $amount, $in['order_id']);
    $html = paymentgateway_link($params(run('SELECT * FROM tblinvoices WHERE kit=?', $in['order_id'])[0], $amount, $in['currency']));
    if (!preg_match('/action="([^"]+)".*name="t" value="([^"]+)"/', $html, $m)) {
        http_response_code(500);
        exit($html);
    }
    $c = curl_init(html_entity_decode($m[1]));
    curl_setopt_array($c, [CURLOPT_POSTFIELDS => http_build_query(['t' => html_entity_decode($m[2])]), CURLOPT_RETURNTRANSFER => true]);
    $text = curl_exec($c);
    $status = curl_getinfo($c, CURLINFO_RESPONSE_CODE);
    http_response_code($status === 303 ? 200 : 502);
    echo json_encode(['checkout_url' => curl_getinfo($c, CURLINFO_REDIRECT_URL), 'text' => $text]);
} elseif ($path === '/refund') { // người bán bấm hoàn tiền; WHMCS chỉ ghi khi hàm trả success
    $i = run('SELECT * FROM tblinvoices WHERE kit=?', $in['order_id'])[0];
    $t = run('SELECT transid FROM tblaccounts WHERE invoiceid=? AND amountin > 0', $i['id'])[0];
    $r = paymentgateway_refund($params($i, $in['amount'], $in['currency'] ?? 'VND') + $t);
    if ($r['status'] === 'success' && empty($in['lose'])) {
        run('INSERT INTO tblaccounts (invoiceid, transid, amountout) VALUES (?,?,?)', $i['id'], $r['transid'], (float) $in['amount']);
    }
    echo json_encode($r);
} else {
    $i = run('SELECT * FROM tblinvoices WHERE kit=?', rawurldecode(substr($path, strlen('/orders/'))))[0] ?? null;
    if (!$i) {
        http_response_code(404);
        exit('{}');
    }
    $t = run('SELECT transid, amountin, amountout FROM tblaccounts WHERE invoiceid=?', $i['id']);
    echo json_encode(['paid' => $i['status'] === 'Paid', 'times_paid' => count(array_filter(array_column($t, 'amountin'))), 'transactions' => $t,
        'log' => array_column(run('SELECT description FROM tblactivitylog WHERE description LIKE ?', "%#{$i['id']},%"), 'description')]);
}
