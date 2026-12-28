<?php
namespace PaymentGateway;

final class Webhook
{
    public const TOLERANCE = 300;

    /**
     * Kiểm tra chữ ký rồi mới đọc nội dung.
     *
     * @param string $header Header X-Signature
     * @param string $body   Nguyên văn nội dung nhận được, ví dụ file_get_contents('php://input')
     * @param string $secret Khoá whsec_… ở tab Webhook
     * @return array{event_id: string, type: string, created_at: string, data: array}
     * @throws SignatureError
     */
    public static function parse(string $header, string $body, string $secret, ?int $now = null): array
    {
        if ($secret === '') { // HMAC với khoá rỗng thì ai cũng ký được
            throw new SignatureError('chưa đặt khoá webhook');
        }
        $timestamp = '';
        $signatures = [];
        foreach (explode(',', $header) as $part) {
            [$name, $value] = explode('=', $part, 2) + [1 => ''];
            if ($name === 't') {
                $timestamp = $value;
            } elseif ($name === 'v1') {
                $signatures[] = $value;
            }
        }
        if (!preg_match('/^\d{1,12}$/D', $timestamp) || abs(($now ?? time()) - (int) $timestamp) > self::TOLERANCE) {
            throw new SignatureError('webhook quá cũ hoặc thiếu thời điểm ký');
        }
        $want = hash_hmac('sha256', $timestamp . '.' . $body, $secret);
        $valid = false;
        foreach ($signatures as $s) { // đang đổi khoá thì có hai phần v1; một phần khớp là đủ
            $valid = hash_equals($want, $s) || $valid;
        }
        if (!$valid) {
            throw new SignatureError('chữ ký webhook không đúng');
        }
        $event = json_decode($body, true);
        if (!is_array($event) || !is_string($event['type'] ?? null) || !is_array($event['data'] ?? null)) {
            throw new SignatureError('webhook không đúng khuôn dạng');
        }
        return $event;
    }
}
