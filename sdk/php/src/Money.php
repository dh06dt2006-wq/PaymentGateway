<?php
namespace PaymentGateway;

/** Đổi số tiền dạng chữ sang đơn vị nhỏ nhất. Không dùng số thực: 19.99 * 100 ra 1998.9999. */
final class Money
{
    /** Tiền tệ core nhận, và số chữ số lẻ. */
    public const DECIMALS = ['VND' => 0, 'USD' => 2];

    /** "12.34" USD thành 1234; "100000" hay "100000.00" VND thành 100000. */
    public static function toMinor(string $amount, string $currency): int
    {
        if (!isset(self::DECIMALS[$currency])) {
            throw new \InvalidArgumentException("chưa hỗ trợ tiền tệ $currency");
        }
        $decimals = self::DECIMALS[$currency];
        if (!preg_match('/^(\d{1,14})(?:\.(\d+))?$/D', $amount, $m)) {
            throw new \InvalidArgumentException("số tiền không hợp lệ: $amount");
        }
        $fraction = rtrim($m[2] ?? '', '0');
        if (strlen($fraction) > $decimals) { // làm tròn hộ là thu sai tiền mà không ai biết
            throw new \InvalidArgumentException("$currency không có phần lẻ như $amount");
        }
        return (int) ($m[1] . str_pad($fraction, $decimals, '0'));
    }

    /** 1234 USD thành "12.34". */
    public static function toDecimal(int $minor, string $currency): string
    {
        $decimals = self::DECIMALS[$currency] ?? 0;
        if ($decimals === 0) {
            return (string) $minor;
        }
        $s = str_pad((string) $minor, $decimals + 1, '0', STR_PAD_LEFT);
        return substr($s, 0, -$decimals) . '.' . substr($s, -$decimals);
    }
}
