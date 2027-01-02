<?php
namespace PaymentGatewayWhmcs;

use PaymentGatewayWhmcs\Sdk\Client;
use PaymentGatewayWhmcs\Sdk\Error;
use PaymentGatewayWhmcs\Sdk\Money;
use PaymentGatewayWhmcs\Sdk\SignatureError;
use PaymentGatewayWhmcs\Sdk\Webhook;
use WHMCS\Database\Capsule;

/**
 * Nối hoá đơn WHMCS với thanh toán ở core. Không có bảng riêng: mọi điều cần nhớ về một thanh toán nằm trong
 * request_id của nó, do chính module đặt qua yêu cầu có chữ ký nên khách không sửa được.
 */
final class Gateway
{
    public const MODULE = 'paymentgateway';
    /** Nút trên một trang hoá đơn để mở sẵn dùng được bao lâu. */
    private const TOKEN_TTL = 86400;
    /** WHMCS tự ghi lần hoàn sau khi hàm refund trả lời; tin báo tới trong khoảng này thì nhường. */
    private const REFUND_GRACE = 20;

    /** @var callable|null Thay cách gửi yêu cầu, chỉ để kiểm thử. */
    public static $send;

    // ---- Nút thanh toán ----

    public static function link(array $params): string
    {
        try {
            self::client($params);
            $minor = Money::toMinor((string) $params['amount'], (string) $params['currency']);
            [$baseAmount, $baseCurrency] = self::base($params);
        } catch (\InvalidArgumentException $e) {
            logTransaction($params['name'] ?? self::MODULE, ['invoiceid' => $params['invoiceid'], 'error' => $e->getMessage()], 'Error');
            return '<p>Cách thanh toán này chưa dùng được cho hoá đơn này. Hãy chọn cách khác hoặc liên hệ hỗ trợ.</p>';
        }
        $token = base64_encode(json_encode([(int) $params['invoiceid'], $minor, $params['currency'], $baseAmount, $baseCurrency, (string) $params['description'], (string) $params['returnurl'], time() + self::TOKEN_TTL], JSON_THROW_ON_ERROR));
        return sprintf(
            '<form method="post" action="%s"><input type="hidden" name="t" value="%s"><button type="submit" class="btn btn-primary">%s</button></form>',
            self::h(rtrim((string) $params['systemurl'], '/') . '/modules/gateways/paymentgateway/start.php'),
            self::h($token . '.' . self::mac($params, $token)),
            self::h((string) $params['langpaynow'])
        );
    }

    /**
     * Số tiền sẽ ghi vào hoá đơn, bằng tiền tệ của khách. Khác số gửi cho cổng khi người bán bật "Convert To For Processing".
     *
     * @return array{string, string}
     */
    private static function base(array $params): array
    {
        $invoice = localAPI('GetInvoice', ['invoiceid' => $params['invoiceid']]);
        $currency = Capsule::table('tblcurrencies')->where('id', Capsule::table('tblclients')->where('id', $invoice['userid'] ?? 0)->value('currency'))->value('code');
        if ((string) $currency === '') {
            throw new \InvalidArgumentException('không đọc được tiền tệ của khách');
        }
        return $currency === $params['currency'] ? [(string) $params['amount'], $currency] : [(string) $invoice['balance'], $currency];
    }

