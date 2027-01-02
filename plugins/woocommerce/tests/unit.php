<?php
// Kiểm thử từng hàm của plugin trên WordPress giả (fake.php), với câu trả lời của core dựng sẵn. WOO_ROOT là thư mục
// plugin đã đóng gói, vì SDK chỉ có trong gói.
declare(strict_types=1);

require __DIR__ . '/fake.php';
$root = getenv('WOO_ROOT');
require "$root/paymentgateway-woocommerce.php";

use PaymentGatewayWoo\Blocks;
use PaymentGatewayWoo\Connector;
use PaymentGatewayWoo\Gateway;
use PaymentGatewayWoo\Orders;
use PaymentGatewayWoo\Settings;

$count = 0;
function check(bool $ok, string $name, $detail = null): void
{
    global $count;
    $count++;
    if (!$ok) {
        fwrite(STDERR, "HỎNG: $name " . json_encode($detail, JSON_UNESCAPED_UNICODE) . ' ở dòng ' . debug_backtrace()[0]['line'] . "\n");
        define('TEST_FAILED', true);
        exit(1);
    }
}
function has(string $text, string $want, string $name): void
{
    check(strpos($text, $want) !== false, $name, $text);
}
/** Gọi một hàm kết thúc bằng trả lời rồi thoát. */
function halted(callable $f): Halt
{
    try {
        $f();
    } catch (Halt $h) {
        return $h;
    }
    check(false, 'phải trả lời rồi thoát');
}
function last(array $list): string
{
    return (string) end($list);
}

// Core giả: mỗi lần gọi lấy câu trả lời kế tiếp; hết câu trả lời là đứt mạng. Hàm thì nhận nội dung vừa gửi.
$answers = $seen = [];
WP::$http = function (string $url, array $args) use (&$answers, &$seen) {
    check($args['redirection'] === 0 && $args['sslverify'] === true, 'không đi theo chuyển hướng, luôn kiểm tra chứng chỉ');
    $body = json_decode((string) $args['body'], true);
    $seen[] = [$args['method'], (string) parse_url($url, PHP_URL_PATH), $body];
    $a = array_shift($answers);
    if ($a === null) {
        return new WP_Error('http', 'đứt mạng');
    }
    $a = is_callable($a) ? $a($body) : $a;
    return ['code' => $a['http'] ?? 200, 'body' => json_encode($a)];
};
$core = function (...$a) use (&$answers, &$seen): void {
    $answers = $a;
    $seen = [];
};
$no = function (int $http, string $code): array {
    return ['http' => $http, 'error' => ['code' => $code, 'message' => "lỗi $code"]];
};
// Câu trả lời cho lần tạo thanh toán, với đúng nội dung plugin vừa gửi.
$reply = function (string $id, string $status, array $more = []): callable {
    return function (array $b) use ($id, $status, $more): array {
        return $more + ['id' => $id, 'status' => $status, 'request_id' => $b['request_id'], 'amount' => $b['amount'], 'currency' => $b['currency'], 'paid_amount' => $status === 'paid' ? $b['amount'] : null,
            'checkout_url' => $status === 'pending' ? "https://core.example/pay/$id" : null, 'channel' => 'vnpay', 'provider_txn_id' => 'VNP1'];
    };
};

