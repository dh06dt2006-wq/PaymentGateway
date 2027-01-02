<?php
namespace PaymentGateway;

/**
 * Gọi API của PaymentGateway. Chỉ dùng ở máy chủ: API key không được nằm trong trình duyệt hay ứng dụng.
 */
final class Client
{
    /** @var string */
    private $core;
    /** @var string */
    private $apiKey;
    /** @var string */
    private $keyId;
    /** @var callable|null */
    private $send;

    /**
     * @param string        $core   Địa chỉ core, chỉ gồm https://tên-miền
     * @param string        $apiKey Key dạng pgs_…
     * @param callable|null $send   fn(string $method, string $url, array $headers, string $body): array{int, string},
     *                              ném ngoại lệ khi không nhận được câu trả lời. Phải kiểm tra chứng chỉ và không đi theo redirect.
     * @param bool          $allowHttp Cho phép http, chỉ khi core nằm trong mạng riêng của bạn
     */
    public function __construct(string $core, string $apiKey, ?callable $send = null, bool $allowHttp = false)
    {
        $this->core = self::checkCore($core, $allowHttp);
        if (!preg_match('/^pgs_([A-Za-z0-9]+)_[\x21-\x7e]+$/D', $apiKey, $k)) {
            throw new \InvalidArgumentException('API key phải có dạng pgs_…, tạo ở tab API key');
        }
        $this->apiKey = $apiKey;
        $this->keyId = $k[1];
        $this->send = $send;
    }

    /** @internal */
    public static function checkCore(string $core, bool $allowHttp): string
    {
        $core = rtrim($core, '/');
        if (!preg_match('#^(https?)://(\[[0-9a-fA-F:]+\]|[A-Za-z0-9.-]+)(:\d+)?$#D', $core, $m)) {
            throw new \InvalidArgumentException('địa chỉ core phải có dạng https://tên-miền, không có đường dẫn phía sau');
        }
        // Đi http thì người ngồi giữa sửa được câu trả lời "đã trả tiền".
        if ($m[1] === 'http' && !$allowHttp && !in_array($m[2], ['localhost', '127.0.0.1', '[::1]'], true)) {
            throw new \InvalidArgumentException('địa chỉ core phải dùng https');
        }
        return $core;
    }

    /**
     * Tạo thanh toán. Mất câu trả lời thì tự gửi lại một lần; vì cùng request_id nên không sinh hai thanh toán.
     *
     * @param array $payment request_id, amount (đơn vị nhỏ nhất), currency; xem thêm PaymentRequest trong openapi.json
     */
    public function createPayment(array $payment): array
    {
        return $this->twice('/api/v1/payments', $payment);
    }

    /** Chỉ dùng cho yêu cầu có request_id: gửi lại không làm hai lần. */
    private function twice(string $uri, array $data): array
    {
        try {
            return $this->call('POST', $uri, $data);
        } catch (Error $e) {
            if (!$e->isTemporary() || $e->status === 429) {
                throw $e;
            }
            return $this->call('POST', $uri, $data);
        }
    }

    public function getPayment(string $id): array
    {
        return $this->call('GET', '/api/v1/payments/' . rawurlencode($id));
    }

    /**
     * Hoàn tiền cho khách qua cổng đã thu. API key cần quyền payment:refund.
     *
     * status là pending nghĩa là chưa rõ kết quả: chờ webhook refund.succeeded hoặc refund.failed, đừng tạo lần hoàn khác.
     * Ném Error có isTemporary() thì gửi lại đúng request_id cũ, vì tiền có thể đã được hoàn.
     *
     * @param array $refund request_id, amount (đơn vị nhỏ nhất), reason
     */
    public function createRefund(string $paymentId, array $refund): array
    {
        return $this->twice('/api/v1/payments/' . rawurlencode($paymentId) . '/refunds', $refund);
    }

    /** Các lần hoàn tiền của một thanh toán, cũ nhất trước. */
    public function listRefunds(string $paymentId): array
    {
        return $this->call('GET', '/api/v1/payments/' . rawurlencode($paymentId) . '/refunds')['data'] ?? [];
    }

    /** Các kênh khách trả được. */
    public function listChannels(): array
    {
        return $this->call('GET', '/api/v1/channels')['data'] ?? [];
    }

