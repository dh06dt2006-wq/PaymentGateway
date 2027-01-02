package paypal

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	refundRef = "270103000000001"
	refundID  = "1JU08902781691411"
	doRefund  = "POST /v2/payments/captures/" + txnID + "/refund"
	getRefund = "GET /v2/payments/refunds/" + refundID
	getTxn    = "GET /v2/payments/captures/" + txnID
	disputes  = "GET /v1/customer/disputes?disputed_transaction_id=" + txnID + "&page_size=50"
)

func refundBody(status, custom string) string {
	return fmt.Sprintf(`{"id":%q,"status":%q,"custom_id":%q,"amount":{"currency_code":"USD","value":"5.00"}}`, refundID, status, custom)
}

func TestRefund(t *testing.T) {
	req := gateway.RefundRequest{Ref: refundRef, PaymentRef: ref, ProviderTxnID: txnID, Amount: 500, Currency: "USD"}
	for status, want := range map[string]gateway.Status{"COMPLETED": gateway.StatusPaid, "PENDING": gateway.StatusPending, "FAILED": gateway.StatusFailed, "CANCELLED": gateway.StatusFailed} {
		p, f := sandbox(t, one(doRefund, 201, refundBody(status, refundRef)))
		if r, err := p.Refund(t.Context(), cfg, req); err != nil || r != (gateway.RefundResult{Status: want, ProviderRefundID: refundID, RawCode: status}) {
			t.Error(r, err)
		}
		if f.sent[0].Header.Get("PayPal-Request-Id") != "refund-"+refundRef || !strings.Contains(f.bodies[0], `"value":"5.00"`) || !strings.Contains(f.bodies[0], refundRef) {
			t.Error(f.bodies[0])
		}
	}
	for _, body := range []string{refundBody("LẠ", refundRef), refundBody("COMPLETED", "khác"), strings.Replace(refundBody("COMPLETED", refundRef), "5.00", "6.00", 1), "{}", "x"} {
		p, _ := sandbox(t, one(doRefund, 201, body))
		if r, err := p.Refund(t.Context(), cfg, req); err == nil || code(err) != "" {
			t.Error("chưa rõ kết quả thì không được coi là từ chối", body, r, err)
		}
	}
	p, _ := sandbox(t, one(doRefund, 422, refusal("REFUND_NOT_ALLOWED_AFTER_180_DAYS")))
	if _, err := p.Refund(t.Context(), cfg, req); code(err) != "REFUND_NOT_ALLOWED_AFTER_180_DAYS" {
		t.Error(err)
	}
	bad := req
	bad.ProviderTxnID = "x"
	if _, err := p.Refund(t.Context(), cfg, bad); code(err) != "no_capture" {
		t.Error(err)
	}
	if _, err := p.QueryRefund(t.Context(), cfg, bad); err == nil {
		t.Error("không có mã khoản thu")
	}

	known := req
	known.ProviderRefundID = refundID
	p, _ = sandbox(t, one(getRefund, 200, refundBody("COMPLETED", "")))
	if r, err := p.QueryRefund(t.Context(), cfg, known); err != nil || r.Status != gateway.StatusPaid {
		t.Error(r, err)
	}
	p, _ = sandbox(t, one(getRefund, 500, ""))
	if _, err := p.QueryRefund(t.Context(), cfg, known); err == nil {
		t.Error("máy chủ lỗi")
	}
	// Mất phản hồi lúc tạo: tìm theo mã của hệ thống trong đơn.
	lost := func(refunds string) *Provider {
		p, _ := sandbox(t, map[string][]answer{getTxn: {{200, captureBody("PARTIALLY_REFUNDED")}}, getOrder: {{200, orderBody("COMPLETED", captureBody("PARTIALLY_REFUNDED"), refunds)}}})
		return p
	}
	if r, err := lost(refundBody("COMPLETED", "khác")+","+refundBody("PENDING", refundRef)).QueryRefund(t.Context(), cfg, req); err != nil || r.Status != gateway.StatusPending {
		t.Error(r, err)
	}
	if r, err := lost(refundBody("COMPLETED", "khác")).QueryRefund(t.Context(), cfg, req); err != nil || r.Status != gateway.StatusNotFound {
		t.Error(r, err)
	}
	p, _ = sandbox(t, one(getTxn, 500, ""))
	if _, err := p.QueryRefund(t.Context(), cfg, req); err == nil {
		t.Error("máy chủ lỗi")
	}
}