// ---- Nạp plugin ----
has(implode(',', array_keys(WP::$hooks)), 'plugins_loaded', 'gắn vào WordPress');
WP::$hooks['before_woocommerce_init'][0]();
check(\Automattic\WooCommerce\Utilities\FeaturesUtil::$declared === ['custom_order_tables', 'cart_checkout_blocks'], 'khai tương thích');
WP::$hooks['plugins_loaded'][0]();
check(!isset(WP::$hooks['woocommerce_payment_gateways']), 'chưa có WooCommerce thì đứng yên');
if (!class_exists('WooCommerce')) { // trong if thì lớp chỉ có từ dòng này, không phải từ đầu file
    final class WooCommerce
    {
        public static $gateways = [];

        public function payment_gateways()
        {
            return new class {
                public function payment_gateways(): array
                {
                    return WooCommerce::$gateways;
                }
            };
        }
    }
}
function WC(): WooCommerce
{
    return new WooCommerce();
}
WP::$hooks['plugins_loaded'][0]();
check(apply_filters('woocommerce_payment_gateways', ['x']) === ['x', Gateway::class], 'thêm phương thức');
has(last(array_reverse(apply_filters('plugin_action_links_paymentgateway-woocommerce.php', ['a']))), 'section=paymentgateway', 'link cài đặt');
$registry = new class {
    public $blocks;

    public function register($b): void
    {
        $this->blocks = $b;
    }
};
WP::$hooks['woocommerce_blocks_payment_method_type_registration'][0]($registry);
$blocks = $registry->blocks;
check($blocks instanceof Blocks && !$blocks->is_active() && $blocks->get_payment_method_data() === ['title' => '', 'description' => '', 'button' => ''], 'khối khi chưa có phương thức');

// ---- Cài đặt bằng tay ----
$option = Settings::option();
check($option === 'woocommerce_paymentgateway_settings' && Settings::get('api_key') === '' && !Settings::configured(), 'chưa cài đặt');
WP::$options[$option] = 'hỏng';
check(Settings::get('api_key') === '', 'cấu hình hỏng thì coi như trống');
Settings::save(['core_url' => '']);
$g = new Gateway();
check($g->needs_setup() && !$g->is_available() && isset($g->form_fields['api_key']), 'phương thức chưa cài đặt');
$say = function () use (&$g): array {
    WP::$messages = WP::$errors = [];
    $g->process_admin_options();
    return [implode(' | ', WP::$messages), implode(' | ', WP::$errors)];
};
$f = function (string $k): string {
    return 'woocommerce_paymentgateway_' . $k;
};
$_POST = [$f('enabled') => 'yes'];
has($say()[1], 'Chưa kết nối', 'thiếu cấu hình');
$_POST = [$f('enabled') => 'yes', $f('core_url') => ' https://core.example/ ', $f('api_key') => ' pgs_A_b ', $f('webhook_secret') => 'sai'];
$core();
[$ok, $bad] = $say();
has($bad, 'whsec_', 'khoá webhook sai dạng');
has($bad, 'đứt mạng', 'không gọi được core');
$_POST = [$f('api_key') => '', $f('webhook_secret') => 'whsec_x'];
$core(['data' => [['name' => 'VNPAY', 'currency' => 'VND'], ['name' => 'Stripe', 'currency' => 'USD'], ['name' => 'MoMo', 'currency' => 'VND']]]);
[$ok, $bad] = $say();
check($bad === '' && Settings::get('api_key') === 'pgs_A_b' && Settings::get('core_url') === 'https://core.example', 'để trống là giữ khoá cũ', WP::$options);
has($ok, 'VNPAY, MoMo.', 'báo các cổng nhận đúng loại tiền');
$core(['data' => []]);
has($say()[1], 'chưa có kênh nào nhận VND', 'chưa có kênh');
check(!$g->needs_setup() && $g->is_available(), 'dùng được');
WP::$currency = 'XXX';
check(!$g->is_available(), 'tiền tệ core không nhận');
WP::$currency = 'VND';
WooCommerce::$gateways = ['paymentgateway' => $g];
$blocks->initialize();
check($blocks->is_active() && $blocks->get_payment_method_script_handles() === ['paymentgateway-blocks'] && $blocks->get_payment_method_data()['button'] === 'Tiếp tục thanh toán', 'khối thanh toán');

