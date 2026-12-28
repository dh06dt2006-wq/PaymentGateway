package web

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

func (m *merchant) refund(id, req string, amount int64, rest string) (int, map[string]any) {
	m.Helper()
	return m.call("POST", "/api/v1/payments/"+id+"/refunds", fmt.Sprintf(`{"request_id":%q,"amount":%d%s}`, req, amount, rest))
}

// paidOrder tạo một thanh toán khách đã trả đủ.
func (m *merchant) paidOrder(req string, amount int64) (id, ref string) {
	m.Helper()
	id = m.order(req, amount, "")["id"].(string)
	ref = m.attempt(id, "main")
	m.pay(ref, gateway.StatusPaid, amount)
	return id, ref
}

// refundLater giả lập thời gian trôi qua rồi chạy nhiều tiến trình nền cùng lúc.
func (m *merchant) refundLater(minutes int) {
	m.Helper()
	m.exec(`UPDATE refunds SET next_check_at=now(), created_at=created_at-make_interval(mins => $1), sent_at=sent_at-make_interval(mins => $1) WHERE status='pending'`, minutes)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := m.svc.RunRefunds(context.Background()); err != nil {
				m.Error(err)
			}
		})
	}
	wg.Wait()
}

func (m *merchant) refundStatus(id string) string {
	m.Helper()
	_, out := m.call("GET", "/api/v1/payments/"+id+"/refunds", "")
	var s []string
	for _, f := range out["data"].([]any) {
		s = append(s, f.(map[string]any)["status"].(string))
	}
	return strings.Join(s, " ")
}

func TestRefundRules(t *testing.T) {
	m := bridge(t)
	id := m.order("o1", 100_000, "")["id"].(string)
	if code, out := m.refund(id, "x", 1, ""); code != 409 || out["error"].(map[string]any)["code"] != "not_refundable" {
		t.Error("chưa trả tiền mà hoàn được", code, out)
	}
	m.pay(m.attempt(id, "main"), gateway.StatusPaid, 100_000)
	for _, bad := range []string{`{"request_id":"x"}`, `{"request_id":"x","amount":0}`, `{"request_id":"x","amount":-5}`, `{"amount":5}`, `{"request_id":"x","amount":5,"all":true}`} {
		if code, out := m.call("POST", "/api/v1/payments/"+id+"/refunds", bad); code != 400 {
			t.Error(bad, code, out)
		}
	}
	code, out := m.refund(id, "r1", 30_000, `,"reason":"Trả hàng"`)
	if code != 201 || out["status"] != "succeeded" || out["payment_request_id"] != "o1" || out["provider_refund_id"] == nil {
		t.Fatal(code, out)
	}
	if code, again := m.refund(id, "r1", 30_000, ""); code != 200 || again["id"] != out["id"] {
		t.Error("gửi lại không trả lần hoàn cũ", code, again)
	}
	if code, _ := m.refund(id, "r1", 40_000, ""); code != 409 {
		t.Error("cùng request_id khác số tiền", code)
	}
	if code, out := m.refund(id, "r2", 70_001, ""); code != 409 || out["error"].(map[string]any)["code"] != "refund_exceeds_payment" {
		t.Error("hoàn quá số đã thu", code, out)
	}
	if code, _ := m.refund(id, "r3", 70_000, ""); code != 201 {
		t.Error("hoàn nốt phần còn lại", code)
	}
	if p := m.payment(id); p["refunded_amount"] != 100_000.0 || p["status"] != "paid" {
		t.Error(p)
	}
	if m.mock.Refunds != 2 {
		t.Error("số lần gọi cổng", m.mock.Refunds)
	}
	m.wantEvents("payment.paid", "refund.succeeded", "refund.succeeded")
	if code, _ := m.refund(id, "r4", 1000, `,"transaction_ref":"khong-co"`); code != 404 {
		t.Error("giao dịch lạ", code)
	}
}

