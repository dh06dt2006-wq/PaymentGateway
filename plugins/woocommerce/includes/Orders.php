<?php
namespace PaymentGatewayWoo;

use PaymentGatewayWoo\Sdk\Client;
use PaymentGatewayWoo\Sdk\Error;
use PaymentGatewayWoo\Sdk\Money;
use PaymentGatewayWoo\Sdk\SignatureError;
use PaymentGatewayWoo\Sdk\Webhook;

defined('ABSPATH') || exit;

/**
 * Nối đơn hàng với thanh toán ở core. Mọi đường (webhook, khách quay về, lịch hỏi lại, nút của
 * quản trị) đều hỏi lại core rồi đi qua settle(), nơi duy nhất được đánh dấu đơn đã trả.
 */
final class Orders
{
    /** Các lần tạo thanh toán của đơn: [n => nguyên nội dung đã gửi core]. */
    private const ATTEMPTS = '_pgw_attempts';
    /** Mã thanh toán của lần thứ n. Mỗi lần một dòng riêng để hai tiến trình không ghi đè nhau. */
    private const PAYMENT = '_pgw_payment_';
    /** Những điều đã ghi chú vào đơn, để tin lặp không ghi lại. */
    private const NOTED = '_pgw_noted';
    /** Lần hoàn chưa rõ core đã nhận hay chưa: {request_id, amount}. Lần bấm sau phải dùng lại đúng mã này. */
    private const REFUND = '_pgw_refund_open';
    private const REFUNDS = '_pgw_refund_count';
    private const SYNC = 'pgw_sync_order';

    public static function hooks(): void
    {
        add_action('woocommerce_api_' . ID, [self::class, 'webhook']);
        add_action('template_redirect', [self::class, 'returned'], 5);
        add_action('woocommerce_thankyou_' . ID, [self::class, 'thankYou']);
        add_action(self::SYNC, [self::class, 'scheduled']);
        add_filter('woocommerce_cancel_unpaid_order', [self::class, 'mayCancel'], 10, 2);
        add_filter('woocommerce_order_actions', [self::class, 'actions'], 10, 2);
        add_action('woocommerce_order_action_pgw_sync', [self::class, 'manual']);
    }

    // ---- Tạo thanh toán ----

    /** Có hash của khoá đơn: hai website chung một merchant, hay bản sao để thử, không đụng mã của nhau. */
    private static function requestId(\WC_Order $order, int $n): string
    {
        return 'wc-' . $order->get_id() . '-' . substr(hash('sha256', $order->get_order_key()), 0, 12) . '-' . $n;
    }

    /** Trả địa chỉ để khách trả tiền, hoặc null nếu đơn đã trả rồi. */
    public static function checkout(\WC_Order $order): ?string
    {
        $client = Settings::client();
        $amount = Money::toMinor((string) $order->get_total('edit'), $order->get_currency());
        for ($i = 0; $i < 3; $i++) {
            [$n, $body] = self::attempt($order, $amount);
            try {
                // Gửi lại đúng nội dung cũ thì core trả thanh toán cũ kèm trạng thái hiện tại.
                $p = $client->createPayment($body);
            } catch (Error $e) {
                if (!$e->isTemporary() && self::paymentId($order, $n) === '') { // core từ chối, chưa có thanh toán nào
                    self::locked($order->get_id(), function (\WC_Order $o) use ($n): void {
                        $o->update_meta_data(self::PAYMENT . $n, 'refused');
                        $o->save_meta_data();
                    });
                }
                throw $e;
            }
            if (self::paymentId($order, $n) === '') {
                $order->update_meta_data(self::PAYMENT . $n, $p['id']);
                $order->save_meta_data();
                self::schedule($order->get_id());
            }
            if (!empty($p['checkout_url'])) {
                return $p['checkout_url'];
            }
            if ($p['status'] === 'pending') {
                throw new \RuntimeException('core không trả checkout_url');
            }
            $paid = self::settle($order->get_id(), $p);
            if ($paid) {
                return null;
            }
            if ($p['status'] === 'review' || $p['status'] === 'paid') {
                throw new Refused('Chúng tôi đã nhận được tiền của đơn này và đang kiểm tra. Bạn không cần trả lại.');
            }
            self::locked($order->get_id(), function (\WC_Order $o) use ($n): void { // hết hạn hoặc lỗi: lần sau dùng mã mới
                $o->update_meta_data(self::ATTEMPTS . '_closed', (string) $n);
                $o->save_meta_data();
            });
        }
        throw new \RuntimeException('tạo thanh toán ba lần đều hết hạn ngay');
    }