$html = $g->generate_secret_html('api_key', $g->form_fields['api_key']) . $g->generate_secret_html('khac', ['title' => '<b>', 'hint' => 'pgs_…', 'description' => '']);
check(strpos($html, 'pgs_A_b') === false && strpos($html, '<b>') === false, 'không in lại khoá', $html);
has($html, 'Đã lưu. Để trống nếu không đổi', 'báo khoá đã lưu');
$html = $g->generate_info_html('webhook', ['title' => 'Khai']);
has($html, 'https://shop.example/?wc-api=paymentgateway', 'địa chỉ webhook');
has($html, '<code>https://shop.example:8443</code>', 'tên miền quay về');
has($html, 'Chưa nhận được webhook nào', 'chưa có webhook');
WP::$options['pgw_last_webhook'] = time();
has($g->generate_info_html('webhook', ['title' => 'Khai']), 'Webhook hợp lệ gần nhất', 'đã có webhook');

// ---- Nút Kết nối ----
has($g->generate_connect_html('connect', []), 'value="pgw_connect"', 'nút Kết nối');
$_POST = ['save' => 'pgw_connect'];
WP::$admin = 'https://quan-tri.example/wp-admin/';
has($say()[1], 'tên miền khác', 'trang quản trị ở tên miền khác');
WP::$admin = 'https://shop.example/wp-admin/';
$press = function () use (&$g): array {
    parse_str((string) parse_url(halted([$g, 'process_admin_options'])->getMessage(), PHP_URL_QUERY), $q);
    return $q;
};
$q = $press();
check($q['site'] === 'https://shop.example' && $q['name'] === 'Áo & quần' && $q['scope'] === 'checkout:create payment:read payment:refund' && strlen($q['challenge']) === 43, 'yêu cầu kết nối', $q);
$back = function (array $get): ?string {
    $_GET = $get;
    check(halted([Connector::class, 'returned'])->getMessage() === Settings::url(), 'quay về trang cài đặt');
    return Connector::takeNotice();
};
WP::$can = false;
check(halted([Connector::class, 'returned'])->getCode() === 403, 'phải là người quản trị cửa hàng');
WP::$can = true;
has((string) $back(['state' => 'khac', 'code' => 'c']), 'hết hạn', 'state lạ');
has((string) $back(['state' => $q['state'], 'code' => 'c']), 'hết hạn', 'mỗi yêu cầu chỉ dùng một lần');
has((string) $back(['state' => $press()['state'], 'error' => 'access_denied']), 'huỷ kết nối', 'bấm huỷ');
$grant = ['api_key' => 'pgs_B_c', 'webhook_secret' => 'whsec_y', 'merchant' => 'Shop <Hoa>', 'site' => 'https://shop.example', 'scopes' => ['checkout:create', 'payment:read', 'payment:refund']];
$core($no(401, 'unauthorized'));
has((string) $back(['state' => $press()['state'], 'code' => 'c']), 'lỗi unauthorized', 'mã sai');
check(Settings::get('api_key') === 'pgs_A_b', 'hỏng thì giữ khoá cũ');
$core($grant);
check($back(['state' => $press()['state'], 'code' => 'c']) === '' && $seen[0][1] === '/connect/token' && strlen($seen[0][2]['verifier']) === 64, 'kết nối xong', $seen);
check(Settings::get('api_key') === 'pgs_B_c' && Connector::takeNotice() === null, 'dùng khoá mới, báo một lần');
unset(WP::$options['pgw_last_webhook']);
$_POST = [];
$g = new Gateway();
$html = $g->generate_connect_html('connect', []);
check(!isset($g->form_fields['api_key']) && strpos($html, '<Hoa>') === false && strpos($html, 'pgs_') === false, 'đã kết nối thì không hỏi khoá', $html);
has($html, 'Hoàn tiền được ngay', 'có quyền hoàn tiền');
has($html, 'Chưa nhận được tin nào', 'chưa có tin');
WP::$options['pgw_last_webhook'] = time() + 1;
WP::$options['pgw_connection']['scopes'] = [];
WP::$options['pgw_connection']['site'] = 'https://that.example';
$html = $g->generate_connect_html('connect', []);
has($html, 'Chưa có quyền hoàn tiền', 'thiếu quyền hoàn tiền');
has($html, 'Tin gần nhất', 'đã có tin');
has($html, 'được tạo cho https://that.example', 'bản sao của website');

