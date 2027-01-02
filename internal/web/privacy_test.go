package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const customer = "khach-NGUYENVANA"

// leaks tìm mã khách ở mọi cột chữ của mọi bảng có dữ liệu của merchant, để bảng thêm sau này cũng bị xét.
func (m *merchant) leaks() (out []string) {
	m.Helper()
	ctx := store.System(context.Background())
	rows, err := m.db.Query(ctx, `SELECT table_name FROM information_schema.tables WHERE table_schema=current_schema() AND table_type='BASE TABLE'`)
	if err != nil {
		m.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var s string
		rows.Scan(&s)
		tables = append(tables, s)
	}
	for _, t := range tables {
		var n int
		if err := m.db.QueryRow(ctx, `SELECT count(*) FROM `+t+` x WHERE x::text LIKE '%NGUYENVANA%'`).Scan(&n); err != nil {
			m.Fatal(t, err)
		}
		if n > 0 {
			out = append(out, t)
		}
	}
	return out
}

func (m *merchant) busyCustomer() (id, ref string) {
	m.Helper()
	id = m.order("o1", 100_000, `,"account_ref":"`+customer+`","description":"cho `+customer+`","return_url":"https://shop.example/?u=`+customer+`"`)["id"].(string)
	ref = m.attempt(id, "main")
	m.pay(ref, gateway.StatusPaid, 100_000)
	m.refund(id, "r1", 40_000, `,"reason":"`+customer+` trả hàng"`)
	m.order("bo-do", 5000, `,"account_ref":"`+customer+`"`)
	m.exec(`UPDATE payments SET expires_at=now() - interval '5 minutes' WHERE request_id='bo-do'`)
	m.svc.ExpirePayments(store.System(context.Background()))
	card := m.saveCard(customer, mock.CardOK)
	m.autopay("a1", customer, card, `"type":"schedule","every":"month","amount":5000`)
	m.exec(`UPDATE webhook_events SET payload=payload || '` + customer + `'`)
	m.exec(`INSERT INTO wallets (merchant_id, account_ref, currency) VALUES ($1,'`+customer+`','VND'), ($1,'`+customer+`','USD')`, m.id)
	m.exec(`INSERT INTO wallet_debits (merchant_id, api_key_id, request_id, account_ref, currency, amount, description) SELECT merchant_id, id, 'w', '` + customer + `', 'VND', 1, '` + customer + `' FROM api_keys LIMIT 1`)
	m.exec(`INSERT INTO transactions (merchant_id, channel_id, ref, request_id, account_ref, amount, currency, status, expires_at) VALUES ($1,$2,'cu','cu','`+customer+`',1,'VND','failed',now())`, m.id, m.channel.ID)
	return id, ref
}

