<?php
// Xoá plugin là xoá luôn khoá. Đơn hàng và ghi chú của đơn được giữ.
defined('WP_UNINSTALL_PLUGIN') || exit;
delete_option('woocommerce_paymentgateway_settings');
delete_option('pgw_last_webhook');
delete_option('pgw_connection');
if (function_exists('as_unschedule_all_actions')) {
    as_unschedule_all_actions('pgw_sync_order');
}