    /** Số credit khách sẽ nhận cho một số tiền. */
    public function quoteCredit(int $amount, string $currency): array
    {
        return $this->call('POST', '/api/v1/credit_quotes', ['amount' => $amount, 'currency' => $currency]);
    }

    /** Báo đã cộng credit cho khách. */
    public function ackCredit(string $id): array
    {
        return $this->call('POST', '/api/v1/payments/' . rawurlencode($id) . '/credit_ack');
    }

    /** Ngắt website này khỏi PaymentGateway. Key hết hiệu lực ngay; chỉ dùng với key nhận qua nút Kết nối. */
    public function disconnect(): void
    {
        $this->call('DELETE', '/api/v1/connection');
    }

    /** Chỉ giao hàng khi hàm này đúng. $payment phải lấy từ getPayment, đừng lấy từ webhook hay từ URL khách quay về. */
    public static function isPaid(array $payment, string $requestId, int $amount, string $currency): bool
    {
        return ($payment['status'] ?? null) === 'paid'
            && ($payment['request_id'] ?? null) === $requestId
            && ($payment['currency'] ?? null) === $currency
            && ($payment['amount'] ?? null) === $amount
            && ($payment['paid_amount'] ?? null) === $amount;
    }

    /**
     * Gọi một địa chỉ bất kỳ của API.
     *
     * @param string $uri Gồm cả query, ví dụ /api/v1/payments?limit=5
     * @throws Error
     */
    public function call(string $method, string $uri, ?array $data = null): array
    {
        $body = $data === null ? '' : json_encode($data, JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES | JSON_THROW_ON_ERROR);
        $timestamp = (string) time();
        $nonce = bin2hex(random_bytes(16)); // mới cho mỗi lần gửi, kể cả gửi lại
        $headers = [
            'Accept' => 'application/json',
            'X-Key-Id' => $this->keyId,
            'X-Timestamp' => $timestamp,
            'X-Nonce' => $nonce,
            'X-Signature' => self::sign($this->apiKey, $timestamp, $nonce, $method, $uri, $body),
        ];
        if ($body !== '') {
            $headers['Content-Type'] = 'application/json';
        }
        return self::exchange($this->send, $method, $this->core . $uri, $headers, $body);
    }

    /** @internal Gửi rồi đọc câu trả lời JSON. */
    public static function exchange(?callable $send, string $method, string $url, array $headers, string $body): array
    {
        try {
            [$status, $text] = ($send ?? [self::class, 'curl'])($method, $url, $headers, $body);
        } catch (\Exception $e) {
            throw new Error('không gọi được PaymentGateway: ' . $e->getMessage(), 0, '', $e);
        }
        $json = json_decode($text, true);
        if ($status >= 200 && $status < 300 && is_array($json)) {
            return $json;
        }
        throw new Error($json['error']['message'] ?? "PaymentGateway trả mã $status", $status >= 200 && $status < 300 ? 0 : $status, $json['error']['code'] ?? '');
    }

    public static function sign(string $apiKey, string $timestamp, string $nonce, string $method, string $uri, string $body): string
    {
        return hash_hmac('sha256', implode("\n", ['v1', $timestamp, $nonce, $method, $uri, hash('sha256', $body)]), $apiKey);
    }

    private static function curl(string $method, string $url, array $headers, string $body): array
    {
        $lines = [];
        foreach ($headers as $name => $value) {
            $lines[] = "$name: $value";
        }
        $c = curl_init($url);
        curl_setopt_array($c, [
            CURLOPT_CUSTOMREQUEST => $method,
            CURLOPT_HTTPHEADER => $lines,
            CURLOPT_RETURNTRANSFER => true,
            CURLOPT_FOLLOWLOCATION => false,
            CURLOPT_PROTOCOLS => CURLPROTO_HTTP | CURLPROTO_HTTPS,
            CURLOPT_CONNECTTIMEOUT => 5,
            CURLOPT_TIMEOUT => 20,
        ]);
        if ($body !== '') {
            curl_setopt($c, CURLOPT_POSTFIELDS, $body);
        }
        $text = curl_exec($c);
        if ($text === false) {
            throw new \RuntimeException(curl_error($c));
        }
        return [(int) curl_getinfo($c, CURLINFO_RESPONSE_CODE), $text];
    }
}