// Nhiều yêu cầu cùng lúc không bao giờ hoàn quá số đã thu, và cùng request_id chỉ tới cổng một lần.
func TestRefundConcurrent(t *testing.T) {
	m := bridge(t)
	id, _ := m.paidOrder("o1", 100_000)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() { m.refund(id, fmt.Sprint("r", i%10), 30_000, "") })
	}
	wg.Wait()
	var sum, n int64
	m.scan(&sum, `SELECT sum(amount)::bigint FROM refunds WHERE status='succeeded'`)
	m.scan(&n, `SELECT count(*) FROM refunds`)
	if sum != 90_000 || n != 3 || m.mock.Refunds != 3 {
		t.Error(sum, n, m.mock.Refunds)
	}
}

func TestRefundUnknownResult(t *testing.T) {
	m := bridge(t)
	id, _ := m.paidOrder("o1", 100_000)
	last := func(req string, mode mock.RefundMode) {
		t.Helper()
		m.mock.SetRefund(mode)
		if code, out := m.refund(id, req, 60_000, ""); code != 201 || (mode != mock.RefundReject && out["status"] != "pending") {
			t.Fatal(req, code, out)
		}
		m.mock.SetRefund(mock.RefundOK)
	}

	last("tu-choi", mock.RefundReject) // từ chối rõ ràng: trả lại phần được hoàn ngay
	if s := m.refundStatus(id); s != "failed" {
		t.Error(s)
	}

	last("lac-duong", mock.RefundLost)
	if code, _ := m.refund(id, "r", 60_000, ""); code != 409 {
		t.Error("lần trước chưa rõ kết quả mà hoàn tiếp được", code)
	}
	m.refundLater(5)
	if s := m.refundStatus(id); s != "failed pending" {
		t.Error("kết luận quá sớm", s)
	}
	m.refundLater(40)
	if s := m.refundStatus(id); s != "failed failed" {
		t.Error(s)
	}

	last("mat-phan-hoi", mock.RefundTimeout)
	calls := m.mock.Refunds
	m.refundLater(2)
	if s := m.refundStatus(id); s != "failed failed succeeded" || m.mock.Refunds != calls {
		t.Error(s, m.mock.Refunds, calls)
	}

	m.mock.SetRefund(mock.RefundPending)
	if _, out := m.refund(id, "cham", 40_000, ""); out["status"] != "pending" {
		t.Error(out)
	}
	m.refundLater(60 * 24 * 3)
	if s := m.refundStatus(id); !strings.HasSuffix(s, "pending") {
		t.Error("cổng còn đang xử lý mà đã kết luận", s)
	}
	m.mock.FinishRefund(gateway.StatusFailed)
	m.refundLater(1)
	if s := m.refundStatus(id); s != "failed failed succeeded failed" || m.mock.Refunds != calls+1 {
		t.Error(s, m.mock.Refunds)
	}
	m.wantEvents("payment.paid", "refund.failed", "refund.failed", "refund.succeeded", "refund.failed")
	if p := m.payment(id); p["refunded_amount"] != 60_000.0 {
		t.Error(p)
	}
}

// Tiến trình chết ngay sau khi đánh dấu đã gửi, hoặc chưa kịp gửi.
func TestRefundCrash(t *testing.T) {
	m := bridge(t)
	id, _ := m.paidOrder("o1", 100_000)
	m.refund(id, "r1", 10_000, "")
	m.exec(`UPDATE refunds SET status='pending', finished_at=NULL, provider_refund_id=''`)
	m.refundLater(1)
	if s := m.refundStatus(id); s != "succeeded" || m.mock.Refunds != 1 {
		t.Error("đã gửi thì chỉ được tra lại", s, m.mock.Refunds)
	}
	m.exec(`INSERT INTO refunds (merchant_id, payment_id, transaction_id, ref, request_id, amount, currency, created_by)
		SELECT merchant_id, payment_id, id, '261228999999999', 'r2', 5000, 'VND', 'x' FROM transactions`)
	m.refundLater(0)
	if s := m.refundStatus(id); s != "succeeded succeeded" || m.mock.Refunds != 2 {
		t.Error("chưa gửi thì phải gửi đúng một lần", s, m.mock.Refunds)
	}
}

