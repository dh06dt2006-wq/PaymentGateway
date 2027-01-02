package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// reversed gửi webhook báo khoản này có hoàn tiền hoặc khiếu nại.
func (m *merchant) reversed(ref string) int {
	m.Helper()
	body, h := mock.SignReversal(hookSecret+m.code, ref)
	req, _ := http.NewRequest("POST", m.svc.WebhookURL(m.channel), strings.NewReader(string(body)))
	req.Header = h
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		m.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func (m *merchant) refunds(id string) (out []map[string]any) {
	m.Helper()
	_, body := m.call("GET", "/api/v1/payments/"+id+"/refunds", "")
	for _, f := range body["data"].([]any) {
		out = append(out, f.(map[string]any))
	}
	return out
}

func (m *merchant) transaction(ref string) payment.Transaction {
	m.Helper()
	t, err := m.svc.GetTransaction(store.System(context.Background()), m.id, ref)
	if err != nil {
		m.Fatal(err)
	}
	return t
}

func (m *merchant) paidCredit(req string, amount int64) (id, ref string) {
	m.Helper()
	id = m.order(req, amount, `,"credit":{}`)["id"].(string)
	ref = m.attempt(id, "main")
	m.pay(ref, gateway.StatusPaid, amount)
	return id, ref
}

// Hoàn trên trang của cổng: app ghi lại đúng một lần, báo website, tính credit thu lại, không hoàn quá số còn lại.
func TestRefundOutside(t *testing.T) {
	m := bridge(t)
	m.rule(payment.CreditConfig{PerAmount: 1000, Credits: 10, Bonuses: []payment.CreditBonus{{MinAmount: 100_000, Percent: 10}}})
	id, ref := m.paidCredit("o1", 100_000) // 1100 xu, trong đó 100 là thưởng
	set := func(s gateway.Status) {
		m.mock.EditReversals(ref, func(r *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
			*r = []gateway.SeenRefund{{ID: "re_ngoai", Amount: 40_000, Status: s, RawCode: "ma"}}
		})
	}
	set(gateway.StatusFailed)
	if m.reversed(ref); len(m.refunds(id)) != 0 {
		t.Fatal("lần hoàn không thành ở nơi khác không được ghi")
	}
	set(gateway.StatusPending)
	m.reversed(ref)
	if f := m.refunds(id); len(f) != 1 || f[0]["status"] != "pending" || f[0]["origin"] != "gateway" {
		t.Fatal(f)
	}
	if code, out := m.refund(id, "qua", 60_001, ""); code != 409 || out["error"].(map[string]any)["code"] != payment.CodeRefundOverPaid {
		t.Error("hoàn quá số còn lại", code, out)
	}
	set(gateway.StatusPaid)
	m.refundLater(1) // mất webhook: tiến trình nền tự hỏi lại, và không bao giờ gửi nó sang cổng
	if m.mock.Refunds != 0 {
		t.Fatal("gửi lại lần hoàn làm ở nơi khác")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { m.reversed(ref) })
	}
	wg.Wait()
	f := m.refunds(id)
	if len(f) != 1 || f[0]["status"] != "succeeded" || f[0]["credit_change"] != -500.0 {
		t.Fatal(f) // còn 60.000 chỉ được 600, mất cả thưởng
	}
	if p := m.payment(id); p["refunded_amount"] != 40_000.0 || p["credit_returned"] != 500.0 || p["status"] != "paid" {
		t.Error(p)
	}
	if code, out := m.refund(id, "het", 60_000, ""); code != 201 || out["credit_change"] != -600.0 {
		t.Error(code, out)
	}
	if p := m.payment(id); p["credit_returned"] != 1100.0 {
		t.Error(p)
	}

	// Ngân hàng của khách trả tiền hoàn về: khách chưa có tiền, phần credit được trả lại.
	set(gateway.StatusFailed)
	m.reversed(ref)
	for _, f := range m.refunds(id) {
		if (f["origin"] == "gateway") != (f["status"] == "failed") {
			t.Error(f)
		}
	}
	if p := m.payment(id); p["refunded_amount"] != 60_000.0 || p["credit_returned"] != 700.0 {
		t.Error(p)
	}
	m.wantEvents("payment.paid", "refund.succeeded", "refund.succeeded", "refund.failed")

	if code, out := m.refund(id, "outside:x", 1000, ""); code != 400 {
		t.Error("dùng được mã dành riêng", code, out)
	}
	if n := m.reversed("khong-co"); n != 404 {
		t.Error("khoản của hệ thống khác", n)
	}
	set("la")
	if n := m.reversed(ref); n < 500 {
		t.Error("trạng thái lạ phải báo lỗi để cổng gửi lại", n)
	}
}

