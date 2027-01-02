package sepay

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var refund = gateway.RefundRequest{Ref: "270102000000009", PaymentRef: ref, ProviderTxnID: "PAY1", Amount: 100000, Paid: 100000, Currency: "VND"}

// shop trả đơn cho GET và voidCode/voidBody cho lệnh huỷ; đếm số lần huỷ.
func shop(order string, voidCode int, voidBody string, voids *int) *Provider {
	return NewWith(false, fake(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return reply(200, order), nil
		}
		b, _ := io.ReadAll(r.Body)
		if r.URL.String() != testURL+"/v1/order/voidTransaction" || string(b) != `{"order_invoice_number":"`+ref+`"}` {
			return reply(400, `{"message":"sai yêu cầu"}`), nil
		}
		*voids++
		return reply(voidCode, voidBody), nil
	}))
}

func TestRefund(t *testing.T) {
	var voids int
	if r, err := shop(detail("CAPTURED", card), 200, `{"message":"Đã hủy giao dịch thành công"}`, &voids).Refund(t.Context(), cfg, refund); err != nil || r.Status != gateway.StatusPaid || voids != 1 {
		t.Fatal(r, err, voids)
	}
	if _, err := shop(detail("CAPTURED", card), 422, `{"message":"Đã quá giờ quyết toán"}`, &voids).Refund(t.Context(), cfg, refund); !rejected(err, "422") || !strings.Contains(err.Error(), "quyết toán") {
		t.Error(err)
	}
	if _, err := shop(detail("CAPTURED", card), 502, "", &voids).Refund(t.Context(), cfg, refund); err == nil || rejected(err, "502") {
		t.Error("mất câu trả lời thì chưa được kết luận là không hoàn", err)
	}
	voids = 0
	part, later := refund, refund
	part.Amount, later.RefundedBefore = 1, 1
	for name, c := range map[string]struct {
		code, order string
		req         gateway.RefundRequest
	}{"một phần": {"partial", detail("CAPTURED", card), part}, "đã hoàn bớt": {"partial", detail("CAPTURED", card), later}, "chuyển khoản": {"method", detail("CAPTURED", bank), refund},
		"đã huỷ": {"status", detail("CANCELLED", card, void), refund}, "không đọc được": {"unavailable", "x", refund}} {
		if _, err := shop(c.order, 200, `{}`, &voids).Refund(t.Context(), cfg, c.req); !rejected(err, c.code) || voids != 0 {
			t.Error(name, err, voids)
		}
	}
}

func TestQueryRefund(t *testing.T) {
	for body, want := range map[string]gateway.RefundResult{
		detail("CANCELLED", card, void):                                          {Status: gateway.StatusPaid, ProviderRefundID: "t2", RawCode: "APPROVED"},
		detail("CAPTURED", card, tx("t2", "CARD", "VOID", "PENDING", 100000)):    {Status: gateway.StatusPending, ProviderRefundID: "t2", RawCode: "PENDING"},
		detail("CAPTURED", card, tx("t2", "CARD", "VOID", "DECLINED", 100000)):   {Status: gateway.StatusFailed, ProviderRefundID: "t2", RawCode: "DECLINED"},
		detail("CAPTURED", card, tx("t2", "CARD", "VOID", "TRANG_THAI", 100000)): {Status: gateway.StatusNotFound, RawCode: "CAPTURED"},
		detail("CAPTURED", card, tx("t2", "CARD", "REFUND", "APPROVED", 100000)): {Status: gateway.StatusNotFound, RawCode: "CAPTURED"},
	} {
		if r, err := answer(200, body).QueryRefund(t.Context(), cfg, refund); err != nil || r != want {
			t.Error(r, want, err)
		}
	}
	if _, err := answer(500, "").QueryRefund(t.Context(), cfg, refund); err == nil {
		t.Error("lỗi không được thành kết quả")
	}
}

func TestReversals(t *testing.T) {
	r := gateway.ReversalRequest{Ref: ref}
	got, err := answer(200, detail("CANCELLED", card, void, tx("t3", "CARD", "REFUND", "PENDING", 5))).Reversals(t.Context(), cfg, r)
	if err != nil || len(got.Refunds) != 2 || got.Refunds[0] != (gateway.SeenRefund{ID: "t2", Amount: 100000, Status: gateway.StatusPaid, RawCode: "APPROVED", Whole: true}) || got.Refunds[1].Whole || got.Refunds[1].Status != gateway.StatusPending {
		t.Fatal(got, err)
	}
	for _, body := range []string{detail("CAPTURED", tx("t2", "CARD", "VOID", "LA", 5)), detail("CAPTURED", tx("t2", "CARD", "VOID", "APPROVED", 0)), "x"} {
		if got, err := answer(200, body).Reversals(t.Context(), cfg, r); err == nil || errors.Is(err, gateway.ErrReversed) || got.Refunds != nil {
			t.Error(got, err)
		}
	}
}
