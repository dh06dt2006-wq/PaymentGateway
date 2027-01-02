package sepay

import (
	"context"
	"errors"
	"net/http"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var (
	_ gateway.Refunder       = (*Provider)(nil)
	_ gateway.ReversalReader = (*Provider)(nil)
)

func reject(code, msg string) error { return &gateway.Rejection{Code: code, Message: msg} }

// Refund: SePay chỉ có API huỷ trọn một giao dịch thẻ trước giờ quyết toán. Chuyển khoản, hoàn một phần và thẻ đã quyết
// toán phải làm ở nơi khác rồi ghi lại.
func (p *Provider) Refund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if r.Amount != r.Paid || r.RefundedBefore != 0 {
		return gateway.RefundResult{}, reject("partial", "SePay chỉ huỷ được trọn giao dịch thẻ, không hoàn một phần")
	}
	o, err := p.order(ctx, cfg, r.PaymentRef)
	if err != nil { // mới chỉ đọc đơn, chắc chắn chưa hoàn
		return gateway.RefundResult{}, reject("unavailable", "không đọc được đơn ở SePay: "+err.Error())
	}
	if in, back := o.sum(); o.Status != "CAPTURED" || in != r.Paid || back != 0 {
		return gateway.RefundResult{}, reject("status", "đơn ở SePay không còn ở trạng thái huỷ được")
	}
	for _, t := range o.Transactions {
		if t.Type == "PAYMENT" && t.Status == "APPROVED" && t.Method != "CARD" {
			return gateway.RefundResult{}, reject("method", "SePay không hoàn được khoản chuyển khoản. Hãy tự chuyển khoản lại cho khách rồi ghi lại")
		}
	}
	var out struct{}
	if err := p.call(ctx, cfg, http.MethodPost, "/v1/order/voidTransaction", map[string]string{"order_invoice_number": r.PaymentRef}, &out); err != nil {
		return gateway.RefundResult{}, err
	}
	return gateway.RefundResult{Status: gateway.StatusPaid, RawCode: "VOID"}, nil
}

func (p *Provider) QueryRefund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	o, err := p.order(ctx, cfg, r.PaymentRef)
	if err != nil {
		return gateway.RefundResult{}, err
	}
	for _, t := range o.Transactions {
		if t.Type == "VOID" && int64(t.Amount) == r.Amount && status[t.Status] != "" {
			return gateway.RefundResult{Status: status[t.Status], ProviderRefundID: t.ID, RawCode: t.Status}, nil
		}
	}
	return gateway.RefundResult{Status: gateway.StatusNotFound, RawCode: o.Status}, nil
}

var status = map[string]gateway.Status{"APPROVED": gateway.StatusPaid, "PENDING": gateway.StatusPending, "DECLINED": gateway.StatusFailed}

// Reversals: SePay không gắn mã của mình vào lần huỷ, nhưng mỗi đơn chỉ huỷ được một lần và luôn trọn số tiền (Whole).
func (p *Provider) Reversals(ctx context.Context, cfg gateway.Config, r gateway.ReversalRequest) (out gateway.Reversals, err error) {
	o, err := p.order(ctx, cfg, r.Ref)
	if err != nil {
		return out, err
	}
	for _, t := range o.Transactions {
		if t.Type != "VOID" && t.Type != "REFUND" {
			continue
		}
		if status[t.Status] == "" || t.Amount <= 0 {
			return gateway.Reversals{}, errors.New("SePay trả trạng thái hoàn lạ: " + t.Status)
		}
		out.Refunds = append(out.Refunds, gateway.SeenRefund{ID: t.ID, Amount: int64(t.Amount), Status: status[t.Status], RawCode: t.Status, Whole: t.Type == "VOID"})
	}
	return out, nil
}