    /** Dùng lại lần gần nhất nếu còn hợp với đơn, không thì ghi lần mới TRƯỚC khi gọi core. */
    private static function attempt(\WC_Order $order, int $amount): array
    {
        return self::locked($order->get_id(), function (\WC_Order $o) use ($amount): array {
            if ($o->get_date_paid()) {
                throw new Refused('Đơn này đã được thanh toán.');
            }
            $all = $o->get_meta(self::ATTEMPTS);
            $all = is_array($all) ? $all : [];
            $n = count($all);
            $last = $all[$n] ?? null;
            if ($last && $last['amount'] === $amount && $last['currency'] === $o->get_currency()
                && (int) $o->get_meta(self::ATTEMPTS . '_closed') < $n && $o->get_meta(self::PAYMENT . $n) !== 'refused') {
                return [$n, $last];
            }
            $n++;
            $body = [
                'request_id' => self::requestId($o, $n),
                'amount' => $amount,
                'currency' => $o->get_currency(),
                'description' => mb_substr('Đơn hàng ' . $o->get_order_number(), 0, 200),
                'return_url' => $o->get_checkout_order_received_url(),
            ];
            if ($o->get_customer_id()) {
                $body['account_ref'] = 'wp-' . $o->get_customer_id();
            }
            $all[$n] = $body;
            $o->update_meta_data(self::ATTEMPTS, $all);
            $o->save_meta_data();
            return [$n, $body];
        });
    }

    private static function paymentId(\WC_Order $order, int $n): string
    {
        $order->read_meta_data(true);
        return (string) $order->get_meta(self::PAYMENT . $n);
    }

    // ---- Ghi nhận kết quả ----

    /**
     * Áp kết quả vừa hỏi từ core vào đơn. $p phải lấy từ API, không lấy từ webhook.
     *
     * @return bool đơn đã trả xong
     */
    private static function settle(int $orderId, array $p): bool
    {
        return self::locked($orderId, function (\WC_Order $order) use ($p, $orderId): bool {
            $id = (string) $p['id'];
            if (!self::owns($order, (string) $p['request_id'])) {
                return false;
            }
            $currency = (string) $p['currency'];
            $money = function (?int $minor) use ($currency): string {
                return Money::toDecimal((int) $minor, $currency) . ' ' . $currency;
            };
            $wasPaid = $order->get_date_paid() !== null;
            if (!empty($p['duplicate_amount'])) {
                self::note($order, "dup-$id-" . $p['duplicate_amount'], sprintf('Khách trả thừa %s cho thanh toán %s. Hoàn lại cho khách trên trang của cổng.', $money($p['duplicate_amount']), $id));
            }
            foreach ($p['disputes'] ?? [] as $d) {
                self::dispute($order, $d);
            }
            if ($p['status'] === 'review') {
                self::hold($order, "review-$id", sprintf('Tiền đã về nhưng không khớp (thanh toán %s). Duyệt ở trang quản trị PaymentGateway, đừng giao hàng vội.', $id));
                return $wasPaid;
            }
            if ($p['status'] !== 'paid') {
                return $wasPaid;
            }
            $late = function () use ($order, $id, $money, $p): void {
                self::note($order, "late-$id", sprintf('Khách trả %s (thanh toán %s) khi đơn không còn chờ thanh toán. Hãy đối chiếu để không thu tiền hai lần.', $money($p['paid_amount']), $id));
            };
            if ($wasPaid) {
                // Người bán tự chuyển đơn sang "đang xử lý" thì WooCommerce cũng ghi ngày đã trả, nhưng không có mã
                // giao dịch. Khi đó khoản này có thể là khoản duy nhất khách trả, đừng bảo người bán hoàn lại.
                if ($order->get_transaction_id() === '') {
                    $late();
                } elseif ($order->get_transaction_id() !== $id) {
                    self::note($order, "second-$id", sprintf('Đơn đã trả rồi nhưng khách trả thêm %s (thanh toán %s). Hoàn lại cho khách trên trang của cổng.', $money($p['paid_amount']), $id));
                }
                return true;
            }
            // Đơn không còn chờ tiền, ví dụ khách đã đổi sang trả khi nhận hàng và shop đang giao.
            $waiting = apply_filters('woocommerce_valid_order_statuses_for_payment_complete', ['on-hold', 'pending', 'failed', 'cancelled'], $order);
            if (!$order->has_status($waiting)) {
                $late();
                return false;
            }
            try {
                $total = Money::toMinor((string) $order->get_total('edit'), $order->get_currency());
            } catch (\InvalidArgumentException $e) {
                $total = -1;
            }
            if (!Client::isPaid($p, (string) $p['request_id'], $total, $order->get_currency())) {
                self::hold($order, "mismatch-$id", sprintf('Khách trả %s nhưng đơn là %s %s (thanh toán %s). Đơn chưa được coi là đã trả; hãy kiểm tra rồi tự quyết định.', $money($p['paid_amount']), $order->get_total('edit'), $order->get_currency(), $id));
                return false;
            }
            $order->add_order_note(sprintf('Đã thu %s qua %s. Thanh toán %s, mã của cổng %s.', $money($p['paid_amount']), $p['channel'] ?? '?', $id, $p['provider_txn_id'] ?? '?'));
            if (!$order->payment_complete($id) || !$order->get_date_paid()) {
                throw new \RuntimeException("đơn $orderId đã thu tiền nhưng WooCommerce không ghi nhận được");
            }
            return true;
        });
    }

