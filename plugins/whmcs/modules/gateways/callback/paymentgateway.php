<?php
// Nhận tin từ PaymentGateway. Không cần đăng nhập: chữ ký quyết định tin có được đọc hay không.
require_once __DIR__ . '/../../../init.php';
App::load_function('gateway');
App::load_function('invoice');
require_once __DIR__ . '/../paymentgateway/load.php';

[$status, $text] = PaymentGatewayWhmcs\Gateway::webhook(getGatewayVariables(PaymentGatewayWhmcs\Gateway::MODULE), (string) ($_SERVER['HTTP_X_SIGNATURE'] ?? ''), file_get_contents('php://input'));
http_response_code($status);
header('Content-Type: text/plain; charset=utf-8');
echo $text;
