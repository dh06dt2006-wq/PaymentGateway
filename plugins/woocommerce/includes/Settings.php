<?php
namespace PaymentGatewayWoo;

use PaymentGatewayWoo\Sdk\Client;

defined('ABSPATH') || exit;

/** Cấu hình đã lưu, và cách gọi core. */
final class Settings
{
    /** Khai trong wp-config.php thì khoá không nằm trong database hay bản sao lưu của website. */
    private const CONSTANTS = ['api_key' => 'PAYMENTGATEWAY_API_KEY', 'webhook_secret' => 'PAYMENTGATEWAY_WEBHOOK_SECRET'];

    public static function option(): string
    {
        return 'woocommerce_' . ID . '_settings';
    }

    public static function url(): string
    {
        return admin_url('admin.php?page=wc-settings&tab=checkout&section=' . ID);
    }

    public static function webhookUrl(): string
    {
        // Dạng /wc-api/… trả 404 khi bảng rewrite của WordPress cũ; dạng này luôn chạy.
        return add_query_arg('wc-api', ID, home_url('/'));
    }

    public static function get(string $key): string
    {
        if (self::fromConstant($key)) {
            return (string) constant(self::CONSTANTS[$key]);
        }
        $all = get_option(self::option(), []);
        return is_array($all) ? (string) ($all[$key] ?? '') : '';
    }

    public static function fromConstant(string $key): bool
    {
        return isset(self::CONSTANTS[$key]) && defined(self::CONSTANTS[$key]);
    }

    public static function configured(): bool
    {
        return self::get('core_url') !== '' && self::get('api_key') !== '' && self::get('webhook_secret') !== '';
    }

    /** Ghi đè vài giá trị, giữ nguyên phần còn lại. */
    public static function save(array $values): void
    {
        $all = get_option(self::option(), []);
        update_option(self::option(), $values + (is_array($all) ? $all : []));
    }

    public static function allowHttp(): bool
    {
        return defined('PAYMENTGATEWAY_ALLOW_HTTP') && PAYMENTGATEWAY_ALLOW_HTTP === true;
    }

    /** @throws \InvalidArgumentException khi cấu hình chưa đúng */
    public static function client(int $timeout = 15): Client
    {
        return new Client(self::get('core_url'), self::get('api_key'), self::sender($timeout), self::allowHttp());
    }

    /** Gửi bằng HTTP của WordPress, để theo đúng proxy và chứng chỉ của website. */
    public static function sender(int $timeout): callable
    {
        return function (string $method, string $url, array $headers, string $body) use ($timeout): array {
            $res = wp_remote_request($url, [
                'method' => $method,
                'headers' => $headers,
                'body' => $body === '' ? null : $body,
                'timeout' => $timeout,
                'redirection' => 0,
                'sslverify' => true,
                'user-agent' => 'PaymentGateway-WooCommerce',
            ]);
            if (is_wp_error($res)) {
                throw new \RuntimeException($res->get_error_message());
            }
            return [(int) wp_remote_retrieve_response_code($res), wp_remote_retrieve_body($res)];
        };
    }

    public static function log(string $level, string $message): void
    {
        wc_get_logger()->log($level, $message, ['source' => ID]);
    }
}
