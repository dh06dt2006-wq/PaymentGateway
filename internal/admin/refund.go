package admin

import (
	"crypto/rand"
	"net/http"
	"strconv"
	"strings"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

type gatewayRefundData struct {
	T                         payment.Transaction
	R                         payment.Refundable
	RequestID, Amount, Reason string
	Outside                   bool // đang ghi lại lần hoàn đã làm ở nơi khác
}

func (u *ui) gatewayRefundForm(w http.ResponseWriter, r *http.Request, p page) {
	u.showGatewayRefund(w, r, p, gatewayRefundData{RequestID: "admin-" + rand.Text()}) // bấm gửi hai lần cũng chỉ hoàn một lần
}

func (u *ui) showGatewayRefund(w http.ResponseWriter, r *http.Request, p page, d gatewayRefundData) {
	var err error
	if d.T, err = u.svc.GetTransaction(r.Context(), p.Merchant.ID, r.PathValue("ref")); err == nil {
		d.R, err = u.svc.Refundable(r.Context(), d.T)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	if d.Amount == "" {
		d.Amount = strconv.FormatInt(d.R.Remaining, 10)
	}
	p.Nav, p.Data = "transactions", d
	u.render(w, r, statusFor(p), "gateway_refund.html", p)
}

func (u *ui) gatewayRefund(w http.ResponseWriter, r *http.Request, p page) {
	ref := r.PathValue("ref")
	d := gatewayRefundData{RequestID: r.PostFormValue("request_id"), Amount: strings.TrimSpace(r.PostFormValue("amount")), Reason: r.PostFormValue("reason")}
	amount, _ := strconv.ParseInt(d.Amount, 10, 64) // sai thì bằng 0 và bị từ chối
	t, err := u.svc.GetTransaction(r.Context(), p.Merchant.ID, ref)
	if err == nil {
		_, err = u.svc.AdminCreateRefund(r.Context(), p.User.Actor(), p.Merchant.ID, t.PaymentUID, payment.GatewayRefundRequest{RequestID: d.RequestID, Amount: amount, Reason: d.Reason, TransactionRef: ref})
	}
	if err != nil {
		msg, ok := userError(err)
		if !ok || payment.IsCode(err, payment.CodeNotFound) {
			u.fail(w, r, p, err)
			return
		}
		p.Err = msg
		u.showGatewayRefund(w, r, p, d)
		return
	}
	done(w, r, p.base()+"/t/"+ref, "refund_sent")
}

// outsideRefund ghi lại lần hoàn đã làm trên trang của cổng hoặc bằng chuyển khoản.
func (u *ui) outsideRefund(w http.ResponseWriter, r *http.Request, p page) {
	ref := r.PathValue("ref")
	d := gatewayRefundData{RequestID: r.PostFormValue("request_id"), Amount: strings.TrimSpace(r.PostFormValue("amount")), Reason: r.PostFormValue("reason"), Outside: true}
	amount, _ := strconv.ParseInt(d.Amount, 10, 64)
	if err := u.svc.RecordRefund(r.Context(), p.User.Actor(), p.Merchant.ID, ref, d.RequestID, amount, d.Reason); err != nil {
		msg, ok := userError(err)
		if !ok || payment.IsCode(err, payment.CodeNotFound) {
			u.fail(w, r, p, err)
			return
		}
		p.Err = msg
		u.showGatewayRefund(w, r, p, d)
		return
	}
	done(w, r, p.base()+"/t/"+ref, "saved")
}

func (u *ui) closeRefund(w http.ResponseWriter, r *http.Request, p page) {
	action := r.PostFormValue("action")
	if action != "succeeded" && action != "failed" {
		u.notFound(w, r, p)
		return
	}
	f, err := u.svc.CloseRefund(r.Context(), p.User.Actor(), p.Merchant.ID, r.PathValue("ref"), action == "succeeded", r.PostFormValue("note"))
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/t/"+f.TransactionRef, "saved")
}
