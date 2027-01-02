package momo

import (
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

// Mất kết nối hay cấu hình sai đều phải báo lỗi; riêng hoàn tiền, chỉ lỗi trước khi gửi mới được coi là chắc chắn chưa hoàn.
func TestFailures(t *testing.T) {
	ctx, down := t.Context(), answer(0, "")
	refund := gateway.RefundRequest{Ref: "261228000000001", PaymentRef: ref, ProviderTxnID: "4088878653", Amount: 1}
	prod := New(true) // cấu hình đang trỏ vào môi trường thử
	for _, p := range []*Provider{down, prod} {
		_, e1 := p.CreatePayment(ctx, cfg, req)
		_, e2 := p.Query(ctx, cfg, gateway.QueryRequest{Ref: ref})
		_, e3 := p.Refund(ctx, cfg, refund)
		_, e4 := p.QueryRefund(ctx, cfg, refund)
		for i, err := range []error{e1, e2, e3, e4} {
			if want := map[bool]string{true: "APP_ENV", false: "mất kết nối"}[p == prod]; err == nil || !strings.Contains(err.Error(), want) {
				t.Error(i, err)
			}
			if _, rejected := err.(*gateway.Rejection); rejected != (p == prod && i == 2) {
				t.Error(i, "xếp loại sai", err)
			}
		}
	}
	refund.ProviderTxnID = "x"
	if _, err := down.Refund(ctx, cfg, refund); err == nil || strings.Contains(err.Error(), "mất kết nối") {
		t.Error("mã giao dịch lạ thì không được gửi", err)
	}
	if _, _, err := down.call(ctx, cfg, "x", func() {}); err == nil {
		t.Error("nội dung không ghi ra JSON được")
	}
	if _, _, err := down.call(nil, cfg, "x", nil); err == nil { //nolint:staticcheck
		t.Error("thiếu ctx")
	}
	if transID("0") != "" {
		t.Error("0 là chưa có giao dịch")
	}
	for o, want := range map[gateway.Outcome]int{gateway.OutcomeOK: 204, gateway.OutcomeAmountMismatch: 204, gateway.OutcomeError: 500, gateway.OutcomeBadRequest: 400,
		gateway.OutcomeInvalidSignature: 401, gateway.OutcomeNotFound: 404} {
		if got := down.WebhookReply(o).Status; got != want {
			t.Error(o, got)
		}
	}
}