// Kết luận "cổng không nhận được" mà sau đó cổng cho thấy đã hoàn: phải sửa lại, nếu không người bán hoàn hai lần.
func TestRefundFoundLater(t *testing.T) {
	m := bridge(t)
	id, ref := m.paidOrder("o1", 100_000)
	m.mock.SetRefund(mock.RefundPending)
	_, out := m.refund(id, "r1", 30_000, "")
	m.exec(`UPDATE refunds SET status='failed', failure_reason='not_received', finished_at=now()`)
	m.mock.EditReversals(ref, func(r *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
		*r = []gateway.SeenRefund{{ID: "re_1", Ref: out["id"].(string), Amount: 30_000, Status: gateway.StatusPaid}}
	})
	m.reversed(ref)
	if s := m.refundStatus(id); s != "succeeded" {
		t.Error(s)
	}
	m.exec(`UPDATE refunds SET status='failed', failure_reason='provider:1'`)
	if m.reversed(ref); m.refundStatus(id) != "failed" {
		t.Error("cổng đã từ chối thì không tự đổi thành công")
	}
}

func TestRefundRecordedByHand(t *testing.T) {
	m := bridge(t)
	m.rule(payment.CreditConfig{Packages: []payment.CreditPackage{{Amount: 100_000, Credits: 1000}}})
	ctx := store.System(t.Context())
	id, ref := m.paidCredit("o1", 100_000)
	record := func(req string, amount int64, note string) error {
		return m.svc.RecordRefund(ctx, audit.CLI, m.id, ref, req, amount, note)
	}
	for _, c := range []struct {
		req    string
		amount int64
		note   string
	}{{"a", 0, "x"}, {"a", 100_001, "x"}, {"a", 1, " "}, {"", 1, "x"}} {
		if err := record(c.req, c.amount, c.note); err == nil {
			t.Error("chấp nhận", c)
		}
	}
	if err := m.svc.RecordRefund(ctx, audit.CLI, m.id, "khong-co", "a", 1, "x"); !payment.IsCode(err, payment.CodeNotFound) {
		t.Error(err)
	}
	for range 2 {
		if err := record("a", 33_333, "chuyển khoản"); err != nil {
			t.Fatal(err)
		}
	}
	f := m.refunds(id)
	if len(f) != 1 || f[0]["origin"] != "manual" || f[0]["status"] != "succeeded" || f[0]["credit_change"] != -334.0 || m.mock.Refunds != 0 {
		t.Error(f) // 66.667 không khớp gói nào: chia theo tỉ lệ
	}
	unpaid := m.attempt(m.order("o2", 5000, "")["id"].(string), "main")
	if err := m.svc.RecordRefund(ctx, audit.CLI, m.id, unpaid, "b", 1, "x"); !payment.IsCode(err, payment.CodeNotRefundable) {
		t.Error(err)
	}
	m.wantEvents("payment.paid", "refund.succeeded")
}

func TestDispute(t *testing.T) {
	m := bridge(t)
	m.rule(payment.CreditConfig{PerAmount: 1000, Credits: 10})
	id, ref := m.paidCredit("o1", 100_000)
	due := time.Now().Add(72 * time.Hour).Truncate(time.Second)
	set := func(s gateway.DisputeStatus, amount int64, cur string) int {
		m.mock.EditReversals(ref, func(_ *[]gateway.SeenRefund, d *[]gateway.Dispute) {
			*d = []gateway.Dispute{{ID: "dp_1", Status: s, Amount: amount, Currency: cur, Reason: "fraudulent", RespondBy: due}}
		})
		m.reversed(ref)
		return m.reversed(ref) // tin lặp
	}
	set(gateway.DisputeInquiry, 30_000, "VND")
	if code, out := m.refund(id, "r1", 10_000, ""); code != 201 {
		t.Error("ngân hàng mới hỏi thì vẫn hoàn được", code, out)
	}
	set(gateway.DisputeOpen, 30_000, "VND")
	if code, out := m.refund(id, "r2", 1000, ""); code != 409 {
		t.Error("hoàn khoản đang bị khiếu nại", code, out)
	}
	p := m.payment(id)
	d := p["disputes"].([]any)[0].(map[string]any)
	if d["status"] != "open" || d["transaction_ref"] != ref || d["reason"] != "fraudulent" || d["respond_by"] == nil || p["credit_returned"] != 100.0 {
		t.Error(p)
	}
	set(gateway.DisputeLost, 30_000, "VND")
	if p := m.payment(id); p["credit_returned"] != 400.0 || p["disputes"].([]any)[0].(map[string]any)["credit_change"] != -300.0 {
		t.Error(p)
	}
	if code, out := m.refund(id, "r3", 60_001, ""); code != 409 {
		t.Error("tiền mất vì khiếu nại vẫn tính là còn", code, out)
	}
	set(gateway.DisputeWon, 30_000, "VND") // có ngân hàng xử lại lần hai
	if p := m.payment(id); p["credit_returned"] != 100.0 {
		t.Error(p)
	}
	set(gateway.DisputeLost, 2000, "USD") // khác tiền tệ: coi như mất hết
	if p := m.payment(id); p["credit_returned"] != 1000.0 {
		t.Error(p)
	}
	set(gateway.DisputeClosed, 2000, "USD")
	m.wantEvents("payment.paid", "payment.disputed", "refund.succeeded", "payment.disputed", "payment.disputed", "payment.disputed", "payment.disputed", "payment.disputed")
	if n := set("la", 1, "VND"); n < 500 {
		t.Error("trạng thái lạ", n)
	}

	// Câu trả lời cũ của cổng tới trễ không được đè lên câu mới hơn.
	m.exec(`UPDATE disputes SET seen_at=now() + interval '1 hour'`)
	set(gateway.DisputeOpen, 30_000, "VND")
	if p := m.payment(id); p["disputes"].([]any)[0].(map[string]any)["status"] != "closed" {
		t.Error(p)
	}
}

