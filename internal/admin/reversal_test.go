package admin

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
)

func TestDisputePages(t *testing.T) {
	e := setup(t)
	uid, ref := e.paidPayment("p1", 100_000)
	b := e.login(account.Admin)
	page := "/admin/m/a/t/" + ref
	e.mock.EditReversals(ref, func(r *[]gateway.SeenRefund, d *[]gateway.Dispute) {
		*r = []gateway.SeenRefund{{ID: "re_ngoai", Amount: 30_000, Status: gateway.StatusPaid}}
		*d = []gateway.Dispute{{ID: "dp_1", Status: gateway.DisputeOpen, Amount: 70_000, Currency: "VND", Reason: "fraudulent", RespondBy: time.Now().Add(time.Hour)}}
	})
	if code, body := b.post(page + "/sync"); code != 200 || !strings.Contains(body, "làm ở phía cổng") || !strings.Contains(body, "khách đang khiếu nại") || !strings.Contains(body, "Ghi lại lần hoàn") {
		t.Fatal(code, body)
	}
	if _, body := b.get("/admin/m/a/payments"); !strings.Contains(body, "1 khoản bị khách khiếu nại") {
		t.Error(body)
	}
	if _, body := b.get("/admin/m/a/payments?issue=dispute"); !strings.Contains(body, uid) || !strings.Contains(body, "Đang bị khiếu nại") {
		t.Error(body)
	}
	if _, body := b.get("/admin/m/a/payments/" + uid); !strings.Contains(body, "dp_1") || !strings.Contains(body, "Trả lời trên trang của cổng trước") {
		t.Error(body)
	}
	if n := e.count(`SELECT count(*) FROM mails WHERE body LIKE '%dp_1%'`); n != 1 {
		t.Error("email báo khiếu nại", n)
	}
	if n := e.count(`SELECT count(*) FROM mails WHERE body LIKE '%re_ngoai%'`); n != 1 {
		t.Error("email báo hoàn tiền ở ngoài", n)
	}
	e.mock.EditReversals(ref, func(_ *[]gateway.SeenRefund, d *[]gateway.Dispute) { (*d)[0].Status = gateway.DisputeWon })
	b.post(page + "/sync")
	if _, body := b.get("/admin/m/a/payments?issue=dispute"); strings.Contains(body, uid) {
		t.Error("khiếu nại đã xong mà còn nhắc")
	}
}

func TestRecordOutsideRefund(t *testing.T) {
	e := setup(t)
	_, ref := e.paidPayment("p1", 100_000)
	page := "/admin/m/a/t/" + ref
	if code, _ := e.login(account.Operator).post(page+"/refund/outside", "request_id", "x", "amount", "1000", "reason", "x"); code != 403 {
		t.Error("người vận hành ghi được lần hoàn", code)
	}
	b := e.login(account.Admin)
	if code, body := b.post(page+"/refund/outside", "request_id", "x", "amount", "100001", "reason", "tay"); code != 400 || !strings.Contains(body, "không quá 100.000") {
		t.Error(code, body)
	}
	if code, _ := b.post("/admin/m/a/t/khong-co/refund/outside", "request_id", "x", "amount", "1", "reason", "tay"); code != 404 {
		t.Error(code)
	}
	if code, body := b.post(page+"/refund/outside", "request_id", "x", "amount", "40000", "reason", "chuyển khoản tay"); code != 200 || !strings.Contains(body, "ghi lại") || !strings.Contains(body, "Còn hoàn được 60.000") || e.mock.Refunds != 0 {
		t.Error(code, body)
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE action='refund.outside' AND detail LIKE '%chuyển khoản tay%'`); n != 1 {
		t.Error("nhật ký", n)
	}
}

// Cổng báo bằng ErrReversed (VNPAY, MoMo) hoặc cho đọc chi tiết (Stripe): đối soát đều phải chỉ ra.
func TestReconReversals(t *testing.T) {
	e := setup(t)
	b := e.login(account.Operator)
	paid := func(id string) string {
		r := e.buy("a", id, 1000)
		e.mock.SetStatus(r, gateway.StatusPaid, 1000)
		e.pay("a", r, 1000, "VND")
		return r
	}
	paid("khop")
	e.mock.EditReversals(paid("hoan-ngoai"), func(r *[]gateway.SeenRefund, _ *[]gateway.Dispute) {
		*r = []gateway.SeenRefund{{ID: "re", Amount: 400, Status: gateway.StatusPaid}}
	})
	e.mock.FailReversals(paid("thieu-quyen"), gateway.ErrReversed)
	blind := paid("khong-chi-tiet")
	e.mock.FailQuery(blind, gateway.ErrReversed)
	b.post("/admin/m/a/recon/api", "channel", "main", "from", today(), "to", today())
	run, kinds := e.finish("a")
	if kinds[recon.KindReversed] != 2 || kinds[recon.KindUnchecked] != 1 || run.Matched != 1 {
		t.Errorf("%+v %v", run, kinds)
	}
	if _, body := b.get(fmt.Sprintf("/admin/m/a/recon/%d", run.ID)); !strings.Contains(body, "Đã hoàn hoặc khiếu nại") {
		t.Error(body)
	}
	if n := e.count(`SELECT count(*) FROM refunds WHERE origin='gateway' AND amount=400`); n != 1 {
		t.Error("lần hoàn đối soát tìm ra phải được ghi", n)
	}
}
