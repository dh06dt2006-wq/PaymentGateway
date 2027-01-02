<?php
/*
 * Chỉ dùng khi thử: mở hai đường dẫn /orders cho bộ kiểm thử chung. Nằm trong mu-plugins của
 * website thử, KHÔNG có trong gói plugin. Không có hằng PGW_TEST thì không làm gì.
 */
if (!defined('PGW_TEST') || PGW_TEST !== true) {
    return;
}

add_action('woocommerce_payment_complete', function ($id): void { // mỗi lần giao hàng một dòng, không ghi đè nhau
    add_option('pgw_kit_done_' . $id . '_' . wp_generate_uuid4(), 1, '', false);
});

add_action('wp_loaded', function (): void {
    if (!preg_match('#/kit/orders(?:/([A-Za-z0-9-]+))?$#', strtok($_SERVER['REQUEST_URI'], '?'), $m)) {
        return;
    }
    global $wpdb;
    if (isset($m[1])) {
        $id = strpos($m[1], 'wc-') === 0 ? (int) substr($m[1], 3) : (int) get_option('pgw_kit_order_' . $m[1]);
        $order = wc_get_order($id);
        if (!$order) {
            wp_send_json([], 404);
        }
        $times = (int) $wpdb->get_var($wpdb->prepare("SELECT count(*) FROM $wpdb->options WHERE option_name LIKE %s", $wpdb->esc_like("pgw_kit_done_{$id}_") . '%'));
        $notes = array_map(function ($n) { return $n->content; }, wc_get_order_notes(['order_id' => $id]));
        wp_send_json(['paid' => $order->get_date_paid() !== null, 'times_paid' => $times, 'status' => $order->get_status(), 'notes' => $notes]);
    }
    $o = json_decode(file_get_contents('php://input'), true);
    if (isset($o['set_status'])) { // người bán đổi trạng thái đơn
        $order = wc_get_order((int) $o['id']);
        $order->update_status($o['set_status']);
        wp_send_json(['status' => $order->get_status()]);
    }
    if (isset($o['refund'])) { // người bán bấm hoàn tiền trong trang đơn hàng
        if (!empty($o['lose'])) { // core làm xong nhưng website không nhận được câu trả lời nào
            add_filter('http_response', function () { return new WP_Error('thu', 'mất câu trả lời'); });
        }
        $order = wc_get_order((int) $o['id']);
        $r = wc_create_refund(['order_id' => $order->get_id(), 'amount' => $o['refund'], 'reason' => 'thử', 'refund_payment' => true]);
        $order = wc_get_order($order->get_id());
        wp_send_json(['error' => is_wp_error($r) ? $r->get_error_message() : '', 'refunded' => $order->get_total_refunded(), 'status' => $order->get_status()]);
    }
    if (isset($o['auto_cancel'])) { // như thể đơn đã để quá hạn giữ hàng, rồi WooCommerce chạy việc tự huỷ
        $order = wc_get_order((int) $o['id']);
        $wpdb->update($wpdb->posts, ['post_modified' => '2020-01-01 00:00:00', 'post_modified_gmt' => '2020-01-01 00:00:00'], ['ID' => $order->get_id()]);
        $wpdb->query($wpdb->prepare("UPDATE {$wpdb->prefix}wc_orders SET date_updated_gmt='2020-01-01 00:00:00' WHERE id=%d", $order->get_id()));
        update_option('woocommerce_manage_stock', 'yes');
        update_option('woocommerce_hold_stock_minutes', '60');
        wc_cancel_unpaid_orders();
        wp_send_json([]);
    }
    $order = wc_get_order((int) get_option('pgw_kit_order_' . $o['order_id']));
    if (!$order) {
        $order = wc_create_order();
        $order->set_currency($o['currency']);
        $order->set_payment_method('paymentgateway');
        $order->set_total($o['currency'] === 'USD' ? sprintf('%d.%02d', intdiv($o['amount'], 100), $o['amount'] % 100) : (string) $o['amount']);
        $order->save();
        add_option('pgw_kit_order_' . $o['order_id'], $order->get_id(), '', false);
    }
    $gateway = WC()->payment_gateways()->payment_gateways()['paymentgateway'];
    $r = $gateway->process_payment($order->get_id());
    wp_send_json(['checkout_url' => $r['redirect'] ?? ''], $r['result'] === 'success' ? 200 : 502);
});
