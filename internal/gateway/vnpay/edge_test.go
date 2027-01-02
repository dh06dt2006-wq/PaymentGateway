package vnpay

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

type fake func(*http.Request) (*http.Response, error)

func (f fake) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Các hàm công khai kiểm tra cấu hình trước khi gửi, và gửi đúng tới địa chỉ đã khai báo.
func TestPublicCalls(t *testing.T) {
	ctx, cfg := t.Context(), config(apiURL)
	refund := refundReq
	refund.ProviderRefundID = "14500001"
	q := gateway.QueryRequest{Ref: ref, CreatedAt: created}
	var body, asked string
	p := NewWith(false, fake(func(r *http.Request) (*http.Response, error) {
		asked = r.URL.String()
		if body == "" {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	body = sdkQuery
	if r, err := p.Query(ctx, cfg, q); err != nil || r.Amount != 100000 || asked != apiURL {
		t.Error(r, err, asked)
	}
	body = refundAnswer(nil)
	if r, err := p.Refund(ctx, cfg, refund); err != nil || r.ProviderRefundID != "14500001" {
		t.Error(r, err)
	}
	body = refundAnswer(func(m map[string]string) { m["vnp_Command"], m["vnp_TransactionStatus"] = "querydr", "00" })
	if r, err := p.QueryRefund(ctx, cfg, refund); err != nil || r.Status != gateway.StatusPaid {
		t.Error(r, err)
	}

	body = ""
	sandbox := New(true) // cấu hình đang trỏ vào sandbox
	for _, p := range []*Provider{p, sandbox} {
		_, e1 := p.Query(ctx, cfg, q)
		_, e2 := p.Refund(ctx, cfg, refund)
		_, e3 := p.QueryRefund(ctx, cfg, refund)
		for i, err := range []error{e1, e2, e3} {
			if _, rejected := err.(*gateway.Rejection); err == nil || rejected != (p == sandbox && i == 1) {
				t.Error(i, err)
			}
		}
	}
	if _, err := sandbox.CreatePayment(ctx, cfg, gateway.PaymentRequest{}); err == nil {
		t.Error("production nhận sandbox")
	}
	if _, err := p.CreatePayment(ctx, cfg, gateway.PaymentRequest{Amount: maxAmount + 1}); err == nil {
		t.Error("vượt giới hạn")
	}
	if _, err := p.call(nil, cfg, nil); err == nil { //nolint:staticcheck
		t.Error("thiếu ctx")
	}
}

func TestOddAnswers(t *testing.T) {
	ask := func(edit func(map[string]string)) error {
		body := refundAnswer(func(m map[string]string) {
			m["vnp_Command"], m["vnp_TransactionType"], m["vnp_TransactionStatus"] = "querydr", "01", "00"
			edit(m)
		})
		_, err := New(false).query(t.Context(), serve(t, body, nil), gateway.QueryRequest{Ref: ref, CreatedAt: created}, "REQ1", created)
		return err
	}
	if err := ask(func(map[string]string) {}); err != nil {
		t.Error(err)
	}
	for want, edit := range map[string]func(map[string]string){
		"loại 09": func(m map[string]string) { m["vnp_TransactionType"] = "09" }, "số tiền": func(m map[string]string) { m["vnp_Amount"] = "1x" },
	} {
		if err := ask(edit); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(want, err)
		}
	}
}
