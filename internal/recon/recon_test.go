package recon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// provider là cổng giả lập có thể chen việc vào lúc bị hỏi.
type provider struct {
	*mock.Provider
	asked atomic.Pointer[func()]
	about atomic.Pointer[func()] // lúc bị hỏi về hoàn tiền
}

func (p *provider) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	if f := p.asked.Load(); f != nil {
		(*f)()
	}
	return p.Provider.Query(ctx, cfg, q)
}

func (p *provider) Reversals(ctx context.Context, cfg gateway.Config, r gateway.ReversalRequest) (gateway.Reversals, error) {
	if f := p.about.Load(); f != nil {
		(*f)()
	}
	return p.Provider.Reversals(ctx, cfg, r)
}

type bench struct {
	*testing.T
	*Service
	ctx      context.Context
	db       *pgxpool.Pool
	p        *provider
	ch       payment.Channel
	from, to time.Time
}

func newBench(t *testing.T) *bench {
	b := &bench{T: t, ctx: store.System(context.Background()), db: testdb.New(t), p: &provider{Provider: mock.New("http://x")},
		from: time.Now().Add(-time.Hour), to: time.Now().Add(time.Hour)}
	log := slog.New(slog.DiscardHandler)
	pay := payment.New(b.db, gateway.NewRegistry(b.p), secret.LocalBox(secret.NewKeyring("k1")), "http://x", log)
	id, err := pay.CreateMerchant(b.ctx, audit.CLI, "a", "A", "")
	b.must(err)
	b.ch, err = pay.CreateChannel(b.ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "mock", Currency: "VND", MinAmount: 1, MaxAmount: 1e9, Config: map[string]string{"secret": "s"}})
	b.must(err)
	b.Service = New(b.ctx, b.db, pay, log)
	return b
}