// Bản sao lưu chụp lúc lần hoàn còn xếp hàng; sau mốc đó nó đã được gửi. Khôi phục rồi thì chỉ được tra lại.
func TestRefundAfterRestore(t *testing.T) {
	m := bridge(t)
	id, _ := m.paidOrder("o1", 100_000)
	m.refund(id, "r1", 10_000, "")
	m.exec(`UPDATE refunds SET status='pending', finished_at=NULL, provider_refund_id='', sent_at=NULL`)
	if _, err := ops.AfterRestore(store.System(t.Context()), m.db, time.Now()); err != nil {
		t.Fatal(err)
	}
	m.refundLater(1)
	if s := m.refundStatus(id); s != "succeeded" || m.mock.Refunds != 1 {
		t.Error("khôi phục xong lại hoàn lần nữa", s, m.mock.Refunds)
	}
}

func TestRefundDuplicate(t *testing.T) {
	m := bridge(t)
	id := m.order("o1", 100_000, "")["id"].(string)
	first := m.attempt(id, "main")
	second := m.attempt(id, "alt")
	m.pay(first, gateway.StatusPaid, 100_000)
	m.exec(`UPDATE transactions SET channel_id=$1 WHERE ref=$2`, m.channel.ID, second)
	m.pay(second, gateway.StatusPaid, 100_000)
	if p := m.payment(id); p["duplicate_amount"] != 100_000.0 {
		t.Fatal(p)
	}
	resolved := func() (ok bool) {
		m.scan(&ok, `SELECT duplicate_resolved_at IS NOT NULL FROM payments`)
		return ok
	}
	m.mock.SetRefund(mock.RefundPending)
	m.refund(id, "r1", 60_000, `,"transaction_ref":"`+second+`"`)
	if _, err := m.svc.ResolveDuplicate(store.System(t.Context()), audit.CLI, m.id, id); err == nil {
		t.Error("đang hoàn qua cổng mà vẫn đánh dấu tay được")
	}
	m.mock.FinishRefund(gateway.StatusPaid)
	m.refundLater(1)
	if resolved() {
		t.Error("mới hoàn một phần")
	}
	m.mock.SetRefund(mock.RefundOK)
	if m.refund(id, "r2", 40_000, `,"transaction_ref":"`+second+`"`); !resolved() {
		t.Error("đã hoàn hết khoản trả trùng mà còn nhắc")
	}

	m.exec(`DELETE FROM refunds`) // như thể người bán tự hoàn trên trang của cổng rồi đánh dấu
	if code, out := m.refund(id, "r3", 1000, `,"transaction_ref":"`+second+`"`); code != 409 {
		t.Error("khoản đã ghi nhận hoàn ở nơi khác mà vẫn hoàn được", code, out)
	}
	if code, out := m.refund(id, "r4", 1000, ""); code != 201 {
		t.Error("khoản chính vẫn hoàn được", code, out)
	}
}

func TestRefundKeyLimits(t *testing.T) {
	m := bridge(t)
	id, _ := m.paidOrder("o1", 100_000)
	full := m.key
	m.key = m.newKey(payment.NewAPIKey{Scopes: payment.PluginScopes, Bearer: true})
	if code, _ := m.refund(id, "r1", 1000, ""); code != 403 {
		t.Error("key thường hoàn được tiền", code)
	}
	if _, err := m.svc.CreateAPIKey(store.System(t.Context()), audit.CLI, m.id, payment.NewAPIKey{Name: "x", Scopes: []string{payment.ScopeRefund}}); err == nil {
		t.Error("tạo được key hoàn tiền không hạn mức")
	}
	m.key = m.newKey(payment.NewAPIKey{Scopes: append([]string{payment.ScopeRefund}, payment.PluginScopes...), Bearer: true, RefundLimits: map[string]int64{"VND": 50_000}})
	if code, _ := m.refund(id, "r1", 40_000, ""); code != 201 {
		t.Error(code)
	}
	if code, out := m.refund(id, "r2", 20_000, ""); code != 403 || out["error"].(map[string]any)["code"] != "key_limit_exceeded" {
		t.Error("vượt hạn mức ngày", code, out)
	}
	m.key = full
	if code, _ := m.refund(id, "r2", 20_000, ""); code != 201 {
		t.Error(code)
	}
}