$show = function (string $error) use (&$g): string {
    WP::$messages = WP::$errors = [];
    set_transient('pgw_connect_7_notice', ['error' => $error], 60);
    $g->admin_options();
    return implode(' | ', array_merge(WP::$messages, WP::$errors));
};
has($show('hỏng rồi'), 'hỏng rồi', 'báo lỗi kết nối');
$core(['data' => [['name' => 'MoMo', 'currency' => 'VND']]]);
check(strpos($show(''), 'Đánh dấu Bật') === false, 'đã bật');
$g->settings['enabled'] = 'no';
$core(['data' => [['name' => 'MoMo', 'currency' => 'VND']]]);
has($show(''), 'Đánh dấu Bật', 'nhắc bật');
$g->settings['enabled'] = 'yes';

$_POST = ['save' => 'pgw_disconnect'];
$core();
has($say()[0], 'Đã ngắt kết nối.', 'ngắt ở bản sao');
check($seen === [] && Settings::get('api_key') === '' && Connector::current() === [] && isset($g->form_fields['api_key']), 'bản sao không được ngắt website thật', $seen);
foreach ([[[['ok' => true]], 'Đã ngắt kết nối.'], [[$no(401, 'unauthorized')], 'Đã ngắt kết nối.'], [[], 'chưa báo được']] as [$a, $want]) {
    Settings::save(['api_key' => 'pgs_B_c', 'webhook_secret' => 'whsec_y']);
    WP::$options['pgw_connection'] = ['site' => 'https://shop.example'];
    $core(...$a);
    has($say()[0], $want, 'ngắt kết nối');
    check($seen[0][0] === 'DELETE' && Settings::get('webhook_secret') === '', 'xoá khoá ở website');
}
$_POST = [];
Settings::save(['core_url' => 'https://core.example', 'api_key' => 'pgs_A_b', 'webhook_secret' => 'whsec_x']);

// ---- Khách đặt hàng ----
$id = 100;
$order = function (array $set = []) use (&$id): WC_Order {
    $o = new WC_Order(++$id);
    foreach ($set as $k => $v) {
        $o->$k = $v;
    }
    return $o;
};
$g = new Gateway();
$pay = function (WC_Order $o) use ($g): array {
    WP::$notices = [];
    return $g->process_payment($o->id);
};
$o = $order();
$core($reply('pay_1', 'pending'));
check($pay($o) === ['result' => 'success', 'redirect' => 'https://core.example/pay/pay_1'], 'mở trang thanh toán');
$sent = $seen[0][2];
check($sent['amount'] === 250000 && $sent['account_ref'] === 'wp-3' && preg_match('/^wc-101-[0-9a-f]{12}-1$/', $sent['request_id']) === 1, 'nội dung gửi core', $sent);
check(count(WP::$jobs) === 3 && WP::$jobs[0][2] === [101], 'hẹn hỏi lại', WP::$jobs);
$core($reply('pay_1', 'pending'));
$pay($o);
check($seen[0][2] === $sent, 'bấm lại thì gửi đúng nội dung cũ');
$o->total = '300000';
$core($reply('pay_2', 'pending'));
$pay($o);
check($seen[0][2]['amount'] === 300000 && substr($seen[0][2]['request_id'], -2) === '-2', 'đơn đổi tiền thì là lần mới', $seen);
$core($reply('pay_2', 'expired'), $reply('pay_3', 'pending'));
check($pay($o)['redirect'] === 'https://core.example/pay/pay_3', 'hết hạn thì tạo lần mới');
$core($reply('pay_3', 'paid'));
check($pay($o)['redirect'] === $o->get_checkout_order_received_url() && $o->txn === 'pay_3' && $o->status === 'processing', 'đã trả rồi thì về trang cảm ơn', $o);
has(last($o->notes), 'Đã thu 300000 VND qua vnpay', 'ghi chú đã thu');
$core();
check($pay($o) === ['result' => 'failure'], 'đơn đã trả');
has(WP::$notices[0], 'đã được thanh toán', 'báo đã trả');

