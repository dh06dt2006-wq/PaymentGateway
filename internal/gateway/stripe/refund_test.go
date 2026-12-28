package stripe

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

func refundJSON(status string) string {
	return `{"id":"re_1","object":"refund","amount":500,"currency":"usd","payment_intent":"pi_1","status":"` + status + `","metadata":{"ref":"261228000000001"}}`
}

func TestRefund(t *testing.T) {
	r := gateway.RefundRequest{Ref: "261228000000001", PaymentRef: ref, ProviderTxnID: "pi_1", Amount: 500, Paid: 1999, Currency: "USD"}
	sent := map[string]url.Values{}
	res, err := routes(sent, map[string]string{"POST /refunds": refundJSON("succeeded")}).Refund(t.Context(), cfg, r)
	if f := sent["POST /refunds"]; err != nil || res.Status != gateway.StatusPaid || res.ProviderRefundID != "re_1" ||
		f.Get("payment_intent") != "pi_1" || f.Get("amount") != "500" || f.Get("metadata[ref]") != r.Ref {
		t.Fatal(res, err, sent)
	}
	var idem string
	NewWith(false, fake(func(q *http.Request) (int, string) {
		idem = q.Header.Get("Idempotency-Key")
		return 200, refundJSON("pending")
	})).Refund(t.Context(), cfg, r)
	if idem != "refund-"+r.Ref {
		t.Error("thiếu khoá chống trùng", idem)
	}
	for status, want := range map[string]gateway.Status{"pending": gateway.StatusPending, "requires_action": gateway.StatusPending, "failed": gateway.StatusFailed, "canceled": gateway.StatusFailed, "la": ""} {
		if res, err := answer(200, refundJSON(status)).Refund(t.Context(), cfg, r); (err != nil) != (want == "") || res.Status != want {
			t.Error(status, res, err)
		}
	}
	_, err = routes(sent, map[string]string{"POST /refunds": `400|{"error":{"type":"invalid_request_error","code":"charge_already_refunded"}}`}).Refund(t.Context(), cfg, r)
	if e, ok := errors.AsType[*gateway.Rejection](err); !ok || e.Code != "charge_already_refunded" {
		t.Error(err)
	}
	for name, p := range map[string]*Provider{"HTTP 500": answer(500, "{}"), "số tiền khác": answer(200, strings.Replace(refundJSON("succeeded"), "500", "1", 1)),
		"khoản khác": answer(200, strings.Replace(refundJSON("succeeded"), "pi_1", "pi_2", 1))} {
		_, err := p.Refund(t.Context(), cfg, r)
		if _, rejected := errors.AsType[*gateway.Rejection](err); err == nil || rejected {
			t.Error(name, "phải là chưa rõ kết quả", err)
		}
	}

	list := func(items, more string) string {
		return `{"object":"list","has_more":` + more + `,"data":[` + items + `]}`
	}
	other := strings.Replace(refundJSON("succeeded"), r.Ref, "khac", 1)
	if res, err := routes(sent, map[string]string{"GET /refunds": list(other+","+refundJSON("succeeded"), "false")}).QueryRefund(t.Context(), cfg, r); err != nil || res.Status != gateway.StatusPaid || sent["GET /refunds"].Get("payment_intent") != "pi_1" {
		t.Error(res, err, sent)
	}
	if res, err := answer(200, list(other, "false")).QueryRefund(t.Context(), cfg, r); err != nil || res.Status != gateway.StatusNotFound {
		t.Error(res, err)
	}
	if _, err := answer(200, list(other, "true")).QueryRefund(t.Context(), cfg, r); err == nil {
		t.Error("chưa xem hết danh sách mà đã kết luận là không có")
	}
	r.ProviderRefundID = "re_1"
	if res, err := routes(sent, map[string]string{"GET /refunds/re_1": refundJSON("failed")}).QueryRefund(t.Context(), cfg, r); err != nil || res.Status != gateway.StatusFailed {
		t.Error(res, err)
	}
}
