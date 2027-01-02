# SDK PHP cho PaymentGateway

Ký yêu cầu, tạo và xem thanh toán, kiểm tra webhook. Cần PHP 7.4 trở lên và `ext-curl`, không kéo theo thư viện nào.

## Cài

Tải `paymentgateway-php-….zip` ở trang phát hành, giải nén vào `lib/paymentgateway-php`, rồi:

```sh
composer config repositories.paymentgateway path lib/paymentgateway-php
composer require paymentgateway/sdk:@dev
```

## Nút Kết nối

Để người bán không phải chép khoá:

```php
use PaymentGateway\Connect;

// Khi người quản trị bấm nút. Trang này phải có đăng nhập và chống CSRF.
$c = Connect::start('https://pay.example.com', [
    'site'        => 'https://shop.example',
    'webhook_url' => 'https://shop.example/webhook',
    'return_url'  => 'https://shop.example/admin/connected',
    'platform'    => 'Tên ứng dụng của bạn',
    'scope'       => 'checkout:create payment:read payment:refund',
]);
$_SESSION['pgw'] = $c;
header('Location: ' . $c['url']);

// Ở /admin/connected, vẫn trong phiên đó.
$c = $_SESSION['pgw'] ?? null;
unset($_SESSION['pgw']);
if (!$c || !hash_equals($c['state'], (string) ($_GET['state'] ?? '')) || empty($_GET['code'])) {
    exit('Chưa kết nối, hãy bấm lại.');
}
$k = Connect::finish('https://pay.example.com', (string) $_GET['code'], $c['verifier']);
// Cất $k['api_key'] và $k['webhook_secret'] ở máy chủ. $k['scopes'] là quyền người bán thực sự cho.
```

Ngắt kết nối: `$pay->disconnect()`.

## Tạo thanh toán

```php
use PaymentGateway\Client;
use PaymentGateway\Money;

$pay = new Client('https://pay.example.com', getenv('PAYMENTGATEWAY_API_KEY'));

$p = $pay->createPayment([
    'request_id' => 'order-1042',                       // theo mã đơn, gửi lại vẫn là một thanh toán
    'amount'     => Money::toMinor('100000', 'VND'),    // đơn vị nhỏ nhất, không dùng số thực
    'currency'   => 'VND',
    'return_url' => 'https://shop.example/xong',
]);
header('Location: ' . $p['checkout_url']);
```

Mất câu trả lời thì SDK tự gửi lại một lần. Vẫn lỗi thì ném `PaymentGateway\Error`; `isTemporary()` cho biết gửi lại sau có ích hay không.

## Nhận webhook

```php
use PaymentGateway\SignatureError;
use PaymentGateway\Webhook;

try {
    $event = Webhook::parse($_SERVER['HTTP_X_SIGNATURE'] ?? '', file_get_contents('php://input'), getenv('PAYMENTGATEWAY_WEBHOOK_SECRET'));
} catch (SignatureError $e) {
    http_response_code(401);
    exit;
}
if ($event['type'] === 'payment.paid') {
    $p = $pay->getPayment($event['data']['id']);        // luôn hỏi lại, đừng tin nội dung tin
    // Tìm đơn theo $p['request_id'], rồi:
    if (Client::isPaid($p, 'order-1042', 100000, 'VND')) {
        // Đánh dấu đã trả bằng một câu lệnh chỉ thành công một lần:
        // UPDATE orders SET paid = 1 WHERE id = ? AND paid = 0
    }
}
```

## Hoàn tiền

```php
$r = $pay->createRefund($p['id'], ['request_id' => 'order-1042-hoan-1', 'amount' => 40000, 'reason' => 'Trả hàng']);
```

Key phải được bật quyền hoàn tiền và có hạn mức mỗi ngày. `status` là `succeeded`, `failed`, hoặc `pending` khi cổng chưa trả lời; khi đó chờ webhook `refund.succeeded` hay `refund.failed`. Ném lỗi có `isTemporary()` thì gửi lại **đúng `request_id` cũ**, vì tiền có thể đã được hoàn.

Ví dụ chạy được: `examples/php/app.php` trong mã nguồn. Phần chưa có hàm riêng thì gọi `$pay->call('GET', '/api/v1/…')`; danh sách ở `docs/api/openapi.json`.

## Kiểm thử

```sh
php sdk/php/tests/run.php
```