    /**
     * @return array{int, string, string} mã HTTP, nơi chuyển tới, thông báo
     */
    public static function start(array $params, string $signed): array
    {
        [$token, $mac] = explode('.', $signed, 2) + [1 => ''];
        try {
            $client = self::client($params);
        } catch (\InvalidArgumentException $e) {
            return [503, '', 'Cách thanh toán này đang tắt.'];
        }
        if (!hash_equals(self::mac($params, $token), $mac)) {
            return [400, '', 'Liên kết không hợp lệ. Hãy mở lại hoá đơn.'];
        }
        [$invoice, $amount, $currency, $baseAmount, $baseCurrency, $description, $returnUrl, $until] = json_decode(base64_decode($token), true);
        if ($until < time()) {
            return [400, '', 'Trang đã mở quá lâu. Hãy mở lại hoá đơn.'];
        }
        try {
            for ($n = 1; $n <= 50; $n++) { // thanh toán trước đã hỏng hoặc hết hạn thì dùng mã kế tiếp
                try {
                    $p = $client->createPayment([
                        'request_id' => self::requestId($invoice, $baseAmount, $baseCurrency, $amount, $currency, $n),
                        'amount' => $amount,
                        'currency' => $currency,
                        'description' => mb_substr($description, 0, 200),
                        'return_url' => $returnUrl,
                    ]);
                } catch (Error $e) {
                    if ($e->errorCode === 'request_id_conflict') { // mô tả hoá đơn vừa đổi
                        continue;
                    }
                    throw $e;
                }
                if ($p['status'] === 'paid') { // trả rồi mà hoá đơn chưa biết: ghi nhận luôn
                    self::settle($params, $p);
                }
                if (!empty($p['checkout_url'])) {
                    return [303, $p['checkout_url'], ''];
                }
                if ($p['status'] === 'paid' || $p['status'] === 'review') {
                    return [303, $returnUrl, ''];
                }
            }
            $error = 'năm mươi thanh toán đều đã hết hạn';
        } catch (\Exception $e) {
            $error = $e->getMessage();
        }
        self::log($params, ['invoiceid' => $invoice, 'error' => $error], 'Error');
        return [502, '', 'Chưa mở được trang thanh toán. Hãy quay lại hoá đơn và thử lại sau ít phút.'];
    }

    // ---- Nhận tin ----

    /** @return array{int, string} */
    public static function webhook(array $params, string $signature, string $body): array
    {
        try {
            $client = self::client($params);
            $event = Webhook::parse($signature, $body, (string) $params['webhookSecret']);
        } catch (\InvalidArgumentException $e) {
            return [503, 'chưa cài đặt'];
        } catch (SignatureError $e) {
            return [401, $e->getMessage()];
        }
        try {
            switch ($event['type']) {
                case 'payment.paid': // không tin nội dung tin, hỏi lại core
                case 'payment.duplicate':
                case 'payment.disputed':
                    self::settle($params, $client->getPayment((string) ($event['data']['id'] ?? '')));
                    break;
                case 'refund.succeeded':
                    return self::refunded($params, $client, $event['data']);
            }
            return [200, 'ok'];
        } catch (\Exception $e) { // core sẽ gửi lại
            self::log($params, ['event' => $event['event_id'] ?? '', 'error' => $e->getMessage()], 'Error');
            return [502, 'chưa xử lý được'];
        }
    }

    /** Nơi duy nhất ghi tiền vào hoá đơn. $p phải lấy từ API. */
    private static function settle(array $params, array $p): void
    {
        $r = self::read($p);
        if ($r === null) { // website khác dùng chung tài khoản, hoặc website này vừa đổi địa chỉ: đừng im lặng bỏ qua tiền
            if ($p['status'] === 'paid') {
                self::once("tiền về {$p['id']}", 'không khớp hoá đơn nào của website này. Nếu website vừa đổi System URL thì hãy ghi khoản này bằng tay');
            }
            return;
        }
        [$invoice, $baseAmount] = $r;
        self::locked($p['id'], function () use ($params, $p, $invoice, $baseAmount): void {
            foreach ($p['disputes'] ?? [] as $d) {
                self::once("khiếu nại {$d['id']} {$d['status']}", "hoá đơn #$invoice, " . Money::toDecimal($d['amount'], $d['currency']) . " {$d['currency']}. Xem ở trang quản trị PaymentGateway");
            }
            if (!empty($p['duplicate_amount'])) {
                self::once("trả thừa {$p['id']} {$p['duplicate_amount']}", "hoá đơn #$invoice, " . Money::toDecimal($p['duplicate_amount'], $p['currency']) . " {$p['currency']}. Hoàn lại ở trang quản trị PaymentGateway");
            }
            if (!Client::isPaid($p, $p['request_id'], $p['amount'], $p['currency']) || self::recorded($p['id'])) {
                return;
            }
            if ((localAPI('GetInvoice', ['invoiceid' => $invoice])['result'] ?? '') !== 'success') {
                self::once("tiền về {$p['id']}", "hoá đơn #$invoice không còn. Hãy đối chiếu hoặc hoàn lại cho khách");
                return;
            }
            addInvoicePayment($invoice, $p['id'], $baseAmount, 0, self::MODULE);
            if (!self::recorded($p['id'])) {
                throw new \RuntimeException("hoá đơn #$invoice đã thu tiền nhưng WHMCS không ghi nhận được");
            }
            self::log($params, ['invoiceid' => $invoice, 'payment' => $p['id'], 'amount' => $p['amount'], 'currency' => $p['currency'], 'channel' => $p['channel'] ?? '', 'provider_txn_id' => $p['provider_txn_id'] ?? ''], 'Successful');
        });
    }