func (b *bench) must(err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

func (b *bench) sql(q string, args ...any) {
	b.Helper()
	_, err := b.db.Exec(b.ctx, q, args...)
	b.must(err)
}

func (b *bench) val(q string, args ...any) (v string) {
	b.Helper()
	b.must(b.db.QueryRow(b.ctx, `SELECT coalesce((`+q+`)::text,'')`, args...).Scan(&v))
	return v
}

func (b *bench) refused(err error, want string) {
	b.Helper()
	var e Error
	if !errors.As(err, &e) || !strings.Contains(e.Error(), want) {
		b.Errorf("%v, muốn %q", err, want)
	}
}

// tx ghi một giao dịch status với số tiền amount và trả mã của nó. Cổng giả lập cũng biết đúng như vậy.
func (b *bench) tx(n int, status string, amount int64) string {
	b.Helper()
	ref := fmt.Sprintf("%015d", n)
	b.sql(`INSERT INTO transactions (merchant_id, channel_id, ref, request_id, account_ref, amount, currency, status, paid_amount, paid_currency, paid_at, provider_txn_id, expires_at)
		VALUES ($1,$2,$3,$3,'',$4,'VND',$5, CASE WHEN $5='paid' THEN $4::bigint END, CASE WHEN $5='paid' THEN 'VND' ELSE '' END, CASE WHEN $5='paid' THEN now() END, $6, now()+interval '1 hour')`,
		b.ch.MerchantID, b.ch.ID, ref, amount, status, fmt.Sprintf("P%d", n))
	_, err := b.p.CreatePayment(b.ctx, gateway.NewConfig(map[string]string{"secret": "s"}), gateway.PaymentRequest{Ref: ref, Amount: amount, Currency: "VND", NotifyURL: "http://x", ReturnURL: "http://x"})
	b.must(err)
	b.sql(`INSERT INTO payments (merchant_id, uid, request_id, request_hash, amount, currency, status, expires_at, paid_transaction_id, paid_at)
		SELECT merchant_id, 'pay_'||ref, ref, '', amount, 'VND', status, expires_at, CASE WHEN status='paid' THEN id END, paid_at FROM transactions WHERE ref=$1`, ref)
	b.sql(`UPDATE transactions t SET payment_id=p.id FROM payments p WHERE p.request_id=$1 AND t.ref=$1`, ref)
	if status == "paid" {
		b.p.SetStatus(ref, gateway.StatusPaid, amount)
	}
	return ref
}

// run tạo một lượt đang chạy, chạy nó với ctx rồi chờ xong, trả trạng thái và số dòng lệch.
func (b *bench) run(ctx context.Context, fn func(context.Context, Run, *collector) error) string {
	b.Helper()
	b.sql(`UPDATE recon_runs SET status='failed' WHERE status='running'`)
	var id int64
	b.must(b.db.QueryRow(b.ctx, `INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by) VALUES ($1,$2,'api','manual','running',$3,$4,'x') RETURNING id`,
		b.ch.MerchantID, b.ch.ID, b.from, b.to).Scan(&id))
	b.Service.ctx = ctx
	b.launch(b.ch.MerchantID, id, fn)
	b.Wait()
	b.Service.ctx = b.ctx
	return b.val(`SELECT r.status||' '||r.error||' '||r.matched||' '||coalesce((SELECT string_agg(kind, ',' ORDER BY kind) FROM recon_items i WHERE i.run_id=r.id),'') FROM recon_runs r WHERE id=$1`, id)
}

const csvFile = "ref,provider_ref,amount,status\n" +
	"000000000000001,P1,1000,00\n" + // khớp
	"000000000000001,P1,1000,00\n" + // trùng
	"000000000000002,P2,một nghìn,00\n" + // không đọc được
	",,5,00\n" + // không có mã
	"la,X,700,00\n" + // hệ thống không có
	"la2,X2,700,lỗi\n" + // không thành công, bỏ qua
	"000000000000004,P4,1000,lỗi\n" + // thử lần đầu hỏng
	"000000000000004,P4,1000,00\n" + // rồi được
	"000000000000004,P4,1000,lỗi\n" + // rồi lại hỏng
	",TRUNG,1000,00\n" // mã phía cổng ứng với hai giao dịch: không đoán

func (b *bench) seed() {
	b.Helper()
	for n := 1; n <= 4; n++ {
		b.tx(n, "paid", 1000)
	}
	for n := 5; n <= 6; n++ {
		b.tx(n, "pending", 1000)
	}
	b.sql(`UPDATE transactions SET provider_txn_id='TRUNG' WHERE ref IN ('000000000000005','000000000000006')`)
}

func TestDatabaseFaults(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s, by, m := b.Service, audit.CLI, b.ch.MerchantID
	b.seed()
	b.p.SetStatus("000000000000002", gateway.StatusPaid, 900)
	b.p.EditReversals("000000000000003", func(fs *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
		*fs = append(*fs, gateway.SeenRefund{ID: "re1", Amount: 500, Status: gateway.StatusPaid})
	})

	// Hỏng ở đâu thì lượt cũng phải kết thúc với trạng thái rõ ràng, trừ khi chính lệnh ghi kết quả hỏng.
	lost := 0
	sweep := func(want string, fn func(context.Context, Run, *collector) error) {
		t.Helper()
		got := ""
		testdb.Retry(t, b.ctx, func(ctx context.Context) error {
			got = b.run(ctx, fn)
			if strings.HasPrefix(got, "running") {
				lost++
			}
			return nil
		})
		if got != want {
			t.Errorf("%q, muốn %q", got, want)
		}
	}
	sweep("done  5 amount_mismatch", s.runAPI) // mỗi lượt trước có thể đã ghi xong phần hoàn tiền
	table, mapping, err := ParseCSV([]byte(csvFile))
	b.must(err)
	sweep("done  2 bad_row,bad_row,duplicate,missing_local,missing_local,missing_provider", func(ctx context.Context, r Run, c *collector) error { return s.runFile(ctx, r, c, table, mapping) })
	if lost != 2 {
		t.Error("lượt không ghi được kết quả", lost)
	}

	testdb.Retry(t, b.ctx, func(ctx context.Context) error { _, err := s.Runs(ctx, m, 0, 10); return err })
	var items []Item
	run := b.val(`SELECT max(id) FROM recon_runs WHERE id IN (SELECT run_id FROM recon_items)`)
	var id int64
	fmt.Sscan(run, &id)
	testdb.Retry(t, b.ctx, func(ctx context.Context) (err error) { items, err = s.Items(ctx, m, id, 0, 10); return err })
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { return s.Resolve(ctx, by, m, id, items[0].ID, "đã xem") })
	b.refused(s.Resolve(b.ctx, by, m, id, items[0].ID, "lại"), "đã được xử lý")
	b.refused(s.Resolve(b.ctx, by, m, id, items[0].ID, " "), "Cần ghi chú")

	free := func() { b.sql(`UPDATE recon_runs SET status='failed' WHERE status IN ('running','queued')`) }
	testdb.Retry(t, b.ctx, func(ctx context.Context) error {
		free()
		_, err := s.StartAPI(ctx, by, b.ch, b.from, b.to)
		s.Wait()
		return err
	})
	var draft int64
	testdb.Retry(t, b.ctx, func(ctx context.Context) (err error) {
		draft, err = s.Upload(ctx, by, b.ch, b.from, b.to, "a.csv", []byte(csvFile))
		return err
	})
	testdb.Retry(t, b.ctx, func(ctx context.Context) error {
		defer s.Wait()
		return s.StartFile(ctx, by, m, draft, mapping)
	})
	b.refused(s.StartFile(b.ctx, by, m, draft, mapping), "đã được chạy")
	testdb.Retry(t, b.ctx, func(ctx context.Context) error {
		free()
		b.sql(`INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by) VALUES ($1,$2,'api','manual','queued',$3,$4,'x')`, m, b.ch.ID, b.from, b.to)
		b.sql(`UPDATE transactions SET paid_at=now()-interval '1 day', created_at=now()-interval '1 day'`)
		err := s.Tick(ctx, time.Now(), 0)
		s.Wait()
		return err
	})
}