    private static function dispute(\WC_Order $order, array $d): void
    {
        $money = Money::toDecimal((int) $d['amount'], (string) $d['currency']) . ' ' . $d['currency'];
        $until = empty($d['respond_by']) ? '' : ' Trả lời trên trang của cổng trước ' . wp_date('H:i d/m/Y', (int) strtotime((string) $d['respond_by'])) . ', quá hạn là thua.';
        $text = [
            'inquiry' => "Ngân hàng của khách đang hỏi về khoản $money.$until Hoàn tiền lúc này thường tránh được khiếu nại.",
            'open' => "KHÁCH KHIẾU NẠI $money với ngân hàng, tiền đang bị giữ.$until Đừng giao thêm hàng và đừng hoàn tiền khi chưa có kết quả.",
            'won' => "Khiếu nại $money đã xong, bạn giữ được tiền.",
            'lost' => "Khiếu nại $money đã xong, tiền đã trả lại cho khách. Bấm hoàn tiền thủ công ở đây để ghi sổ.",
            'closed' => "Khiếu nại $money đã khép lại.",
        ][$d['status']] ?? null;
        if ($text !== null) {
            self::note($order, 'dispute-' . $d['id'] . '-' . $d['status'], $text . ' Mã ' . $d['id'] . '.');
        }
    }

    /** Thanh toán có phải của đơn này không. */
    private static function owns(\WC_Order $order, string $requestId): bool
    {
        $n = (int) substr((string) strrchr($requestId, '-'), 1);
        return $n > 0 && hash_equals(self::requestId($order, $n), $requestId);
    }

    private static function note(\WC_Order $order, string $key, string $text): bool
    {
        $noted = $order->get_meta(self::NOTED);
        $noted = is_array($noted) ? $noted : [];
        if (in_array($key, $noted, true)) {
            return false;
        }
        $noted[] = $key;
        $order->update_meta_data(self::NOTED, $noted);
        $order->save_meta_data();
        $order->add_order_note($text);
        return true;
    }

    private static function hold(\WC_Order $order, string $key, string $text): void
    {
        if (self::note($order, $key, $text) && $order->has_status(['pending', 'failed', 'cancelled'])) {
            $order->update_status('on-hold');
        }
    }

