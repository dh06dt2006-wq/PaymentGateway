<?php
// Phần nhỏ nhất của WordPress và WooCommerce mà plugin gọi tới, chỉ để unit.php thử từng nhánh. Bài thử trên
// WordPress thật là run.sh.
declare(strict_types=1);

namespace {
    define('ABSPATH', __DIR__);
    define('DB_NAME', 'wp');
    define('MINUTE_IN_SECONDS', 60);
    define('DAY_IN_SECONDS', 86400);

    /** WordPress đã trả lời xong; ở trang thật thì ngay sau đó là exit. */
    final class Halt extends Exception
    {
    }

    /** Mọi thứ plugin để lại, để bài thử xem. */
    final class WP
    {
        public static $hooks = [], $options = [], $transients = [], $logs = [], $notices = [], $messages = [], $errors = [], $jobs = [], $scripts = [];
        public static $home = 'https://shop.example', $admin = 'https://shop.example/wp-admin/', $currency = 'VND', $can = true, $endpoint = '', $query = 0, $lock = '1';
        /** @var WC_Order[] */
        public static $orders = [];
        /** @var callable fn(string $url, array $args) */
        public static $http;
    }

    function add_action($hook, $f, $priority = 10, $args = 1): void
    {
        WP::$hooks[$hook][] = $f;
    }
    function add_filter($hook, $f, $priority = 10, $args = 1): void
    {
        add_action($hook, $f);
    }
    function apply_filters($hook, $value, ...$rest)
    {
        foreach (WP::$hooks[$hook] ?? [] as $f) {
            $value = $f($value, ...$rest);
        }
        return $value;
    }
    function plugin_basename($f): string
    {
        return basename($f);
    }
    function plugins_url($path, $file): string
    {
        return WP::$home . '/wp-content/plugins/' . $path;
    }
    function wp_register_script($name, ...$rest): void
    {
        WP::$scripts[] = $name;
    }
    function esc_html($s): string
    {
        return htmlspecialchars((string) $s, ENT_QUOTES);
    }
    function esc_attr($s): string
    {
        return esc_html($s);
    }
    function esc_url($s): string
    {
        return esc_html($s);
    }
    function esc_url_raw($s): string
    {
        return $s;
    }
    function wp_unslash($s)
    {
        return is_string($s) ? stripslashes($s) : $s;
    }
    function sanitize_text_field($s): string
    {
        return trim(strip_tags($s));
    }
    function wc_clean($s)
    {
        return is_string($s) ? sanitize_text_field($s) : $s;
    }
    function absint($n): int
    {
        return abs((int) $n);
    }
    function untrailingslashit($s): string
    {
        return rtrim($s, '/');
    }
    function home_url($path = ''): string
    {
        return WP::$home . $path;
    }
    function admin_url($path): string
    {
        return WP::$admin . $path;
    }
    function add_query_arg($key, $value, $url): string
    {
        return $url . (strpos($url, '?') === false ? '?' : '&') . $key . '=' . $value;
    }
    function wp_parse_url($url)
    {
        return parse_url($url);
    }
    function get_bloginfo($what): string
    {
        return 'Áo &amp; quần';
    }
    function wp_specialchars_decode($s, $flags): string
    {
        return htmlspecialchars_decode($s, $flags);
    }
    function wp_date($format, $at): string
    {
        return gmdate($format, $at + 7 * 3600);
    }
    function get_option($name, $default = false)
    {
        return WP::$options[$name] ?? $default;
    }
    function update_option($name, $value, $autoload = true): void
    {
        WP::$options[$name] = $value;
    }
    function delete_option($name): void
    {
        unset(WP::$options[$name]);
    }
    function get_transient($name)
    {
        return WP::$transients[$name] ?? false;
    }
    function set_transient($name, $value, $ttl): void
    {
        WP::$transients[$name] = $value;
    }
    function delete_transient($name): void
    {
        unset(WP::$transients[$name]);
    }
    function get_current_user_id(): int
    {
        return 7;
    }
    function current_user_can($what): bool
    {
        return WP::$can;
    }
    function wp_die($message, $title, $args): void
    {
        throw new Halt($message, $args['response']);
    }
    function wp_redirect($url): void
    {
        throw new Halt($url, 302);
    }
    function wp_safe_redirect($url): void
    {
        throw new Halt($url, 302);
    }
    function status_header($code): void
    {
        throw new Halt('', $code);
    }
    function nocache_headers(): void
    {
    }
    function clean_post_cache($id): void
    {
    }
    function get_query_var($name)
    {
        return WP::$query;
    }
    function is_wp_error($v): bool
    {
        return $v instanceof WP_Error;
    }
    function wp_remote_request($url, $args)
    {
        return (WP::$http)($url, $args);
    }
    function wp_remote_retrieve_response_code($r)
    {
        return $r['code'];
    }
    function wp_remote_retrieve_body($r): string
    {
        return $r['body'];
    }

    final class WP_Error
    {
        private $message;

        public function __construct(string $code, string $message)
        {
            $this->message = $message;
        }
        public function get_error_message(): string
        {
            return $this->message;
        }
    }

    // ---- WooCommerce ----