$o = $order(['customer' => 0]);
$core($no(400, 'amount_out_of_range'));
check($pay($o)['result'] === 'failure' && !isset($seen[0][2]['account_ref']), 'core từ chối');
has(WP::$notices[0], 'chọn cách khác', 'core từ chối: câu cho khách');
$core($reply('pay_4', 'pending'));
$pay($o);
check(substr($seen[0][2]['request_id'], -2) === '-2', 'bị từ chối thì lần sau dùng mã mới');
$core();
$pay($o);
has(WP::$notices[0], 'thử lại sau ít phút', 'đứt mạng');
$core($reply('pay_4', 'pending', ['checkout_url' => '']));
check($pay($o)['result'] === 'failure', 'thiếu checkout_url');
$core($reply('pay_4', 'review'));
$pay($o);
has(WP::$notices[0], 'đã nhận được tiền', 'đang kiểm tra thì không trả lại');
check($o->status === 'on-hold', 'giữ đơn');
$o = $order();
$core($reply('pay_5', 'failed'), $reply('pay_6', 'failed'), $reply('pay_7', 'failed'));
check($pay($o)['result'] === 'failure', 'ba lần đều hỏng');
WP::$lock = '0';
$core();
$pay($o);
has(last(WP::$logs), 'đang được xử lý ở nơi khác', 'hai tiến trình cùng một đơn');
WP::$lock = '1';

// ---- Webhook ----
$secret = 'whsec_x';
$hook = function (string $type, array $data, string $key = 'whsec_x') {
    $t = time();
    $body = json_encode(['type' => $type, 'data' => $data]);
    $f = (new ReflectionClass(Orders::class))->getMethod('receive');
    PHP_VERSION_ID < 80100 && $f->setAccessible(true);
    return $f->invoke(null, "t=$t,v1=" . hash_hmac('sha256', "$t.$body", $key), $body);
};
$_SERVER['HTTP_X_SIGNATURE'] = 'giả';
check(halted([Orders::class, 'webhook'])->getCode() === 401, 'chữ ký giả');
check($hook('payment.paid', [], 'whsec_khac') === 401 && $hook('ping', []) === 200, 'khoá khác, và tin gửi thử');
/** Đơn có một thanh toán đang chờ, và hàm dựng câu trả lời của core cho thanh toán đó. */
$waiting = function (array $set = []) use ($order, $core, $reply, $pay, &$seen): array {
    static $n = 100;
    $o = $order($set);
    $p = 'pay_' . ++$n;
    $core($reply($p, 'pending'));
    $pay($o);
    $sent = $seen[0][2];
    return [$o, function (string $status, array $more = []) use ($reply, $p, $sent): array {
        return $reply($p, $status, $more)($sent);
    }, $p];
};
[$o, $is, $p] = $waiting();
$core($is('paid', ['duplicate_amount' => 5000]));
check($hook('payment.paid', ['id' => $p]) === 200 && $o->txn === $p && $seen[0][1] === "/api/v1/payments/$p", 'hỏi lại core rồi mới ghi đã trả');
has($o->notes[0], 'Khách trả thừa 5000 VND', 'trả thừa');
$notes = count($o->notes);
$core($is('paid', ['duplicate_amount' => 5000]));
$hook('payment.paid', ['id' => $p]);
check(count($o->notes) === $notes, 'tin lặp không ghi lại', $o->notes);
$core(['id' => 'pay_z'] + $is('paid'));
$hook('payment.paid', ['id' => 'pay_z']);
has(last($o->notes), 'trả thêm 250000 VND', 'đơn bị trả hai lần');
foreach (['inquiry' => 'đang hỏi', 'open' => 'KHIẾU NẠI', 'won' => 'giữ được tiền', 'lost' => 'trả lại cho khách', 'closed' => 'khép lại'] as $status => $want) {
    $core($is('paid', ['disputes' => [['id' => 'dp', 'status' => $status, 'amount' => 250000, 'currency' => 'VND', 'respond_by' => $status === 'open' ? '2027-02-01T00:00:00Z' : null]]]));
    $hook('payment.disputed', ['id' => $p]);
    has(last($o->notes), $want, 'khiếu nại');
}
$core($is('paid', ['disputes' => [['id' => 'dp', 'status' => 'lạ', 'amount' => 1, 'currency' => 'VND']]]));
$notes = count($o->notes);
$hook('payment.disputed', ['id' => $p]);
check(count($o->notes) === $notes, 'trạng thái khiếu nại lạ thì bỏ qua');