    // ---- Hoàn tiền ----

    public static function refund(array $params): array
    {
        $id = (string) $params['transid'];
        try {
            $client = self::client($params);
            $p = $client->getPayment($id);
            if (self::read($p) === null || $p['currency'] !== $params['currency']) {
                return ['status' => 'declined', 'rawdata' => 'Khoản này không hoàn được từ WHMCS. Hãy hoàn ở trang quản trị PaymentGateway.'];
            }
            $amount = Money::toMinor((string) $params['amount'], $p['currency']);
            $ours = 0;
            foreach ($client->listRefunds($id) as $f) {
                if (strpos($f['request_id'], self::refundPrefix($id)) !== 0) {
                    continue;
                }
                $ours++;
                if ($f['status'] === 'failed' || self::recorded($f['id'])) {
                    continue;
                }
                // Lần trước chưa rõ kết quả, hoặc đã hoàn mà WHMCS chưa kịp ghi. Bấm lại không được hoàn thêm lần nữa.
                if ($f['status'] === 'succeeded' && $f['amount'] === $amount) {
                    return self::answer($f);
                }
                return ['status' => 'error', 'rawdata' => "Lần hoàn {$f['id']} (" . Money::toDecimal($f['amount'], $f['currency']) . " {$f['currency']}) chưa xong. Đợi nó được ghi vào hoá đơn rồi mới hoàn tiếp."];
            }
            // Mã theo số thứ tự: hai lần bấm cùng lúc chung một mã nên chỉ hoàn một lần.
            return self::answer($client->createRefund($id, ['request_id' => self::refundPrefix($id) . ($ours + 1), 'amount' => $amount, 'reason' => "WHMCS #{$params['invoiceid']}"]));
        } catch (Error $e) {
            return ['status' => $e->isTemporary() ? 'error' : 'declined', 'rawdata' => $e->getMessage() . ($e->isTemporary() ? '. Chưa biết đã hoàn hay chưa; bấm lại là an toàn.' : '')];
        } catch (\InvalidArgumentException $e) {
            return ['status' => 'declined', 'rawdata' => $e->getMessage()];
        }
    }

    private static function answer(array $f): array
    {
        switch ($f['status']) {
            case 'succeeded':
                return ['status' => 'success', 'transid' => $f['id'], 'rawdata' => $f];
            case 'pending':
                return ['status' => 'error', 'rawdata' => 'Cổng đang xử lý. Khi xong, lần hoàn tự hiện ở hoá đơn; đừng hoàn lại lần nữa.'];
        }
        return ['status' => 'declined', 'rawdata' => 'Cổng từ chối: ' . ($f['failure_reason'] ?? '')];
    }

    private static function refundPrefix(string $paymentId): string
    {
        return "whmcs-hoan-$paymentId-";
    }