    /**
     * Chạy $f khi không tiến trình nào khác đang xử lý cùng đơn, với đơn đọc mới từ database.
     * Đừng gọi core bên trong: core có thể đang gửi webhook cho chính đơn này.
     */
    private static function locked(int $orderId, callable $f)
    {
        global $wpdb;
        $name = 'pgw_' . substr(md5(DB_NAME . $wpdb->prefix), 0, 12) . '_' . $orderId;
        if ((string) $wpdb->get_var($wpdb->prepare('SELECT GET_LOCK(%s, 8)', $name)) !== '1') {
            throw new \RuntimeException("đơn $orderId đang được xử lý ở nơi khác");
        }
        try {
            clean_post_cache($orderId);
            $cache = 'Automattic\WooCommerce\Caches\OrderCache';
            if (class_exists($cache)) {
                wc_get_container()->get($cache)->remove($orderId);
            }
            $order = wc_get_order($orderId);
            if (!$order instanceof \WC_Order) {
                throw new \RuntimeException("không có đơn $orderId");
            }
            $order->read_meta_data(true);
            $result = $f($order);
        } finally {
            $wpdb->query($wpdb->prepare('SELECT RELEASE_LOCK(%s)', $name));
        }
        return $result;
    }

    // ---- Hoàn tiền ----

    /**
     * Hoàn tiền qua core. Trả về bình thường nghĩa là core đã nhận: đã hoàn xong hoặc đang chờ cổng.
     *
     * WooCommerce xoá lần hoàn khi có lỗi, nên người bán sẽ bấm lại. Mất câu trả lời mà bấm lại bằng mã mới thì khách
     * được hoàn hai lần, vì vậy mã được ghi vào đơn TRƯỚC khi gọi và dùng lại cho tới khi rõ kết quả.
     */
    public static function refund(int $orderId, string $amount, string $reason): void
    {
        [$payment, $currency, $body] = self::locked($orderId, function (\WC_Order $o) use ($amount): array {
            $currency = $o->get_currency();
            $minor = Money::toMinor($amount, $currency);
            if ($minor <= 0) {
                throw new Refused('Số tiền hoàn phải lớn hơn 0.');
            }
            $open = $o->get_meta(self::REFUND);
            if (is_array($open) && $open['amount'] !== $minor) {
                throw new Refused(sprintf('Lần hoàn %s %s trước đó chưa rõ kết quả. Hãy hoàn lại đúng số tiền đó trước; khách không bị hoàn hai lần.', Money::toDecimal($open['amount'], $currency), $currency));
            }
            if (!is_array($open)) {
                $n = (int) $o->get_meta(self::REFUNDS) + 1;
                $open = ['request_id' => str_replace('wc-', 'wcr-', self::requestId($o, $n)), 'amount' => $minor];
                $o->update_meta_data(self::REFUNDS, (string) $n);
                $o->update_meta_data(self::REFUND, $open);
                $o->save_meta_data();
            }
            return [$o->get_transaction_id(), $currency, $open];
        });
        $close = function () use ($orderId, $body): void {
            self::locked($orderId, function (\WC_Order $o) use ($body): void {
                $open = $o->get_meta(self::REFUND);
                if (is_array($open) && $open['request_id'] === $body['request_id']) {
                    $o->delete_meta_data(self::REFUND);
                    $o->save_meta_data();
                }
            });
        };
        try {
            $r = Settings::client(45)->createRefund($payment, $body + ['reason' => mb_substr(trim($reason), 0, 200)]);
        } catch (Error $e) {
            if ($e->isTemporary()) {
                throw new \RuntimeException('Chưa biết đã hoàn được chưa (' . $e->getMessage() . '). Hãy bấm hoàn lại đúng số tiền này; khách không bị hoàn hai lần.');
            }
            $close();
            if ($e->errorCode === 'insufficient_scope') {
                throw new Refused('API key chưa có quyền hoàn tiền. Kết nối lại, hoặc tạo key mới, và bật mục Hoàn tiền cho khách.');
            }
            throw $e;
        }
        $close();
        if ($r['status'] === 'failed') {
            throw new Refused('Cổng không hoàn được: ' . ($r['failure_reason'] ?? 'không rõ lý do') . '.');
        }
        self::locked($orderId, function (\WC_Order $o) use ($r): void {
            self::refunded($o, $r);
        });
    }

