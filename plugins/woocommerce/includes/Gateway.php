<?php
namespace PaymentGatewayWoo;

use PaymentGatewayWoo\Sdk\Error;
use PaymentGatewayWoo\Sdk\Money;

defined('ABSPATH') || exit;

/** Phương thức thanh toán trong WooCommerce. */
class Gateway extends \WC_Payment_Gateway
{
    public function __construct()
    {
        $this->id = ID;
        $this->method_title = 'PaymentGateway';
        $this->method_description = 'Khách chọn VNPAY, MoMo, ZaloPay, payOS, Stripe… trên trang thanh toán của bạn. Thêm hay đổi cổng làm ở trang quản trị PaymentGateway, không phải ở đây.';
        $this->has_fields = false;
        $this->supports = ['products', 'refunds'];
        $this->init_form_fields();
        $this->init_settings();
        $this->title = $this->get_option('title');
        $this->description = $this->get_option('description');
        $this->order_button_text = 'Tiếp tục thanh toán';
        add_action('woocommerce_update_options_payment_gateways_' . $this->id, [$this, 'process_admin_options']);
    }

    public function init_form_fields(): void
    {
        $this->form_fields = [
            'enabled' => ['title' => 'Bật', 'type' => 'checkbox', 'label' => 'Cho khách trả bằng cách này', 'default' => 'no'],
            'title' => ['title' => 'Tên khách thấy', 'type' => 'text', 'default' => 'Chuyển khoản, ví điện tử hoặc thẻ'],
            'description' => ['title' => 'Mô tả', 'type' => 'textarea', 'default' => 'Bạn sẽ được chuyển sang trang chọn cách trả tiền.'],
            'connection' => ['title' => 'Kết nối', 'type' => 'title', 'description' => 'Lấy ở trang quản trị PaymentGateway của bạn.'],
            'core_url' => ['title' => 'Địa chỉ', 'type' => 'text', 'placeholder' => 'https://pay.example.com', 'default' => ''],
            'api_key' => ['title' => 'API key', 'type' => 'secret', 'hint' => 'pgs_…', 'description' => 'Tab API key. Muốn bấm hoàn tiền ngay trong WooCommerce thì bật quyền hoàn tiền kèm hạn mức mỗi ngày; đừng cho quyền trừ thẻ.'],
            'webhook_secret' => ['title' => 'Khoá webhook', 'type' => 'secret', 'hint' => 'whsec_…', 'description' => 'Tab Webhook, sau khi khai địa chỉ bên dưới.'],
            'webhook' => ['title' => 'Khai ở PaymentGateway', 'type' => 'info'],
        ];
    }

    /** Khoá đã lưu không bao giờ được in ra lại, kể cả trong mã nguồn trang. */
    public function generate_secret_html($key, $data): string
    {
        $name = $this->get_field_key($key);
        $fixed = Settings::fromConstant($key);
        $hint = $fixed ? 'Đặt trong wp-config.php' : (Settings::get($key) !== '' ? 'Đã lưu. Để trống nếu không đổi' : $data['hint']);
        return sprintf(
            '<tr valign="top"><th scope="row" class="titledesc"><label for="%1$s">%2$s</label></th><td class="forminp"><input class="input-text regular-input" type="password" name="%1$s" id="%1$s" value="" placeholder="%3$s" autocomplete="new-password"%4$s><p class="description">%5$s</p></td></tr>',
            esc_attr($name),
            esc_html($data['title']),
            esc_attr($hint),
            $fixed ? ' disabled' : '',
            esc_html($data['description'])
        );
    }

    public function validate_secret_field($key, $value): string
    {
        $value = trim((string) wp_unslash($value));
        return $value === '' ? (string) $this->get_option($key) : $value;
    }

