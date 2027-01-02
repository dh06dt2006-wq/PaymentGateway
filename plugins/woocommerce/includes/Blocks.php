<?php
namespace PaymentGatewayWoo;

use Automattic\WooCommerce\Blocks\Payments\Integrations\AbstractPaymentMethodType;

defined('ABSPATH') || exit;

/** Hiện phương thức ở trang thanh toán dạng khối. */
final class Blocks extends AbstractPaymentMethodType
{
    protected $name = ID;

    private function gateway(): ?Gateway
    {
        return WC()->payment_gateways()->payment_gateways()[ID] ?? null;
    }

    public function initialize(): void
    {
        $this->settings = get_option(Settings::option(), []);
    }

    public function is_active(): bool
    {
        $g = $this->gateway();
        return $g !== null && $g->is_available();
    }

    public function get_payment_method_script_handles(): array
    {
        $file = dirname(FILE) . '/assets/blocks.js';
        wp_register_script('paymentgateway-blocks', plugins_url('assets/blocks.js', FILE), ['wc-blocks-registry', 'wc-settings', 'wp-element', 'wp-html-entities'], (string) filemtime($file), true);
        return ['paymentgateway-blocks'];
    }

    /** Những gì trả ở đây khách đọc được: chỉ tên và mô tả. */
    public function get_payment_method_data(): array
    {
        $g = $this->gateway();
        return ['title' => $g ? $g->get_title() : '', 'description' => $g ? $g->get_description() : '', 'button' => $g ? $g->order_button_text : ''];
    }
}