    private static function refunded(\WC_Order $order, array $r): void
    {
        $money = Money::toDecimal((int) $r['amount'], (string) $r['currency']) . ' ' . $r['currency'];
        $ours = strpos((string) $r['request_id'], 'wcr-') === 0;
        if ($r['status'] === 'pending') {
            self::note($order, 'refund-wait-' . $r['id'], sprintf('Đã gửi yêu cầu hoàn %s, cổng đang xử lý. Mã hoàn %s.', $money, $r['id']));
        } elseif ($r['status'] === 'succeeded') {
            self::note($order, 'refund-ok-' . $r['id'], sprintf('Cổng đã hoàn %s cho khách. Mã hoàn %s, mã của cổng %s.', $money, $r['id'], $r['provider_refund_id'] ?? '?')
                . ($ours ? '' : (($r['origin'] ?? '') === 'gateway' ? ' Lần hoàn này làm trên trang của cổng' : ' Lần hoàn này làm ở PaymentGateway') . '; bấm hoàn tiền thủ công ở đây để ghi sổ.'));
        } else {
            self::note($order, 'refund-bad-' . $r['id'], sprintf('KHÔNG hoàn được %s: %s. Khách chưa nhận được tiền. Mã hoàn %s. Nếu WooCommerce đã ghi lần hoàn này thì xoá đi rồi hoàn lại.', $money, $r['failure_reason'] ?? 'không rõ lý do', $r['id']));
        }
    }

    // ---- Webhook ----

    public static function webhook(): void
    {
        nocache_headers();
        status_header(self::receive((string) wp_unslash($_SERVER['HTTP_X_SIGNATURE'] ?? ''), (string) file_get_contents('php://input')));
        exit;
    }

    private static function receive(string $signature, string $body): int
    {
        try {
            $event = Webhook::parse($signature, $body, Settings::get('webhook_secret'));
        } catch (SignatureError $e) {
            return 401;
        }
        update_option('pgw_last_webhook', time(), false);
        $refund = strpos($event['type'], 'refund.') === 0;
        if (!$refund && strpos($event['type'], 'payment.') !== 0) {
            return 200;
        }
        try {
            if ($refund) {
                self::refundEvent((string) ($event['data']['payment_id'] ?? ''), (string) ($event['data']['id'] ?? ''));
                return 200;
            }
            $p = Settings::client(8)->getPayment((string) ($event['data']['id'] ?? ''));
            if ($id = self::orderOf((string) $p['request_id'])) {
                self::settle($id, $p);
            }
            return 200;
        } catch (\Exception $e) {
            Settings::log('error', 'webhook: ' . $e->getMessage());
            return 503; // core sẽ gửi lại
        }
    }

    /** Mã đơn, hoặc 0 khi thanh toán không phải của website này: core có thể còn phục vụ link thanh toán và ứng dụng khác. */
    private static function orderOf(string $requestId): int
    {
        return preg_match('/^wc-(\d+)-[0-9a-f]{12}-\d+$/D', $requestId, $m) && wc_get_order((int) $m[1]) ? (int) $m[1] : 0;
    }

    private static function refundEvent(string $paymentId, string $refundId): void
    {
        foreach (Settings::client(8)->listRefunds($paymentId) as $r) { // hỏi lại, không tin nội dung tin
            $id = self::orderOf((string) $r['payment_request_id']);
            if ($r['id'] === $refundId && $id) {
                self::locked($id, function (\WC_Order $o) use ($r): void {
                    if (self::owns($o, (string) $r['payment_request_id'])) {
                        self::refunded($o, $r);
                    }
                });
            }
        }
    }

    // ---- Hỏi lại core khi không chờ được webhook ----

    /** Hỏi core về mọi lần trả của đơn. Trả trạng thái của lần mới nhất. */
    private static function sync(\WC_Order $order, int $timeout = 15): string
    {
        $status = '';
        $all = $order->get_meta(self::ATTEMPTS);
        foreach (array_keys(is_array($all) ? $all : []) as $n) {
            $id = (string) $order->get_meta(self::PAYMENT . $n);
            if ($id === '' || $id === 'refused') {
                continue;
            }
            $p = Settings::client($timeout)->getPayment($id);
            self::settle($order->get_id(), $p);
            $status = (string) $p['status'];
        }
        return $status;
    }

    private static function schedule(int $orderId): void
    {
        foreach ([10 * MINUTE_IN_SECONDS, 45 * MINUTE_IN_SECONDS, DAY_IN_SECONDS] as $after) {
            as_schedule_single_action(time() + $after, self::SYNC, [$orderId], ID);
        }
    }

