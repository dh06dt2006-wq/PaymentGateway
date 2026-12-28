<?php
/*
 * Cửa hàng mẫu dùng SDK PHP. Không phải code chạy thật.
 *
 *   CORE_URL=http://127.0.0.1:18099 API_KEY=pgs_… WEBHOOK_SECRET=whsec_… \
 *   PHP_CLI_SERVER_WORKERS=8 php -S 127.0.0.1:9000 examples/php/app.php
 *
 * Hai đường dẫn /orders không có đăng nhập, chỉ để bộ kiểm thử điều khiển. Đừng mở chúng ra ngoài.
 */
declare(strict_types=1);

use PaymentGateway\Client;
use PaymentGateway\SignatureError;
use PaymentGateway\Webhook;

spl_autoload_register(function (string $class): void { // dùng Composer thì thay bằng vendor/autoload.php
    if (strpos($class, 'PaymentGateway\\') === 0) {
        require __DIR__ . '/../../sdk/php/src/' . substr($class, 15) . '.php';
    }
});

function reply(int $status, array $data = []): void
{
    http_response_code($status);
    header('Content-Type: application/json');
    echo json_encode((object) $data);
}

$db = new PDO('sqlite:' . (getenv('DB_FILE') ?: sys_get_temp_dir() . '/pgw-php-example.sqlite'), null, null, [PDO::ATTR_TIMEOUT => 10]);
$db->exec('CREATE TABLE IF NOT EXISTS orders (id TEXT PRIMARY KEY, amount INT, currency TEXT, paid INT DEFAULT 0, times_paid INT DEFAULT 0)');
$pay = new Client(getenv('CORE_URL'), getenv('API_KEY'));
$path = parse_url($_SERVER['REQUEST_URI'], PHP_URL_PATH);
$body = file_get_contents('php://input');

try {
    if ($path === '/webhook') {
        $event = Webhook::parse($_SERVER['HTTP_X_SIGNATURE'] ?? '', $body, getenv('WEBHOOK_SECRET'));
        if ($event['type'] === 'payment.paid') {
            $p = $pay->getPayment($event['data']['id']); // không tin nội dung tin, hỏi lại core
            $find = $db->prepare('SELECT * FROM orders WHERE id=?');
            $find->execute([substr($p['request_id'], strlen('order-'))]);
            $order = $find->fetch(PDO::FETCH_ASSOC);
            $find->closeCursor(); // SQLite: còn đang đọc thì không ghi được
            if ($order && Client::isPaid($p, 'order-' . $order['id'], (int) $order['amount'], $order['currency'])) {
                // Chỉ một lần chạy thắng; đặt việc giao hàng trong cùng transaction với câu lệnh này.
                $db->prepare('UPDATE orders SET paid=1, times_paid=times_paid+1 WHERE id=? AND paid=0')->execute([$order['id']]);
            }
        }
        reply(200);
    } elseif ($path === '/orders') {
        $o = json_decode($body, true);
        $db->prepare('INSERT OR IGNORE INTO orders (id, amount, currency) VALUES (?,?,?)')->execute([$o['order_id'], $o['amount'], $o['currency']]);
        // request_id theo mã đơn: mất mạng rồi gọi lại vẫn là một thanh toán.
        $p = $pay->createPayment(['request_id' => 'order-' . $o['order_id'], 'amount' => $o['amount'], 'currency' => $o['currency'], 'description' => 'Đơn hàng ' . $o['order_id']]);
        reply(200, ['checkout_url' => $p['checkout_url']]);
    } else {
        $find = $db->prepare('SELECT paid, times_paid FROM orders WHERE id=?');
        $find->execute([rawurldecode(substr($path, strlen('/orders/')))]);
        $row = $find->fetch(PDO::FETCH_ASSOC);
        $row ? reply(200, ['paid' => (bool) $row['paid'], 'times_paid' => (int) $row['times_paid']]) : reply(404);
    }
} catch (SignatureError $e) {
    reply(401);
} catch (\PaymentGateway\Error $e) {
    error_log($e->getMessage());
    reply(502); // với webhook: core sẽ gửi lại
}
