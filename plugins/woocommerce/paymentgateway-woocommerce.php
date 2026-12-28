<?php
/**
 * Plugin Name: PaymentGateway cho WooCommerce
 * Description: Nhận thanh toán qua VNPAY, MoMo, ZaloPay, payOS, Stripe… bằng dịch vụ PaymentGateway của bạn. Key cổng không nằm trên website này.
 * Version: 0.0.0-dev
 * Requires at least: 6.5
 * Requires PHP: 7.4
 * Requires Plugins: woocommerce
 * WC requires at least: 9.0
 * Text Domain: paymentgateway-woocommerce
 */

namespace PaymentGatewayWoo;

defined('ABSPATH') || exit;

const FILE = __FILE__;
const ID = 'paymentgateway'; // mã phương thức, tên cấu hình và đường nhận webhook; đổi là mất cấu hình cũ

spl_autoload_register(function (string $class): void {
    if (strpos($class, __NAMESPACE__ . '\\Sdk\\') === 0) {
        require __DIR__ . '/sdk/' . substr($class, strlen(__NAMESPACE__) + 5) . '.php';
    } elseif (strpos($class, __NAMESPACE__ . '\\') === 0) {
        require __DIR__ . '/includes/' . substr($class, strlen(__NAMESPACE__) + 1) . '.php';
    }
});

add_action('before_woocommerce_init', function (): void {
    if (class_exists(\Automattic\WooCommerce\Utilities\FeaturesUtil::class)) {
        \Automattic\WooCommerce\Utilities\FeaturesUtil::declare_compatibility('custom_order_tables', FILE, true);
        \Automattic\WooCommerce\Utilities\FeaturesUtil::declare_compatibility('cart_checkout_blocks', FILE, true);
    }
});

add_action('plugins_loaded', function (): void {
    if (!class_exists('WooCommerce')) {
        return;
    }
    add_filter('woocommerce_payment_gateways', function (array $list): array {
        $list[] = Gateway::class;
        return $list;
    });
    add_action('woocommerce_blocks_payment_method_type_registration', function ($registry): void {
        $registry->register(new Blocks());
    });
    add_filter('plugin_action_links_' . plugin_basename(FILE), function (array $links): array {
        array_unshift($links, '<a href="' . esc_url(Settings::url()) . '">Cài đặt</a>');
        return $links;
    });
    Orders::hooks();
    Connector::hooks();
});