// Hoàn khoản trả trùng ở trang của cổng thì hết nhắc; tiền quay về thì nhắc lại.
func TestDuplicateRefundedOutside(t *testing.T) {
	m := bridge(t)
	id := m.order("o1", 100_000, "")["id"].(string)
	first, second := m.attempt(id, "main"), m.attempt(id, "alt")
	m.exec(`UPDATE transactions SET channel_id=$1 WHERE ref=$2`, m.channel.ID, second)
	m.pay(first, gateway.StatusPaid, 100_000)
	m.pay(second, gateway.StatusPaid, 100_000)
	for _, s := range []gateway.Status{gateway.StatusPaid, gateway.StatusFailed} {
		m.mock.EditReversals(second, func(r *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
			*r = []gateway.SeenRefund{{ID: "re", Amount: 100_000, Status: s}}
		})
		m.reversed(second)
		var resolved bool
		if m.scan(&resolved, `SELECT duplicate_resolved_at IS NOT NULL FROM payments`); resolved != (s == gateway.StatusPaid) {
			t.Error(s, resolved)
		}
	}
}

func TestSyncReversals(t *testing.T) {
	m := bridge(t)
	ctx := store.System(t.Context())
	id, ref := m.paidOrder("o1", 100_000)
	m.mock.EditReversals(ref, func(r *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
		*r = []gateway.SeenRefund{{ID: "re", Amount: 1000, Status: gateway.StatusPaid}}
	})
	// Cổng chỉ trả được một phần: phần đọc được vẫn phải ghi.
	m.mock.FailReversals(ref, errors.New("thiếu quyền"))
	if n, ok, err := m.svc.SyncReversals(ctx, m.transaction(ref)); n != 1 || !ok || err == nil {
		t.Error(n, ok, err)
	}
	m.mock.FailReversals(ref, nil)
	if s := m.refundStatus(id); s != "succeeded" {
		t.Error(s)
	}
	if n, ok, err := m.svc.SyncReversals(ctx, m.transaction(ref)); n != 0 || !ok || err != nil {
		t.Error(n, ok, err)
	}
	unpaid := m.attempt(m.order("o2", 5000, "")["id"].(string), "main")
	if _, ok, err := m.svc.SyncReversals(ctx, m.transaction(unpaid)); ok || err != nil {
		t.Error(ok, err)
	}
	// Người quản trị bấm hỏi lại: nhận ra lần hoàn mới dù webhook đã mất.
	m.mock.EditReversals(ref, func(r *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
		*r = append(*r, gateway.SeenRefund{ID: "re2", Amount: 2000, Status: gateway.StatusPaid})
	})
	if _, err := m.svc.SyncNow(ctx, audit.CLI, m.id, ref); err != nil || m.payment(id)["refunded_amount"] != 3000.0 {
		t.Error(err, m.payment(id))
	}
}

// Cổng không cho đọc chi tiết mà báo khoản đã bị hoàn: nói rõ cho người quản trị biết phải làm gì.
func TestSyncReversedWithoutDetail(t *testing.T) {
	m := bridge(t)
	_, ref := m.paidOrder("o1", 100_000)
	m.mock.FailReversals(ref, gateway.ErrReversed)
	if _, err := m.svc.SyncNow(store.System(t.Context()), audit.CLI, m.id, ref); err == nil || !strings.Contains(err.Error(), "ghi lại") {
		t.Error(err)
	}
}

// Trang giả của cổng có nút hoàn tiền và khiếu nại, để thử trọn luồng khi viết phần tích hợp.
func TestMockReversePage(t *testing.T) {
	m := bridge(t)
	id := m.order("o1", 100_000, "")["id"].(string)
	ref := m.attempt(id, "main")
	for _, a := range []string{"paid", "refund", "dispute", "won", "lost"} {
		if _, body, _ := m.page("/mock/pay/" + ref); strings.Contains(body, `value="lost"`) != (a != "paid") {
			t.Fatal(a, body)
		}
		res, err := noFollow.PostForm(m.url+"/mock/pay/"+ref, url.Values{"action": {a}})
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	p := m.payment(id)
	if p["refunded_amount"] != 50_000.0 || p["disputes"].([]any)[0].(map[string]any)["status"] != "lost" {
		t.Error(p)
	}
}