    /** Ghi lần hoàn mà WHMCS chưa biết: cổng trả lời muộn, hoặc hoàn ở trang quản trị của core hay của cổng. */
    private static function refunded(array $params, Client $client, array $data): array
    {
        $p = $client->getPayment((string) ($data['payment_id'] ?? ''));
        $r = self::read($p);
        $found = array_values(array_filter($client->listRefunds($p['id']), function (array $f) use ($data): bool {
            return $f['id'] === ($data['id'] ?? null) && $f['status'] === 'succeeded';
        }));
        if ($r === null || !$found) {
            return [200, 'bỏ qua'];
        }
        $f = $found[0];
        if (self::recorded($f['id'])) {
            return [200, 'đã ghi'];
        }
        if (strpos($f['request_id'], self::refundPrefix($p['id'])) === 0 && time() - strtotime((string) $f['finished_at']) < self::REFUND_GRACE) {
            return [503, 'đợi WHMCS tự ghi'];
        }
        [$invoice, $baseAmount, $baseCurrency] = $r;
        $out = $baseCurrency === $f['currency'] ? Money::toDecimal($f['amount'], $f['currency']) : number_format((float) $baseAmount * $f['amount'] / $p['amount'], 2, '.', '');
        $answer = localAPI('AddTransaction', ['paymentmethod' => self::MODULE, 'invoiceid' => $invoice, 'transid' => $f['id'], 'amountout' => $out, 'description' => "Hoàn tiền cho {$p['id']}"]);
        if (($answer['result'] ?? '') !== 'success' && !self::recorded($f['id'])) {
            throw new \RuntimeException('WHMCS không ghi được lần hoàn: ' . ($answer['message'] ?? ''));
        }
        self::once("hoàn tiền {$f['id']}", "hoá đơn #$invoice, $out $baseCurrency. Xem lại dịch vụ và trạng thái hoá đơn");
        return [200, 'ok'];
    }

    // ---- Dùng chung ----

    private static function client(array $params): Client
    {
        return new Client((string) ($params['coreUrl'] ?? ''), (string) ($params['apiKey'] ?? ''), self::$send);
    }

    /** Hai WHMCS chung một tài khoản, hay bản sao để thử, không đụng mã của nhau. */
    private static function site(): string
    {
        return substr(hash('sha256', rtrim((string) Capsule::table('tblconfiguration')->where('setting', 'SystemURL')->value('value'), '/')), 0, 8);
    }

    private static function requestId(int $invoice, string $baseAmount, string $baseCurrency, int $amount, string $currency, int $n): string
    {
        return 'whmcs-' . self::site() . "-$invoice-$baseAmount-$baseCurrency-$amount-$currency-$n";
    }

    /**
     * Đọc lại điều đã ghi trong request_id.
     *
     * @return array{int, string, string}|null số hoá đơn, số tiền ghi vào hoá đơn, tiền tệ; null nếu không phải của website này
     */
    private static function read(array $p): ?array
    {
        if (!preg_match('/^whmcs-' . self::site() . '-(\d+)-(\d+(?:\.\d+)?)-([A-Z]{3})-(\d+)-([A-Z]{3})-\d+$/D', (string) ($p['request_id'] ?? ''), $m)) {
            return null;
        }
        if ((int) $m[4] !== $p['amount'] || $m[5] !== $p['currency']) { // core thu khác số module đã đòi
            throw new \RuntimeException("thanh toán {$p['id']} không khớp số tiền của hoá đơn #$m[1]");
        }
        return [(int) $m[1], $m[2], $m[3]];
    }

    private static function mac(array $params, string $data): string
    {
        return hash_hmac('sha256', 'whmcs|' . $data, (string) ($params['apiKey'] ?? ''));
    }

    private static function recorded(string $transid): bool
    {
        return Capsule::table('tblaccounts')->where('transid', $transid)->exists();
    }

    /** Ghi nhật ký hoạt động một lần cho mỗi việc, để tin lặp không ghi lại. */
    private static function once(string $key, string $detail): void
    {
        $text = "PaymentGateway, $key: $detail.";
        if (!Capsule::table('tblactivitylog')->where('description', $text)->exists()) {
            logActivity($text);
        }
    }

    private static function log(array $params, array $data, string $result): void
    {
        logTransaction($params['name'] ?? self::MODULE, $data, $result);
    }

    /** Hai tin tới cùng lúc thì lần lượt. Đừng gọi core bên trong: core có thể đang chờ chính website này. */
    private static function locked(string $paymentId, callable $f): void
    {
        $name = 'pgw_' . substr(hash('sha256', $paymentId), 0, 32);
        $db = Capsule::connection();
        if ((int) $db->select('SELECT GET_LOCK(?, 8) AS ok', [$name])[0]->ok !== 1) {
            throw new \RuntimeException("$paymentId đang được xử lý ở nơi khác");
        }
        try {
            $f();
        } finally {
            $db->select('SELECT RELEASE_LOCK(?) AS ok', [$name]);
        }
    }

    private static function h(string $s): string
    {
        return htmlspecialchars($s, ENT_QUOTES, 'UTF-8');
    }
}
