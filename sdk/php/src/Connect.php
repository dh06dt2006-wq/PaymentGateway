<?php
namespace PaymentGateway;

/**
 * Nút Kết nối: người quản trị website bấm một nút, đồng ý ở trang của PaymentGateway, rồi máy chủ của website
 * nhận key riêng. Key không bao giờ đi qua trình duyệt.
 */
final class Connect
{
    /**
     * @param array $site site, webhook_url, return_url (ba địa chỉ cùng tên miền); có thể thêm name, platform, scope
     * @return array{url: string, state: string, verifier: string} Cất state và verifier ở máy chủ, gắn với phiên của
     *         người đang bấm, rồi chuyển trình duyệt tới url
     */
    public static function start(string $core, array $site, bool $allowHttp = false): array
    {
        $verifier = self::random();
        $state = self::random();
        $query = $site + ['state' => $state, 'challenge' => rtrim(strtr(base64_encode(hash('sha256', $verifier, true)), '+/', '-_'), '=')];
        return ['url' => Client::checkCore($core, $allowHttp) . '/connect?' . http_build_query($query, '', '&', PHP_QUERY_RFC3986), 'state' => $state, 'verifier' => $verifier];
    }

    /**
     * Gọi khi người đó quay về return_url. Phải tự so state trên URL với state đã cất, bằng hash_equals, trước khi gọi hàm này.
     *
     * @return array api_key, webhook_secret, merchant, site, scopes
     * @throws Error mã sai, đã dùng hoặc hết hạn: bắt đầu lại từ start()
     */
    public static function finish(string $core, string $code, string $verifier, ?callable $send = null, bool $allowHttp = false): array
    {
        $body = json_encode(['code' => $code, 'verifier' => $verifier], JSON_THROW_ON_ERROR);
        $headers = ['Accept' => 'application/json', 'Content-Type' => 'application/json'];
        return Client::exchange($send, 'POST', Client::checkCore($core, $allowHttp) . '/connect/token', $headers, $body);
    }

    private static function random(): string
    {
        return bin2hex(random_bytes(32));
    }
}