    function wc_get_order($id)
    {
        return WP::$orders[(int) $id] ?? false;
    }
    function wc_get_logger()
    {
        return new class {
            public function log($level, $message, $context): void
            {
                WP::$logs[] = "$level $message";
            }
        };
    }
    function wc_get_container()
    {
        return new class {
            public function get($class)
            {
                return new $class();
            }
        };
    }
    function wc_get_checkout_url(): string
    {
        return WP::$home . ':8443/checkout';
    }
    function get_woocommerce_currency(): string
    {
        return WP::$currency;
    }
    function wc_add_notice($message, $type): void
    {
        WP::$notices[] = $message;
    }
    function wc_print_notice($message, $type): void
    {
        WP::$notices[] = $message;
    }
    function as_schedule_single_action($at, $hook, $args, $group): void
    {
        WP::$jobs[] = [$at - time(), $hook, $args];
    }
    function as_unschedule_all_actions($hook): void
    {
        WP::$jobs = [];
    }

    final class WC_Admin_Settings
    {
        public static function add_message($m): void
        {
            WP::$messages[] = $m;
        }
        public static function add_error($m): void
        {
            WP::$errors[] = $m;
        }
        public static function show_messages(): void
        {
        }
    }

    abstract class WC_Payment_Gateway
    {
        public $id, $method_title, $method_description, $has_fields, $supports, $form_fields, $title, $description, $order_button_text, $settings = [];

        public function init_settings(): void
        {
            $this->settings = get_option('woocommerce_' . $this->id . '_settings', []);
        }
        public function get_option($key)
        {
            return $this->settings[$key] ?? ($this->form_fields[$key]['default'] ?? '');
        }
        public function get_field_key($key): string
        {
            return 'woocommerce_' . $this->id . '_' . $key;
        }
        public function get_title()
        {
            return $this->title;
        }
        public function get_description()
        {
            return $this->description;
        }
        public function get_return_url($order): string
        {
            return $order->get_checkout_order_received_url();
        }
        public function is_available(): bool
        {
            return $this->get_option('enabled') === 'yes';
        }
        public function admin_options(): void
        {
            WP::$messages[] = 'form';
        }
        public function process_admin_options()
        {
            $this->init_settings();
            foreach ($this->form_fields as $key => $f) {
                $validate = [$this, "validate_{$key}_field"];
                $validate = is_callable($validate) ? $validate : [$this, "validate_{$f['type']}_field"];
                if (isset($_POST[$this->get_field_key($key)])) {
                    $v = $_POST[$this->get_field_key($key)];
                    $this->settings[$key] = is_callable($validate) ? $validate($key, $v) : $v;
                }
            }
            update_option('woocommerce_' . $this->id . '_settings', $this->settings);
            return true;
        }
    }

    final class WC_Order
    {
        public $id, $total = '250000', $currency = 'VND', $status = 'pending', $paid, $txn = '', $method = 'paymentgateway', $customer = 3, $notes = [], $meta = [], $created, $completes = true;

        public function __construct(int $id)
        {
            $this->id = $id;
            $this->created = new DateTime();
            WP::$orders[$id] = $this;
        }
        public function get_id(): int
        {
            return $this->id;
        }
        public function get_order_key(): string
        {
            return 'wc_order_' . $this->id;
        }
        public function get_order_number(): string
        {
            return (string) $this->id;
        }
        public function get_total($context): string
        {
            return $this->total;
        }
        public function get_currency(): string
        {
            return $this->currency;
        }
        public function get_customer_id(): int
        {
            return $this->customer;
        }
        public function get_payment_method(): string
        {
            return $this->method;
        }
        public function get_transaction_id(): string
        {
            return $this->txn;
        }
        public function get_date_paid()
        {
            return $this->paid;
        }
        public function get_date_created()
        {
            return $this->created;
        }
        public function get_checkout_order_received_url(): string
        {
            return WP::$home . '/checkout/order-received/' . $this->id . '/?key=' . $this->get_order_key();
        }
        public function get_checkout_payment_url(): string
        {
            return WP::$home . '/checkout/order-pay/' . $this->id . '/';
        }
        public function get_meta($key)
        {
            return $this->meta[$key] ?? '';
        }
        public function update_meta_data($key, $value): void
        {
            $this->meta[$key] = $value;
        }
        public function delete_meta_data($key): void
        {
            unset($this->meta[$key]);
        }
        public function save_meta_data(): void
        {
        }
        public function read_meta_data($force): void
        {
        }
        public function add_order_note($text): void
        {
            $this->notes[] = $text;
        }
        public function has_status($want): bool
        {
            return in_array($this->status, (array) $want, true);
        }
        public function update_status($status): void
        {
            $this->status = $status;
        }
        public function needs_payment(): bool
        {
            return $this->has_status(['pending', 'failed']);
        }
        public function payment_complete($txn): bool
        {
            if ($this->completes) {
                [$this->paid, $this->txn, $this->status] = [new DateTime(), $txn, 'processing'];
            }
            return $this->completes;
        }
    }

    $wpdb = new class {
        public $prefix = 'wp_';

        public function prepare($sql, ...$args): string
        {
            return vsprintf($sql, $args);
        }
        public function get_var($sql)
        {
            return WP::$lock;
        }
        public function query($sql): void
        {
        }
    };
}

namespace Automattic\WooCommerce\Caches {
    final class OrderCache
    {
        public function remove($id): void
        {
        }
    }
}

namespace Automattic\WooCommerce\Utilities {
    final class FeaturesUtil
    {
        public static $declared = [];

        public static function declare_compatibility($feature, $file, $ok): void
        {
            self::$declared[] = $feature;
        }
    }
}

namespace Automattic\WooCommerce\Blocks\Payments\Integrations {
    abstract class AbstractPaymentMethodType
    {
        protected $name, $settings;
    }
}
