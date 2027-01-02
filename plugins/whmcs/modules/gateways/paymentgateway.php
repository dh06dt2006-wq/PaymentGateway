<?php
/**
 * Cổng "PaymentGateway" cho WHMCS. WHMCS gọi các hàm paymentgateway_* dưới đây; phần việc nằm ở paymentgateway/Gateway.php.
 */
defined('WHMCS') || die('This file cannot be accessed directly');

require_once __DIR__ . '/paymentgateway/load.php';

use PaymentGatewayWhmcs\Gateway;

function paymentgateway_MetaData()
{
    return ['DisplayName' => 'PaymentGateway', 'APIVersion' => '1.1'];
}

function paymentgateway_config()
{
    return [
        'FriendlyName' => ['Type' => 'System', 'Value' => 'PaymentGateway'],
        'coreUrl' => ['FriendlyName' => 'Địa chỉ PaymentGateway', 'Type' => 'text', 'Size' => '50', 'Default' => '', 'Description' => 'Ví dụ https://pay.example.com, không có gì phía sau tên miền'],
        'apiKey' => ['FriendlyName' => 'API key', 'Type' => 'password', 'Size' => '60', 'Default' => '', 'Description' => 'Key dạng pgs_…, tạo ở tab API key. Muốn hoàn tiền từ WHMCS thì bật thêm quyền hoàn tiền'],
        'webhookSecret' => ['FriendlyName' => 'Khoá webhook', 'Type' => 'password', 'Size' => '60', 'Default' => '', 'Description' => 'Khoá dạng whsec_… ở tab Webhook. Địa chỉ nhận tin: https://website-này/modules/gateways/callback/paymentgateway.php'],
    ];
}

/** Nút thanh toán trên hoá đơn. */
function paymentgateway_link($params)
{
    return Gateway::link($params);
}

/** Hoàn tiền từ trang giao dịch của WHMCS. */
function paymentgateway_refund($params)
{
    return Gateway::refund($params);
}