    public static function scheduled($orderId): void
    {
        $order = wc_get_order($orderId);
        if ($order instanceof \WC_Order && !$order->get_date_paid()) {
            self::sync($order);
        }
    }

    /** WooCommerce tự huỷ đơn chưa trả sau một thời gian. Hỏi core trước, kẻo huỷ đơn khách đang trả hoặc đã trả. */
    public static function mayCancel($cancel, $order)
    {
        if (!$cancel || !$order instanceof \WC_Order || $order->get_payment_method() !== ID) {
            return $cancel;
        }
        try {
            $status = self::sync($order);
        } catch (\Exception $e) {
            Settings::log('warning', 'chưa huỷ đơn ' . $order->get_id() . ' vì không hỏi được core: ' . $e->getMessage());
            return $order->get_date_created() && $order->get_date_created()->getTimestamp() < time() - DAY_IN_SECONDS;
        }
        return in_array($status, ['', 'failed', 'expired'], true);
    }

    /** Khách vừa quay về. Chỉ mã đơn và khoá đơn được dùng; trạng thái trên URL ai cũng sửa được. */
    public static function returned(): void
    {
        if (!function_exists('is_wc_endpoint_url') || !is_wc_endpoint_url('order-received')) {
            return;
        }
        $order = wc_get_order(absint(get_query_var('order-received')));
        $key = isset($_GET['key']) ? wc_clean(wp_unslash($_GET['key'])) : '';
        if (!$order instanceof \WC_Order || $order->get_payment_method() !== ID || !is_string($key) || !hash_equals($order->get_order_key(), $key) || $order->get_date_paid()) {
            return;
        }
        $wait = absint($_GET['pgw_wait'] ?? 0);
        $throttle = 'pgw_sync_' . $order->get_id();
        $status = 'pending';
        if (!get_transient($throttle)) { // tải lại trang liên tục cũng không dội vào core
            set_transient($throttle, 1, 3);
            try {
                $status = self::sync($order, 5);
            } catch (\Exception $e) {
                Settings::log('warning', 'khách quay về, chưa hỏi được core: ' . $e->getMessage());
            }
        }
        nocache_headers();
        if ($status === 'pending' && $wait < 10) { // webhook thường tới trong vài giây
            header('Refresh: 5; url=' . esc_url_raw(add_query_arg('pgw_wait', $wait + 1, $order->get_checkout_order_received_url())));
        }
    }

    public static function thankYou($orderId): void
    {
        $order = wc_get_order($orderId);
        if (!$order instanceof \WC_Order || $order->get_date_paid()) {
            return;
        }
        if ($order->has_status('on-hold')) {
            wc_print_notice('Chúng tôi đã nhận được tiền và đang kiểm tra lại số tiền. Bạn không cần trả lại.', 'notice');
        } elseif ($order->needs_payment()) {
            wc_print_notice('Chưa nhận được xác nhận thanh toán. Nếu bạn vừa trả tiền, hãy đợi một lát, trang sẽ tự cập nhật. Nếu chưa trả, <a href="' . esc_url($order->get_checkout_payment_url()) . '">thanh toán tiếp tại đây</a>.', 'notice');
        }
    }

    // ---- Nút trong trang đơn hàng ----

    public static function actions($actions, $order = null): array
    {
        if ($order instanceof \WC_Order && $order->get_payment_method() === ID) {
            $actions['pgw_sync'] = 'Hỏi lại PaymentGateway xem khách đã trả chưa';
        }
        return $actions;
    }

    public static function manual(\WC_Order $order): void
    {
        $names = ['' => 'chưa có thanh toán nào', 'pending' => 'đang chờ khách trả', 'paid' => 'đã trả', 'failed' => 'không thành công', 'expired' => 'đã hết hạn', 'review' => 'chờ duyệt vì lệch số tiền'];
        try {
            $status = self::sync($order);
            $order->add_order_note('Đã hỏi PaymentGateway: ' . ($names[$status] ?? $status) . '.');
        } catch (\Exception $e) {
            $order->add_order_note('Chưa hỏi được PaymentGateway: ' . $e->getMessage());
        }
    }
}