func TestEraseCustomer(t *testing.T) {
	m := bridge(t)
	ctx := store.System(t.Context())
	id, ref := m.busyCustomer()
	other := m.order("khac", 7000, `,"account_ref":"nguoi-khac"`)["id"].(string)

	// Trước khi xoá: khách được nhận mọi thứ đang giữ về họ.
	d, err := m.svc.ExportCustomer(ctx, audit.CLI, m.id, customer)
	if err != nil || len(d.Payments) != 2 || len(d.Cards) != 1 || len(d.Autopays) != 1 {
		t.Fatal(d, err)
	}
	b, _ := json.Marshal(d)
	for _, want := range []string{ref, `"reason":"` + customer, `"last4":"4242"`, `"every":"month"`} {
		if !strings.Contains(string(b), want) {
			t.Error("thiếu", want, string(b))
		}
	}

	erase := func(who string) error { _, err := m.svc.EraseCustomer(ctx, audit.CLI, m.id, who); return err }
	if err := erase("khong-co"); !payment.IsCode(err, payment.CodeNotFound) {
		t.Error(err)
	}
	if err := erase(" "); !payment.IsCode(err, payment.CodeInvalid) {
		t.Error(err)
	}
	if err := erase(customer); err == nil || !strings.Contains(err.Error(), id) {
		t.Error("webhook chưa gửi mà đã xoá", err)
	}
	m.exec(`UPDATE outbox SET delivered_at=now()`)
	m.exec(`UPDATE refunds SET status='pending', finished_at=NULL`)
	if err := erase(customer); err == nil {
		t.Error("còn lần hoàn chưa xong mà đã xoá")
	}
	m.exec(`UPDATE refunds SET status='succeeded', finished_at=now()`)
	if err := erase(customer); err != nil {
		t.Fatal(err)
	}
	if l := m.leaks(); l != nil {
		t.Error("còn sót dữ liệu của khách ở", l)
	}
	p := m.payment(id)
	if p["status"] != "paid" || p["paid_amount"] != 100_000.0 || p["refunded_amount"] != 40_000.0 || p["request_id"] != "o1" {
		t.Error("mất số liệu kế toán", p)
	}
	if p := m.payment(other); p["account_ref"] != "nguoi-khac" {
		t.Error("xoá nhầm khách khác", p)
	}
	if len(m.mock.Removed) != 1 {
		t.Error("chưa gỡ thẻ ở phía cổng", m.mock.Removed)
	}
	if code, _ := m.pay(ref, gateway.StatusPaid, 100_000); code != 200 { // tin lặp của cổng sau khi xoá
		t.Error(code)
	}
}

func TestRetention(t *testing.T) {
	m := bridge(t)
	ctx := store.System(t.Context())
	id, _ := m.busyCustomer()
	fresh := m.order("moi", 7000, `,"account_ref":"khach-moi"`)["id"].(string)
	open := m.order("dang-khieu-nai", 7000, `,"account_ref":"khach-moi"`)["id"].(string)
	openRef := m.attempt(open, "main")
	m.pay(openRef, gateway.StatusPaid, 7000)
	m.mock.EditReversals(openRef, func(_ *[]gateway.SeenRefund, d *[]gateway.Dispute) {
		*d = []gateway.Dispute{{ID: "dp", Status: gateway.DisputeOpen, Amount: 7000, Currency: "VND"}}
	})
	m.reversed(openRef)
	m.exec(`DELETE FROM outbox WHERE payload LIKE '%khach-moi%'`)
	old := func(table, col string) {
		m.exec(`UPDATE ` + table + ` SET ` + col + `=` + col + ` - interval '100 days' WHERE true`)
	}
	for _, c := range [][2]string{{"payments", "created_at"}, {"transactions", "created_at"}, {"webhook_events", "created_at"}, {"outbox", "created_at"}, {"wallet_debits", "created_at"}, {"wallets", "updated_at"}, {"cards", "updated_at"}} {
		old(c[0], c[1])
	}
	m.exec(`UPDATE payments SET created_at=now() WHERE uid=$1`, fresh)
	if n, err := m.svc.Anonymize(ctx); n != 0 || err != nil || len(m.leaks()) == 0 {
		t.Fatal("chưa đặt thời hạn mà đã xoá", n, err)
	}
	for _, days := range []int{-1, 1, 89, 40000} {
		if err := m.svc.SetRetention(ctx, audit.CLI, m.id, days); err == nil {
			t.Error("chấp nhận", days)
		}
	}
	if err := m.svc.SetRetention(ctx, audit.CLI, m.id, 90); err != nil {
		t.Fatal(err)
	}
	if n, err := m.svc.Retention(ctx, m.id); n != 90 || err != nil {
		t.Error(n, err)
	}
	if n, err := m.svc.Anonymize(ctx); n != 2 || err != nil {
		t.Error(n, err)
	}
	// Thẻ và lịch đang dùng thì vẫn phải biết của ai.
	if l := strings.Join(m.leaks(), " "); l != "autopays cards" && l != "cards autopays" {
		t.Error(l)
	}
	if p := m.payment(id); p["account_ref"] != nil && p["account_ref"] != "" || p["paid_amount"] != 100_000.0 {
		t.Error(p)
	}
	for _, uid := range []string{fresh, open} {
		if p := m.payment(uid); p["account_ref"] != "khach-moi" {
			t.Error("xoá khoản chưa tới hạn hoặc đang khiếu nại", p)
		}
	}
	m.exec(`UPDATE cards SET status='removed', detach_at=NULL`)
	m.exec(`UPDATE autopays SET status='cancelled', next_run_at=now() - interval '100 days'`)
	if n, err := m.svc.Anonymize(ctx); n != 0 || err != nil || m.leaks() != nil {
		t.Error(n, err, m.leaks())
	}
}

