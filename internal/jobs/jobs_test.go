package jobs

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// Mỗi vòng lặp nền phải làm đúng việc của mình ngay lượt đầu, không chờ hết một chu kỳ, và dừng khi máy chủ tắt.
func TestLoops(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(store.System(t.Context()))
	defer stop()
	db, log := testdb.New(t), slog.New(slog.DiscardHandler)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sql := func(q string, args ...any) {
		t.Helper()
		_, err := db.Exec(ctx, q, args...)
		must(err)
	}
	box := secret.LocalBox(secret.NewKeyring("k1"))
	svc := payment.New(db, gateway.NewRegistry(mock.New("http://x")), box, "http://x", log)
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "A", "")
	must(err)
	ch, err := svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "mock", Currency: "VND", MinAmount: 1, MaxAmount: 1e6, Config: map[string]string{"secret": "s"}})
	must(err)
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) }))
	defer hook.Close()
	hooks := notify.New(db, box, true, log)
	_, err = hooks.SetURL(ctx, audit.CLI, id, hook.URL)
	must(err)
	must(hooks.Ping(ctx, audit.CLI, id))

	// Một thanh toán quá hạn, một khoản đã trả đang chờ hoàn, một lịch tự nạp tới hạn, một lượt đối soát treo.
	sql(`INSERT INTO payments (merchant_id, uid, request_id, request_hash, amount, currency, status, expires_at) VALUES ($1,'pay_1','r1','',5,'VND','pending',now()-interval '1 day'), ($1,'pay_2','r2','',5,'VND','pending',now())`, id)
	sql(`INSERT INTO transactions (merchant_id, channel_id, payment_id, ref, request_id, account_ref, amount, currency, status, paid_amount, paid_currency, paid_at, expires_at)
		SELECT merchant_id, $1, id, '000000000000001', 'r2', '', 5, 'VND', 'paid', 5, 'VND', now(), now() FROM payments WHERE uid='pay_2'`, ch.ID)
	sql(`UPDATE payments SET status='paid', paid_at=now(), paid_transaction_id=(SELECT id FROM transactions) WHERE uid='pay_2'`)
	sql(`INSERT INTO refunds (merchant_id, payment_id, transaction_id, ref, request_id, amount, currency, status, created_by)
		SELECT merchant_id, payment_id, id, '000000000000002', 'x', 5, 'VND', 'pending', 'x' FROM transactions`)
	sql(`INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by, heartbeat_at) VALUES ($1,$2,'api','manual','running',now()-interval '1 day',now(),'x',now()-interval '1 day')`, id, ch.ID)

	sql(`INSERT INTO cards (merchant_id, channel_id, uid, account_ref, status, customer_id, method_id) VALUES ($1,$2,'card_1','kh','active','C',$3)`, id, ch.ID, mock.CardOK)
	sql(`INSERT INTO autopays (merchant_id, card_id, uid, request_id, account_ref, currency, type, amount, every, start_at, next_run_at) SELECT $1, id, 'ap_1', 'a', 'kh', 'VND', 'schedule', 5, 'day', now(), now() FROM cards`, id)

	rec := recon.New(ctx, db, svc, log)
	var wg sync.WaitGroup
	for _, loop := range []func(){
		func() { Run(ctx, svc, rec, -1, log) }, func() { Deliver(ctx, hooks, log) }, func() { Autopay(ctx, svc, log) }, func() { Refunds(ctx, svc, log) },
	} {
		wg.Go(loop)
	}
	const all = "expired succeeded failed 1 0"
	got := ""
	for end := time.Now().Add(4 * time.Second); got != all && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		must(db.QueryRow(ctx, `SELECT concat_ws(' ', (SELECT status FROM payments WHERE uid='pay_1'), (SELECT status FROM refunds), (SELECT status FROM recon_runs), (SELECT seq FROM autopays), (SELECT count(*) FROM outbox WHERE type='ping' AND delivered_at IS NULL))`).Scan(&got))
	}
	if got != all {
		t.Errorf("%q, muốn %q", got, all)
	}
	stop()
	done := make(chan struct{})
	go func() { wg.Wait(); rec.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("máy chủ tắt mà vòng lặp không dừng")
	}
}