$core(['request_id' => 'link-1'] + $is('paid'));
check($hook('payment.paid', ['id' => 'pay_x']) === 200, 'thanh toán của ứng dụng khác');
$core(['request_id' => 'wc-' . $o->id . '-000000000000-1'] + $is('paid'));
check($hook('payment.paid', ['id' => 'pay_x']) === 200, 'đơn cùng số ở website khác');
$core();
check($hook('payment.paid', ['id' => $p]) === 503, 'chưa hỏi lại được thì để core gửi lại');

[$o, $is, $p] = $waiting();
$core($is('pending'));
$hook('payment.pending', ['id' => $p]);
check($o->paid === null, 'chưa trả');
$core($is('paid', ['paid_amount' => 200000]));
$hook('payment.paid', ['id' => $p]);
check($o->paid === null && $o->status === 'on-hold', 'sai số tiền thì giữ đơn');
has(last($o->notes), 'Khách trả 200000 VND nhưng đơn là 250000 VND', 'sai số tiền');
[$o, $is, $p] = $waiting();
$o->total = 'hỏng';
$core($is('paid'));
$hook('payment.paid', ['id' => $p]);
check($o->status === 'on-hold', 'tổng tiền không đọc được thì giữ đơn');
[$o, $is, $p] = $waiting();
$o->status = 'processing'; // đổi sang trả khi nhận hàng
$core($is('paid'));
$hook('payment.paid', ['id' => $p]);
check($o->paid === null, 'đơn không còn chờ tiền');
has(last($o->notes), 'không còn chờ thanh toán', 'trả muộn');
[$o, $is, $p] = $waiting();
$o->paid = new DateTime(); // người bán tự đánh dấu đã trả
$core($is('paid'));
$hook('payment.paid', ['id' => $p]);
has(last($o->notes), 'đối chiếu', 'đơn được đánh dấu bằng tay');
[$o, $is, $p] = $waiting(['completes' => false]);
$core($is('paid'));
check($hook('payment.paid', ['id' => $p]) === 503, 'WooCommerce không ghi được thì để core gửi lại');
$waitingId = $o->id;
$o = WP::$orders[$waitingId];
$lost = function () use ($is, $core, $hook, $p, $waitingId): int { // đơn bị xoá đúng lúc đang xử lý
    $core(function () use ($is, $waitingId): array {
        return $is('paid');
    });
    return $hook('payment.paid', ['id' => $p]);
};
$wpdb = new class {
    public $prefix = 'wp_', $drop = 0;

    public function prepare($sql, ...$args): string
    {
        return vsprintf($sql, $args);
    }
    public function get_var($sql)
    {
        unset(WP::$orders[$this->drop]);
        return WP::$lock;
    }
    public function query($sql): void
    {
    }
};
$wpdb->drop = $waitingId;
check($lost() === 503, 'đơn vừa bị xoá');
$wpdb->drop = 0;

