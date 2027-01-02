<?php
// Khách bấm nút thanh toán trên hoá đơn thì tới đây, rồi được đưa sang trang chọn cách trả tiền.
require_once __DIR__ . '/../../../init.php';
App::load_function('gateway');
App::load_function('invoice');
require_once __DIR__ . '/load.php';

[$status, $location, $text] = PaymentGatewayWhmcs\Gateway::start(getGatewayVariables(PaymentGatewayWhmcs\Gateway::MODULE), (string) ($_POST['t'] ?? ''));
http_response_code($status);
header('Cache-Control: no-store');
header('Referrer-Policy: same-origin');
header($location !== '' ? "Location: $location" : 'Content-Type: text/plain; charset=utf-8');
echo $text;
