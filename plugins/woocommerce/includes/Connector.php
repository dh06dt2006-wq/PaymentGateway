<?php
namespace PaymentGatewayWoo;

use PaymentGatewayWoo\Sdk\Connect;
use PaymentGatewayWoo\Sdk\Error;

defined('ABSPATH') || exit;

/** Nút Kết nối: xin key ở PaymentGateway thay vì chép tay. */
final class Connector
{
    /** Kết nối đang dùng: merchant, site, scopes, at. Không có khoá nào ở đây. */
    private const OPTION = 'pgw_connection';

    public static function hooks(): void
    {
        add_action('admin_post_pgw_connected', [self::class, 'returned']);
    }

    /** Kết nối hiện tại, rỗng nếu đang dùng khoá nhập tay. */
    public static function current(): array
    {
        $c = get_option(self::OPTION, []);
        return is_array($c) ? $c : [];
    }

    public static function site(): string
    {
        return untrailingslashit(home_url());
    }

    /** Yêu cầu đang chờ gắn với người đang bấm, để không ai bắt người khác nối nhầm vào tài khoản của mình. */
    private static function pendingKey(): string
    {
        return 'pgw_connect_' . get_current_user_id();
    }

    /** Địa chỉ trang đồng ý ở PaymentGateway. */
    public static function begin(string $core): string
    {
        $return = admin_url('admin-post.php?action=pgw_connected');
        if (self::origin($return) !== self::origin(self::site())) {
            throw new \RuntimeException('Trang quản trị WordPress ở tên miền khác với cửa hàng nên không dùng được nút Kết nối. Hãy nhập khoá bằng tay.');
        }
        $c = Connect::start($core, [
            'site' => self::site(),
            'name' => mb_substr(wp_specialchars_decode(get_bloginfo('name'), ENT_QUOTES), 0, 100),
            'platform' => 'WooCommerce',
            'webhook_url' => Settings::webhookUrl(),
            'return_url' => $return,
            'scope' => 'checkout:create payment:read payment:refund',
        ], Settings::allowHttp());
        set_transient(self::pendingKey(), ['core' => $core, 'state' => $c['state'], 'verifier' => $c['verifier']], 15 * MINUTE_IN_SECONDS);
        return $c['url'];
    }

    /** Người quản trị quay về từ trang đồng ý. */
    public static function returned(): void
    {
        if (!current_user_can('manage_woocommerce')) {
            wp_die('Bạn không có quyền kết nối.', '', ['response' => 403]);
        }
        $get = function (string $k): string {
            return isset($_GET[$k]) && is_string($_GET[$k]) ? sanitize_text_field(wp_unslash($_GET[$k])) : '';
        };
        $p = get_transient(self::pendingKey());
        delete_transient(self::pendingKey());
        try {
            if (!is_array($p) || !hash_equals($p['state'], $get('state'))) {
                throw new \RuntimeException('Phiên kết nối đã hết hạn. Hãy bấm Kết nối lại.');
            }
            if ($get('code') === '') {
                throw new \RuntimeException('Bạn đã huỷ kết nối.');
            }
            $r = Connect::finish($p['core'], $get('code'), $p['verifier'], Settings::sender(20), Settings::allowHttp());
            Settings::save(['core_url' => $p['core'], 'api_key' => $r['api_key'], 'webhook_secret' => $r['webhook_secret']]);
            update_option(self::OPTION, ['merchant' => $r['merchant'], 'site' => self::site(), 'scopes' => $r['scopes'], 'at' => time()], false);
            self::notice('');
        } catch (\Exception $e) {
            Settings::log('error', 'kết nối: ' . $e->getMessage());
            self::notice($e->getMessage());
        }
        wp_safe_redirect(Settings::url());
        exit;
    }

    /** Trả câu cần báo cho người bán. */
    public static function disconnect(): string
    {
        $message = 'Đã ngắt kết nối.';
        try {
            if ((self::current()['site'] ?? '') === self::site()) { // bản sao giữ key của website thật: chỉ xoá ở đây, đừng ngắt website thật
                Settings::client()->disconnect();
            }
        } catch (\Exception $e) {
            if (!$e instanceof Error || $e->status !== 401) { // 401: phía kia đã ngắt trước
                Settings::log('error', 'ngắt kết nối: ' . $e->getMessage());
                $message = 'Đã xoá khoá ở website này, nhưng chưa báo được cho PaymentGateway. Hãy bấm Ngắt kết nối cả ở tab Tích hợp bên đó.';
            }
        }
        Settings::save(['api_key' => '', 'webhook_secret' => '']);
        delete_option(self::OPTION);
        return $message;
    }

    /** @param string $error rỗng là kết nối thành công */
    private static function notice(string $error): void
    {
        set_transient(self::pendingKey() . '_notice', ['error' => $error], MINUTE_IN_SECONDS);
    }

    public static function takeNotice(): ?string
    {
        $n = get_transient(self::pendingKey() . '_notice');
        delete_transient(self::pendingKey() . '_notice');
        return is_array($n) ? $n['error'] : null;
    }

    public static function origin(string $url): string
    {
        $u = wp_parse_url($url);
        return strtolower(($u['scheme'] ?? 'https') . '://' . ($u['host'] ?? '')) . (isset($u['port']) ? ':' . $u['port'] : '');
    }
}