// ---- Hoàn tiền ----
[$o, $is, $p] = $waiting();
$core($is('paid'));
$hook('payment.paid', ['id' => $p]);
check($g->can_refund_order($o) && !$g->can_refund_order(false), 'hoàn được đơn đã thu ở đây');
$refund = function (string $amount, ...$a) use ($g, &$o, $core) {
    $core(...$a);
    $r = $g->process_refund($o->id, $amount, ' đổi ý ');
    return $r === true ? '' : $r->get_error_message();
};
$rf = function (string $id, string $status, array $more = []) use (&$o): callable {
    return function (array $b) use ($id, $status, $more, $o): array {
        return $more + ['id' => $id, 'status' => $status, 'amount' => $b['amount'], 'currency' => 'VND', 'request_id' => $b['request_id'], 'payment_request_id' => 'x'];
    };
};
has($refund('0'), 'lớn hơn 0', 'hoàn số 0');
has($refund('50000'), 'Chưa biết đã hoàn được chưa', 'đứt mạng lúc hoàn');
$first = $seen[0][2];
check(strpos($first['request_id'], 'wcr-') === 0 && $first['reason'] === 'đổi ý', 'yêu cầu hoàn', $first);
has($refund('60000'), 'Lần hoàn 50000 VND trước đó chưa rõ', 'chưa rõ kết quả thì không hoàn số khác');
check($refund('50000', $rf('rf_1', 'succeeded', ['provider_refund_id' => 'VR1'])) === '' && $seen[0][2]['request_id'] === $first['request_id'], 'bấm lại thì dùng đúng mã cũ');
has(last($o->notes), 'Cổng đã hoàn 50000 VND', 'đã hoàn');
check($refund('50000', $rf('rf_2', 'pending')) === '' && $seen[0][2]['request_id'] !== $first['request_id'], 'lần hoàn mới là mã mới');
has(last($o->notes), 'cổng đang xử lý', 'chờ cổng');
has($refund('1', $rf('rf_3', 'failed', ['failure_reason' => 'thẻ đã khoá'])), 'thẻ đã khoá', 'cổng từ chối hoàn');
has($refund('1', $no(403, 'insufficient_scope')), 'chưa có quyền hoàn tiền', 'key thiếu quyền');
has($refund('1', $no(409, 'refund_over_paid')), 'lỗi refund_over_paid', 'hoàn quá số đã trả');
$o->meta['_pgw_refund_open'] = ''; // tiến trình khác đã khép lại
$core(function (array $b) use ($rf, $o): array {
    $o->meta['_pgw_refund_open'] = ['request_id' => 'khac', 'amount' => 1];
    return $rf('rf_4', 'succeeded')($b);
});
check($g->process_refund($o->id, '1') === true && $o->meta['_pgw_refund_open']['request_id'] === 'khac', 'không khép lần hoàn của tiến trình khác');

$request = $is('paid')['request_id'];
$event = function (array $r) use ($core, $hook, $request): int {
    $core(['data' => [$r + ['id' => 'rf_9', 'amount' => 1000, 'currency' => 'VND', 'request_id' => 'x', 'payment_request_id' => $request], ['id' => 'khac', 'payment_request_id' => 'link-1']]]);
    return $hook('refund.' . $r['status'], ['id' => 'rf_9', 'payment_id' => 'p']);
};
check($event(['status' => 'succeeded', 'origin' => 'gateway']) === 200, 'tin hoàn tiền');
has(last($o->notes), 'trên trang của cổng; bấm hoàn tiền thủ công', 'hoàn trên trang của cổng');
$event(['status' => 'succeeded', 'id' => 'rf_9', 'origin' => 'api']);
$event(['status' => 'failed']);
has(last($o->notes), 'KHÔNG hoàn được 1000 VND: không rõ lý do', 'hoàn hỏng');
$notes = count($o->notes);
$event(['status' => 'failed', 'payment_request_id' => 'wc-' . $o->id . '-000000000000-1']);
check(count($o->notes) === $notes, 'hoàn của đơn cùng số ở website khác');

