<?php
/*
 * WHMCS giả: vừa đủ các hàm mà tài liệu cho người viết module mô tả (developers.whmcs.com), trên SQLite. WHMCS thật
 * cần giấy phép và bị mã hoá nên không chạy được trong CI. Chỗ nào tài liệu không nói rõ thì module không dựa vào.
 */
namespace {
    defined('WHMCS') || define('WHMCS', true);
    class App
    {
        public static function load_function(string $name): void
        {
        }
    }
    function db(): PDO
    {
        static $db;
        if (!$db) {
            $db = new PDO('sqlite:' . getenv('DB_FILE'), null, null, [PDO::ATTR_TIMEOUT => 20, PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION, PDO::ATTR_DEFAULT_FETCH_MODE => PDO::FETCH_ASSOC]);
            $held = [];
            $file = function (string $name): string { return getenv('DB_FILE') . ".$name.lock"; };
            $db->sqliteCreateFunction('GET_LOCK', function (string $name, int $wait) use (&$held, $file) {
                $held[$name] = fopen($file($name), 'c');
                for ($i = 0; $i < $wait * 50; $i++) {
                    if (flock($held[$name], LOCK_EX | LOCK_NB)) {
                        return 1;
                    }
                    usleep(20000);
                }
                return 0;
            });
            $db->sqliteCreateFunction('RELEASE_LOCK', function (string $name) use (&$held) {
                return (int) flock($held[$name], LOCK_UN);
            });
            foreach (['tblconfiguration (setting TEXT, value TEXT)', 'tblcurrencies (id INTEGER PRIMARY KEY, code TEXT)', 'tblclients (id INTEGER PRIMARY KEY, currency INT)',
                'tblinvoices (id INTEGER PRIMARY KEY, userid INT, total REAL, status TEXT, kit TEXT UNIQUE)', 'tblactivitylog (description TEXT)', 'gatewaylog (data TEXT, result TEXT)', 'gateway (setting TEXT PRIMARY KEY, value TEXT)',
                'tblaccounts (invoiceid INT, transid TEXT, amountin REAL DEFAULT 0, amountout REAL DEFAULT 0)'] as $t) {
                $db->exec("CREATE TABLE IF NOT EXISTS $t");
            }
        }
        return $db;
    }
    function run(string $sql, ...$args): array
    {
        $q = db()->prepare($sql);
        $q->execute($args);
        return $q->fetchAll();
    }
    function getGatewayVariables(string $name): array
    {
        return array_column(run('SELECT * FROM gateway'), 'value', 'setting') + ['name' => 'PaymentGateway', 'paymentmethod' => $name, 'type' => 'Invoices'];
    }
    function logTransaction($gateway, $data, $result): void
    {
        run('INSERT INTO gatewaylog VALUES (?,?)', json_encode($data, JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR), $result);
    }
    function logActivity(string $text, int $client = 0): void
    {
        run('INSERT INTO tblactivitylog VALUES (?)', $text);
    }
    function addInvoicePayment($invoice, $transid, $amount, $fee, $module): void
    {
        usleep(30000); // đủ lâu để lộ ra nếu hai tin được xử lý cùng lúc
        if (getenv('BREAK') !== 'addInvoicePayment') {
            run('INSERT INTO tblaccounts (invoiceid, transid, amountin) VALUES (?,?,?)', $invoice, $transid, (float) $amount);
            run("UPDATE tblinvoices SET status='Paid' WHERE id=? AND total <= (SELECT sum(amountin) FROM tblaccounts WHERE invoiceid=tblinvoices.id)", $invoice);
        }
    }
    function localAPI(string $command, array $v): array
    {
        $i = run('SELECT *, total - (SELECT coalesce(sum(amountin), 0) FROM tblaccounts WHERE invoiceid=tblinvoices.id) AS balance FROM tblinvoices WHERE id=?', $v['invoiceid'])[0] ?? null;
        if (!$i) {
            return ['result' => 'error', 'message' => 'Invoice ID Not Found'];
        }
        if ($command === 'GetInvoice') {
            return ['result' => 'success', 'invoiceid' => $i['id'], 'userid' => $i['userid'], 'status' => $i['status'], 'balance' => number_format($i['balance'], 2, '.', '')];
        }
        if ($command !== 'AddTransaction' || getenv('BREAK') === 'AddTransaction') {
            return ['result' => 'error', 'message' => 'Payment Method is required'];
        }
        if (run('SELECT 1 FROM tblaccounts WHERE transid=?', $v['transid'])) {
            return ['result' => 'error', 'message' => 'Transaction ID must be Unique'];
        }
        run('INSERT INTO tblaccounts (invoiceid, transid, amountout) VALUES (?,?,?)', $v['invoiceid'], $v['transid'], (float) $v['amountout']);
        return ['result' => 'success'];
    }
}

namespace WHMCS\Database {
    /** Phần của Laravel Query Builder mà module dùng. */
    final class Capsule
    {
        private $table;
        private $where = [];

        public static function table(string $table): self
        {
            $q = new self();
            $q->table = $table;
            return $q;
        }
        public function where(string $column, $value): self
        {
            $this->where[$column] = $value;
            return $this;
        }
        public function value(string $column)
        {
            $row = \run("SELECT $column FROM {$this->table} WHERE " . implode(' AND ', array_map(function ($c) { return "$c = ?"; }, array_keys($this->where))), ...array_values($this->where))[0] ?? null;
            return $row ? $row[$column] : null;
        }
        public function exists(): bool
        {
            return $this->value('rowid') !== null;
        }
        public static function connection(): self
        {
            return new self();
        }
        public function select(string $sql, array $args): array
        {
            return array_map(function ($r) { return (object) $r; }, \run($sql, ...$args));
        }
    }
}
