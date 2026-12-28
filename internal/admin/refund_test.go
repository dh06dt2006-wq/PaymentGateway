package admin

import (
	"context"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

func (e *env) paidPayment(req string, amount int64) (uid, ref string) {
	e.Helper()
	p, _, err := e.svc.CreatePayment(e.ctx, e.keys["a"], payment.PaymentRequest{RequestID: req, Amount: amount, Currency: "VND", Channel: "main", Flow: "direct"})
	e.must(err)
	e.must(e.db.QueryRow(e.ctx, `SELECT ref FROM transactions WHERE payment_id=(SELECT id FROM payments WHERE uid=$1)`, p.UID).Scan(&ref))
	e.pay("a", ref, amount, "VND")
	return p.UID, ref
}

func TestGatewayRefundPage(t *testing.T) {
	e := setup(t)
	uid, ref := e.paidPayment("p1", 100_000)
	page := "/admin/m/a/t/" + ref
	op := e.login(account.Operator)
	if code, _ := op.post(page+"/refund", "request_id", "x", "amount", "1000", "reason", "x"); code != 403 {
		t.Error("người vận hành hoàn được tiền", code)
	}
	b := e.login(account.Admin)
	code, body := b.get(page + "/refund")
	if code != 200 || !strings.Contains(body, `value="100000"`) {
		t.Fatal(code, body)
	}
	if code, body := b.post(page+"/refund", "request_id", "x", "amount", "1000", "reason", " "); code != 400 || !strings.Contains(body, "cần ghi lý do") {
		t.Error(code)
	}
	for range 2 { // bấm hai lần
		if code, body = b.post(page+"/refund", "request_id", "x", "amount", "40000", "reason", "Trả hàng"); code != 200 || !strings.Contains(body, "Đã hoàn") {
			t.Fatal(code, body)
		}
	}
	if e.mock.Refunds != 1 || !strings.Contains(body, "Còn hoàn được 60.000") {
		t.Error(e.mock.Refunds, body)
	}
	if code, body := b.post(page+"/refund", "request_id", "y", "amount", "60001", "reason", "x"); code != 400 || !strings.Contains(body, "chỉ còn hoàn được") {
		t.Error(code, body)
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE action='payment.refund' AND target='` + uid + `'`); n != 1 {
		t.Error("nhật ký", n)
	}

	// Cổng không cho biết kết quả: chỉ kết luận tay được sau khi đã chờ đủ.
	e.mock.SetRefund(mock.RefundPending)
	b.post(page+"/refund", "request_id", "z", "amount", "10000", "reason", "x")
	var id string
	e.must(e.db.QueryRow(e.ctx, `SELECT ref FROM refunds WHERE status='pending'`).Scan(&id))
	if code, _ := b.post("/admin/m/a/refunds/"+id+"/close", "action", "failed", "note", "x"); code != 400 {
		t.Error("kết luận khi cổng còn đang trả lời", code)
	}
	e.sql(`UPDATE refunds SET sent_at=now()-interval '20 minutes', created_at=now()-interval '2 days' WHERE status='pending'`)
	if _, body := b.get("/admin/m/a/payments"); !strings.Contains(body, "1 lần hoàn tiền chưa có kết quả") {
		t.Error("không nhắc lần hoàn bị treo")
	}
	if code, _ := op.post("/admin/m/a/refunds/"+id+"/close", "action", "failed", "note", "x"); code != 403 {
		t.Error(code)
	}
	if code, body := b.post("/admin/m/a/refunds/"+id+"/close", "action", "failed", "note", "trang của cổng không có"); code != 200 || !strings.Contains(body, "Người quản trị kết luận") {
		t.Error(code, body)
	}
	if code, _ := b.post("/admin/m/a/refunds/"+id+"/close", "action", "succeeded", "note", "x"); code != 400 {
		t.Error("kết luận lại lần đã xong", code)
	}
}

// Trang quản trị không mở được khoá của cổng: chỉ xếp hàng, tiến trình nền gửi.
func TestGatewayRefundSplit(t *testing.T) {
	e := setup(t)
	_, ref := e.paidPayment("p1", 100_000)
	e.split()
	b := e.login(account.Admin)
	if code, body := b.post("/admin/m/a/t/"+ref+"/refund", "request_id", "x", "amount", "40000", "reason", "x"); code != 200 || !strings.Contains(body, "Đang chờ cổng") || e.mock.Refunds != 0 {
		t.Fatal(code, body, e.mock.Refunds)
	}
	if n, err := e.svc.RunRefunds(context.Background()); n != 1 || err != nil || e.mock.Refunds != 1 {
		t.Fatal(n, err, e.mock.Refunds)
	}
	if n := e.count(`SELECT count(*) FROM refunds WHERE status='succeeded'`); n != 1 {
		t.Error(n)
	}
}

func TestRefundKeyForm(t *testing.T) {
	e := setup(t)
	b := e.login(account.Admin)
	if code, _ := b.post("/admin/m/a/keys", "name", "shop", "days", "90", "refund", "1"); code != 400 {
		t.Error("key hoàn tiền không hạn mức", code)
	}
	if code, body := b.post("/admin/m/a/keys", "name", "shop", "days", "90", "refund", "1", "refund_vnd", "5000000"); code != 200 || !strings.Contains(body, "hoàn tối đa 5.000.000") {
		t.Error(code, body)
	}
}