func TestReport(t *testing.T) {
	m := bridge(t)
	ctx := store.System(t.Context())
	id, ref := m.paidOrder("o1", 100_000)
	m.refund(id, "r1", 30_000, "")
	_, lost := m.paidOrder("o2", 50_000)
	m.mock.EditReversals(lost, func(_ *[]gateway.SeenRefund, d *[]gateway.Dispute) {
		*d = []gateway.Dispute{{ID: "dp", Status: gateway.DisputeLost, Amount: 50_000, Currency: "VND"}}
	})
	m.reversed(lost)
	m.pay(m.attempt(m.order("o3", 5000, "")["id"].(string), "main"), gateway.StatusFailed, 5000)
	m.attempt(m.order("o4", 5000, "")["id"].(string), "main") // đang chờ: chưa tính vào tỉ lệ
	m.exec(`UPDATE transactions SET paid_at=paid_at - interval '1 day', created_at=created_at - interval '1 day' WHERE ref=$1`, ref)
	m.exec(`INSERT INTO connections (merchant_id, site, name, platform, webhook_url, webhook_secret, created_by) VALUES ($1,'https://shop.example','x','x','','','x')`, m.id)
	m.exec(`UPDATE payments SET connection_id=(SELECT id FROM connections) WHERE uid=$1`, id)

	to := time.Now().Add(time.Hour)
	get := func(by string) []payment.ReportLine {
		l, err := m.svc.Report(ctx, m.id, by, to.AddDate(0, 0, -10), to)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	all := payment.ReportLine{Currency: "VND", Tried: 3, Won: 2, Paid: 2, Revenue: 150_000, Refunds: 1, Refunded: 30_000, Lost: 50_000}
	for _, by := range []string{"day", "channel", "site"} {
		if s := payment.Totals(get(by)); len(s) != 1 || s[0] != all {
			t.Error(by, s)
		}
	}
	if l := get("day"); len(l) != 2 || l[0].Net() != -30_000 || l[1].Net() != 100_000 || l[1].SuccessRate() != 100 {
		t.Error(l) // hôm nay: thu 50.000, mất 50.000, hoàn 30.000 của khoản thu hôm qua
	}
	if l := get("channel"); len(l) != 1 || l[0].Key != "main" || l[0].SuccessRate() != 67 {
		t.Error(l)
	}
	if l := get("site"); len(l) != 2 || l[0].Key != "https://shop.example" || l[0].Net() != 70_000 || l[1].Key != "" {
		t.Error(l)
	}
	if (payment.ReportLine{}).SuccessRate() != -1 {
		t.Error("chưa có lần trả nào thì không có tỉ lệ")
	}
	for _, f := range []func() error{
		func() error { _, err := m.svc.Report(ctx, m.id, "khach", to.AddDate(0, 0, -1), to); return err },
		func() error { _, err := m.svc.Report(ctx, m.id, "day", to, to); return err },
		func() error { _, err := m.svc.Report(ctx, m.id, "day", to.AddDate(-2, 0, 0), to); return err },
	} {
		if !payment.IsCode(f(), payment.CodeInvalid) {
			t.Error("chấp nhận bộ lọc sai")
		}
	}
}