func TestRefused(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s, by, m := b.Service, audit.CLI, b.ch.MerchantID
	_, err := s.StartAPI(b.ctx, by, b.ch, b.to, b.from)
	b.refused(err, "Ngày kết thúc")
	_, err = s.Upload(b.ctx, by, b.ch, b.from, b.from.AddDate(0, 2, 0), "x", nil)
	b.refused(err, "31 ngày")
	_, err = s.Upload(b.ctx, by, b.ch, b.from, b.to, "x", []byte("một cột\n"))
	b.refused(err, "File không có dữ liệu")
	var pe *payment.Error
	if _, err := s.Run(b.ctx, m, 99); !errors.As(err, &pe) || pe.Code != payment.CodeNotFound {
		t.Error(err)
	}

	// Kênh đang có một lượt chạy dở.
	draft, err := s.Upload(b.ctx, by, b.ch, b.from, b.to, "x", []byte("ref,amount\n1,2\n"))
	b.must(err)
	b.refused(s.StartFile(b.ctx, by, m, draft, Mapping{Ref: -1, ProviderRef: -1, Amount: 1, Status: -1}), "Cần chọn cột mã")
	b.sql(`INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by) VALUES ($1,$2,'api','manual','running',$3,$4,'x')`, m, b.ch.ID, b.from, b.to)
	_, err = s.StartAPI(b.ctx, by, b.ch, b.from, b.to)
	b.refused(err, "đang có một lượt")
	b.refused(s.StartFile(b.ctx, by, m, draft, Mapping{Ref: 0, ProviderRef: -1, Amount: 1, Status: -1}), "đang có một lượt")
	b.must(s.claim(b.ctx, `UPDATE recon_runs SET status='running' WHERE status='draft' RETURNING merchant_id, id`)) // bản khác nhận trước
	if got := b.val(`SELECT status FROM recon_runs WHERE id=$1`, draft); got != "draft" {
		t.Error(got)
	}
}