    public function generate_info_html($key, $data): string
    {
        $last = (int) get_option('pgw_last_webhook', 0);
        return sprintf(
            '<tr valign="top"><th scope="row" class="titledesc">%s</th><td class="forminp"><p>Địa chỉ webhook: <code>%s</code></p><p>Tên miền được quay về: <code>%s</code></p><p class="description">%s</p></td></tr>',
            esc_html($data['title']),
            esc_html(Settings::webhookUrl()),
            esc_html(self::origin()),
            $last ? 'Webhook hợp lệ gần nhất: ' . esc_html(wp_date('d/m/Y H:i:s', $last)) : 'Chưa nhận được webhook nào. Bấm <strong>Gửi thử</strong> ở tab Webhook để kiểm tra.'
        );
    }

    private static function origin(): string
    {
        $u = wp_parse_url(wc_get_checkout_url() ?: home_url());
        return ($u['scheme'] ?? 'https') . '://' . ($u['host'] ?? '') . (isset($u['port']) ? ':' . $u['port'] : '');
    }

    public function validate_core_url_field($key, $value): string
    {
        return rtrim(trim((string) wp_unslash($value)), '/');
    }

    /** Lưu xong thì gọi thử ngay, để sai key hay sai địa chỉ lộ ra lúc cài chứ không phải lúc khách trả tiền. */
    public function process_admin_options()
    {
        $saved = parent::process_admin_options();
        if (!Settings::configured()) {
            \WC_Admin_Settings::add_error('Chưa đủ thông tin: cần địa chỉ, API key và khoá webhook.');
            return $saved;
        }
        if (strpos(Settings::get('webhook_secret'), 'whsec_') !== 0) {
            \WC_Admin_Settings::add_error('Khoá webhook phải có dạng whsec_…');
        }
        try {
            $names = [];
            foreach (Settings::client()->listChannels() as $c) {
                if (($c['currency'] ?? '') === get_woocommerce_currency()) {
                    $names[] = $c['name'];
                }
            }
            if ($names) {
                \WC_Admin_Settings::add_message('Kết nối được. Khách sẽ trả qua: ' . implode(', ', $names) . '.');
            } else {
                \WC_Admin_Settings::add_error('Kết nối được, nhưng chưa có kênh nào nhận ' . get_woocommerce_currency() . '. Thêm kênh ở trang quản trị PaymentGateway.');
            }
        } catch (\Exception $e) {
            \WC_Admin_Settings::add_error('Chưa kết nối được: ' . $e->getMessage());
        }
        return $saved;
    }

    public function needs_setup(): bool
    {
        return !Settings::configured();
    }

    public function is_available(): bool
    {
        return parent::is_available() && Settings::configured() && isset(Money::DECIMALS[get_woocommerce_currency()]);
    }

    /** Chỉ đơn đã thu qua PaymentGateway mới hoàn được ở đây. */
    public function can_refund_order($order): bool
    {
        return $order instanceof \WC_Order && $order->get_payment_method() === ID && strpos((string) $order->get_transaction_id(), 'pay_') === 0 && Settings::configured();
    }

    /** @return true|\WP_Error true thì WooCommerce ghi sổ lần hoàn; WP_Error thì không */
    public function process_refund($order_id, $amount = null, $reason = '')
    {
        try {
            Orders::refund((int) $order_id, (string) $amount, (string) $reason);
            return true;
        } catch (\Exception $e) {
            Settings::log('error', "hoàn tiền đơn $order_id: " . $e->getMessage());
            return new \WP_Error('paymentgateway', $e->getMessage());
        }
    }

    public function process_payment($order_id): array
    {
        $order = wc_get_order($order_id);
        try {
            return ['result' => 'success', 'redirect' => Orders::checkout($order) ?? $this->get_return_url($order)];
        } catch (Refused $e) {
            $message = $e->getMessage();
        } catch (\Exception $e) {
            Settings::log('error', "đơn $order_id: " . $e->getMessage());
            $message = $e instanceof Error && !$e->isTemporary()
                ? 'Chưa thanh toán được bằng cách này. Vui lòng chọn cách khác hoặc liên hệ cửa hàng.'
                : 'Chưa kết nối được tới trang thanh toán. Vui lòng thử lại sau ít phút.';
        }
        wc_add_notice($message, 'error');
        return ['result' => 'failure'];
    }
}
