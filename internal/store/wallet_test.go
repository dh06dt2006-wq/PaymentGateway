package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// Nâng cấp từ bản có ví: dữ liệu cũ còn nguyên, và không thẻ nào bị trừ tiếp mà khách không được cộng gì.
func TestWalletRemovalUpgrade(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	db := testdb.New(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO merchants (code, name, wallet_enabled) VALUES ('vi','Có ví',true), ('cau','Cầu nối',false);
		INSERT INTO channels (merchant_id, uid, code, provider, name, currency, min_amount, max_amount) SELECT id, 'c'||id, 'main', 'mock', 'M', 'VND', 1, 100 FROM merchants;
		INSERT INTO cards (merchant_id, channel_id, uid, account_ref, status) SELECT merchant_id, id, 'k'||id, 'u', 'active' FROM channels;
		INSERT INTO autopays (merchant_id, card_id, uid, request_id, account_ref, currency, type, amount, threshold, max_per_day, every, start_at, next_run_at, running, status)
			SELECT k.merchant_id, k.id, m.code||x.n, x.n, 'u', 'VND', x.type, 10, x.threshold, x.threshold, x.every, now(), now(), x.running, x.status FROM cards k JOIN merchants m ON m.id=k.merchant_id,
			(VALUES ('1','threshold',5,'',false,'active'), ('2','schedule',0,'month',true,'active'), ('3','schedule',0,'day',false,'cancelled')) AS x(n,type,threshold,every,running,status);
		INSERT INTO transactions (merchant_id, channel_id, ref, request_id, account_ref, amount, currency, status, paid_amount, expires_at) SELECT merchant_id, id, 'r'||id, 'q', 'u', 70, 'VND', 'paid', 70, now() FROM channels;
		INSERT INTO wallets (merchant_id, account_ref, currency, balance) SELECT id, 'u', 'VND', 70 FROM merchants;
		INSERT INTO ledger_entries (merchant_id, wallet_id, transaction_id, amount, balance_after) SELECT w.merchant_id, w.id, t.id, 70, 70 FROM wallets w JOIN transactions t USING (merchant_id);
		DELETE FROM schema_migrations WHERE name = 'migrations/0021_no_wallet.sql'`)
	again, err := store.Open(ctx, db.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	rows, _ := db.Query(ctx, `SELECT uid||' '||status||' '||paused_reason||' '||running FROM autopays ORDER BY uid`)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := "cau1 cancelled  false|cau2 active  true|cau3 cancelled  false|vi1 cancelled  false|vi2 paused wallet_removed false|vi3 cancelled  false"; strings.Join(got, "|") != want {
		t.Errorf("%q", got)
	}
	var sum, on int64
	if err := db.QueryRow(ctx, `SELECT (SELECT sum(amount) FROM ledger_entries), (SELECT count(*) FROM merchants WHERE wallet_enabled)`).Scan(&sum, &on); err != nil || sum != 140 || on != 0 {
		t.Error(sum, on, err)
	}
}