// Máy chủ tắt, lượt bị coi là treo, cổng trả lời lạ: không lượt nào được ghi là xong khi chưa xong.
func TestInterrupted(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	s := b.Service
	for n := 1; n <= 20; n++ {
		b.tx(n, "paid", 1000)
	}
	stop := func(at *atomic.Pointer[func()]) string {
		ctx, cancel := context.WithCancel(b.ctx)
		f := func() { cancel() }
		at.Store(&f)
		defer at.Store(nil)
		return b.run(ctx, s.runAPI)
	}
	for _, at := range []*atomic.Pointer[func()]{&b.p.asked, &b.p.about} {
		if got := stop(at); !strings.HasPrefix(got, "failed Bị ngắt giữa chừng, hãy chạy lại.") {
			t.Error(got)
		}
	}

	// Nhịp tim: lượt bị bản khác đánh dấu hỏng thì tự dừng và không ghi đè.
	s.beat = time.Millisecond
	f := func() {
		b.sql(`UPDATE recon_runs SET status='failed', error='tưởng là treo' WHERE status='running'`)
		time.Sleep(50 * time.Millisecond)
	}
	b.p.asked.Store(&f)
	if got := b.run(b.ctx, s.runAPI); !strings.HasPrefix(got, "failed tưởng là treo 0") {
		t.Error(got)
	}
	b.p.asked.Store(nil)

	// Tiến trình web không giữ khoá mở: chỉ xếp hàng, worker nhận ở lần Tick sau dù chưa tới giờ chạy hằng ngày.
	sealed := payment.New(b.db, gateway.NewRegistry(b.p), secret.NewBox(nil, nil, "web", true), "http://x", s.log)
	id, err := New(b.ctx, b.db, sealed, s.log).StartAPI(b.ctx, audit.CLI, b.ch, b.from, b.to)
	b.must(err)
	status := func() string { return b.val(`SELECT status FROM recon_runs WHERE id=$1`, id) }
	if got := status(); got != "queued" {
		t.Error(got)
	}
	b.must(s.Tick(b.ctx, time.Now(), -1))
	s.Wait()
	if got := status(); got != "done" {
		t.Error(got)
	}

	// Cổng báo tiền tệ khác, và không trả lời về hoàn tiền.
	b.sql(`DELETE FROM recon_items`)
	b.sql(`UPDATE transactions SET currency='USD' WHERE ref='000000000000001'`)
	b.p.FailReversals("000000000000002", errors.New("thiếu quyền"))
	b.p.FailQuery("000000000000003", errors.New("sập"))
	b.p.EditReversals("000000000000005", func(fs *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
		*fs = append(*fs, gateway.SeenRefund{ID: "re1", Amount: 500, Status: gateway.StatusPaid})
	})
	b.p.FailQuery("000000000000004", gateway.ErrReversed)
	if got := b.run(b.ctx, s.runAPI); got != "done  15 amount_mismatch,reversed,reversed,unchecked,unchecked" {
		t.Error(got)
	}
	if got := b.val(`SELECT note FROM recon_items WHERE kind='amount_mismatch'`); got != "cổng báo tiền tệ VND" {
		t.Error(got)
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	paid := int64(1000)
	in, out := payment.Transaction{Status: "paid", Amount: 1000, PaidAmount: &paid, Currency: "VND"}, payment.Transaction{Status: "expired", Amount: 1000, Currency: "VND"}
	for _, c := range []struct {
		t    payment.Transaction
		r    remote
		want string
	}{
		{in, remote{paid: true, amount: 1000, currency: "VND"}, ""}, {in, remote{paid: true, amount: 1000}, ""},
		{in, remote{paid: true, amount: 999}, KindAmount}, {in, remote{paid: true, amount: 1000, currency: "USD"}, KindAmount},
		{in, remote{}, KindStatus}, {in, remote{missing: true}, KindMissingProvider},
		{out, remote{}, ""}, {out, remote{missing: true}, ""}, {out, remote{paid: true, amount: 1000}, KindStatus},
		{out, remote{paid: true, amount: 999}, KindAmount}, {out, remote{paid: true, amount: 1000, currency: "USD"}, KindAmount},
	} {
		if got := compare(c.t, c.r); got != c.want {
			t.Errorf("%s %+v: %q, muốn %q", c.t.Status, c.r, got, c.want)
		}
	}
	day := time.Date(2026, 12, 25, 0, 0, 0, 0, vnTime)
	if r := (Run{To: day, LocalAmount: 5, ProviderAmount: 3}); r.LastDay().Day() != 24 || r.Diff() != 2 {
		t.Error(r.LastDay(), r.Diff())
	}
}

func TestReadFile(t *testing.T) {
	t.Parallel()
	b := &bench{T: t}
	if _, _, err := ParseCSV([]byte("a,b\n" + strings.Repeat("1,2\n", maxRows+1))); err == nil || !strings.Contains(err.Error(), "chia nhỏ") {
		t.Error(err)
	}
	tb, _, err := ParseCSV([]byte("ref,amount\n , \n1\n"))
	if err != nil || len(tb.Rows) != 1 {
		t.Fatal(tb, err)
	}
	if r := tb.rows(Mapping{Ref: 0, ProviderRef: -1, Amount: 1, Status: -1}, "VND"); r[0].bad == "" { // thiếu cột số tiền
		t.Error(r)
	}
	for want, m := range map[string]Mapping{
		"không có trong file": {Ref: 9}, "Cần chọn cột mã": {Ref: -1, ProviderRef: -1}, "Cần chọn cột số tiền": {Amount: -1}, "Cần nhập ít nhất": {Status: 1},
	} {
		b.refused(m.check(3), want)
	}
}