// ---- Hỏi lại, tự huỷ, quay về ----
[$o, $is, $p] = $waiting();
$o->meta['_pgw_attempts'][2] = ['amount' => 1]; // lần chưa kịp có thanh toán
$core($is('paid'));
Orders::scheduled($o->id);
check($o->txn === $p, 'lịch hỏi lại');
$core();
Orders::scheduled($o->id);
Orders::scheduled(99999);
check($seen === [], 'đã trả thì thôi hỏi');

check(Orders::mayCancel(false, $o) === false && Orders::mayCancel(true, null) === true, 'không phải việc của plugin');
[$o, $is, $p] = $waiting();
foreach (['pending' => false, 'expired' => true] as $status => $want) {
    $core($is($status));
    check(Orders::mayCancel(true, $o) === $want, "tự huỷ đơn khi $status");
}
$core();
check(Orders::mayCancel(true, $o) === false, 'không hỏi được core thì chưa huỷ');
$o->created = new DateTime('-2 days');
check(Orders::mayCancel(true, $o) === true, 'quá một ngày thì huỷ');

$home = function (array $get = []) use (&$o): void {
    $_GET = $get + ['key' => $o->get_order_key()];
    WP::$query = $o->id;
    Orders::returned();
};
Orders::returned();
if (!function_exists('is_wc_endpoint_url')) {
    function is_wc_endpoint_url($name): bool
    {
        return WP::$endpoint === $name;
    }
}
$core();
$home();
WP::$endpoint = 'order-received';
$home(['key' => 'sai']);
$home(['key' => ['mảng']]);
check($seen === [], 'khoá đơn sai thì không hỏi core');
$home();
has(last(WP::$logs), 'khách quay về, chưa hỏi được core', 'khách quay về lúc mất mạng');
$core($is('pending'));
$home();
check($seen === [], 'tải lại trang liên tục không dội vào core');
WP::$transients = [];
$core($is('paid'));
$home(['pgw_wait' => '3']);
check($o->txn === $p, 'khách quay về thì hỏi core');

$thank = function (WC_Order $o): string {
    WP::$notices = [];
    Orders::thankYou($o->id);
    return implode('', WP::$notices);
};
check($thank($o) === '', 'đã trả thì không nói thêm');
has($thank($order(['status' => 'on-hold'])), 'đang kiểm tra lại số tiền', 'đang kiểm tra');
has($thank($order()), 'thanh toán tiếp tại đây', 'chưa trả');

// ---- Nút của quản trị ----
check(array_keys(Orders::actions([], $o)) === ['pgw_sync'] && Orders::actions([]) === [], 'nút hỏi lại');
[$o, $is] = $waiting();
$core($is('pending'));
Orders::manual($o);
has(last($o->notes), 'đang chờ khách trả', 'hỏi lại bằng tay');
$core();
Orders::manual($o);
has(last($o->notes), 'Chưa hỏi được PaymentGateway', 'hỏi lại bằng tay lúc mất mạng');

// ---- Khoá trong wp-config.php ----
define('PAYMENTGATEWAY_API_KEY', 'pgs_C_d');
define('PAYMENTGATEWAY_ALLOW_HTTP', true);
check(Settings::get('api_key') === 'pgs_C_d' && Settings::allowHttp(), 'khoá trong wp-config.php');
has($g->generate_connect_html('connect', []), 'wp-config.php', 'không dùng nút Kết nối');
has($g->generate_secret_html('api_key', $g->form_fields['api_key']), ' disabled', 'không sửa được ở trang cài đặt');

// ---- Gỡ plugin ----
WP::$options['pgw_connection'] = ['site' => 'x'];
define('WP_UNINSTALL_PLUGIN', true);
require "$root/uninstall.php";
check(WP::$options === [] && WP::$jobs === [], 'gỡ plugin thì xoá hết khoá', WP::$options);

echo "plugin WooCommerce: $count kiểm tra đạt\n";