func TestReversals(t *testing.T) {
	req := gateway.ReversalRequest{Ref: ref, ProviderTxnID: txnID, Currency: "USD"}
	setup := func(refunds string, list answer, detail ...answer) map[string][]answer {
		m := map[string][]answer{getTxn: {{200, captureBody("REFUNDED")}}, getOrder: {{200, orderBody("COMPLETED", captureBody("REFUNDED"), refunds)}}, disputes: {list}}
		if detail != nil {
			m["GET /v1/customer/disputes/PP-D-4012"] = detail
		}
		return m
	}
	none := answer{200, `{"items":[]}`}
	p, _ := sandbox(t, setup(refundBody("COMPLETED", refundRef), none))
	if v, err := p.Reversals(t.Context(), cfg, req); err != nil || len(v.Disputes) != 0 || len(v.Refunds) != 1 || v.Refunds[0] != (gateway.SeenRefund{ID: refundID, Ref: refundRef, Amount: 500, Status: gateway.StatusPaid, RawCode: "COMPLETED"}) {
		t.Error(v, err)
	}
	for _, body := range []string{refundBody("LẠ", ""), strings.Replace(refundBody("COMPLETED", ""), "5.00", "0.00", 1)} {
		p, _ = sandbox(t, setup(body, none))
		if v, err := p.Reversals(t.Context(), cfg, req); err == nil {
			t.Error(body, v)
		}
	}
	p, _ = sandbox(t, setup(refundBody("COMPLETED", ""), answer{403, `{"name":"NOT_AUTHORIZED","message":"m"}`}))
	if v, err := p.Reversals(t.Context(), cfg, req); code(err) != "NOT_AUTHORIZED" || len(v.Refunds) != 1 {
		t.Error("thiếu quyền đọc khiếu nại không được làm mất tin hoàn tiền", v, err)
	}

	item := func(status, stage string) string {
		return fmt.Sprintf(`{"dispute_id":"PP-D-4012","status":%q,"dispute_life_cycle_stage":%q,"reason":"UNAUTHORISED","dispute_amount":{"currency_code":"USD","value":"12.05"},"seller_response_due_date":"2027-01-20T00:00:00.000Z"}`, status, stage)
	}
	see := func(i string, detail ...answer) (gateway.Dispute, error) {
		p, _ := sandbox(t, setup("", answer{200, `{"items":[` + i + `]}`}, detail...))
		v, err := p.Reversals(t.Context(), cfg, req)
		if len(v.Disputes) != 1 {
			return gateway.Dispute{}, err
		}
		return v.Disputes[0], err
	}
	for stage, want := range map[string]gateway.DisputeStatus{"INQUIRY": gateway.DisputeInquiry, "CHARGEBACK": gateway.DisputeOpen} {
		if d, err := see(item("WAITING_FOR_SELLER_RESPONSE", stage)); err != nil || d != (gateway.Dispute{ID: "PP-D-4012", Status: want, Amount: 1205, Currency: "USD", Reason: "UNAUTHORISED", RespondBy: time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC)}) {
			t.Error(d, err)
		}
	}
	for outcome, want := range map[string]gateway.DisputeStatus{"RESOLVED_BUYER_FAVOUR": gateway.DisputeLost, "ACCEPTED": gateway.DisputeLost, "RESOLVED_SELLER_FAVOUR": gateway.DisputeWon, "RESOLVED_WITH_PAYOUT": gateway.DisputeWon,
		"DENIED": gateway.DisputeWon, "CANCELED_BY_BUYER": gateway.DisputeWon, "NONE": gateway.DisputeClosed, "LẠ": gateway.DisputeOpen} {
		detail := `{"dispute_id":"PP-D-4012","status":"RESOLVED","dispute_outcome":{"outcome_code":"` + outcome + `","amount_refunded":{"currency_code":"USD","value":"3.00"}}}`
		amount := int64(1205)
		if want == gateway.DisputeLost {
			amount = 300 // chỉ mất phần đã trả cho khách
		}
		if d, err := see(item("RESOLVED", "CHARGEBACK"), answer{200, detail}); err != nil || d.Status != want || d.Amount != amount {
			t.Error(outcome, d, err)
		}
	}
	if d, err := see(item("RESOLVED", ""), answer{500, ""}); err == nil {
		t.Error("không hỏi được kết luận", d)
	}
	if d, err := see(item("RESOLVED", ""), answer{200, `{"dispute_id":"PP-D-1"}`}); err == nil {
		t.Error("khiếu nại khác", d)
	}
	if d, err := see(strings.Replace(item("OPEN", ""), "12.05", "x", 1)); err == nil {
		t.Error("số tiền hỏng", d)
	}
}
