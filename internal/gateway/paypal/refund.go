package paypal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var (
	_ gateway.Refunder       = (*Provider)(nil)
	_ gateway.ReversalReader = (*Provider)(nil)
)

type refund struct {
	ID       string
	Status   string
	Amount   money
	CustomID string                  `json:"custom_id"`
	Details  struct{ Reason string } `json:"status_details"`
}

func (f refund) status() (gateway.Status, error) {
	switch f.Status {
	case "COMPLETED":
		return gateway.StatusPaid, nil
	case "PENDING":
		return gateway.StatusPending, nil
	case "FAILED", "CANCELLED":
		return gateway.StatusFailed, nil
	}
	return "", fmt.Errorf("PayPal trả trạng thái hoàn tiền lạ: %q", f.Status)
}

func (f refund) result(r gateway.RefundRequest) (gateway.RefundResult, error) {
	st, err := f.status()
	n, merr := f.Amount.cents()
	if err != nil || merr != nil || !idRE.MatchString(f.ID) || n != r.Amount || (f.CustomID != r.Ref && f.ID != r.ProviderRefundID) {
		return gateway.RefundResult{}, errors.Join(errors.New("PayPal trả lần hoàn tiền không khớp yêu cầu"), err, merr)
	}
	return gateway.RefundResult{Status: st, ProviderRefundID: f.ID, RawCode: f.Status}, nil
}

func (p *Provider) Refund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if !idRE.MatchString(r.ProviderTxnID) {
		return gateway.RefundResult{}, &gateway.Rejection{Code: "no_capture", Message: "giao dịch không có mã khoản thu của PayPal"}
	}
	var f refund
	if err := p.call(ctx, cfg, http.MethodPost, "/v2/payments/captures/"+r.ProviderTxnID+"/refund", "refund-"+r.Ref,
		map[string]any{"amount": toMoney(r.Amount, r.Currency), "custom_id": r.Ref}, &f); err != nil {
		return gateway.RefundResult{}, err
	}
	return f.result(r)
}

// QueryRefund: mất phản hồi lúc tạo thì chưa có mã, phải tìm trong các lần hoàn của đúng đơn đó.
func (p *Provider) QueryRefund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if idRE.MatchString(r.ProviderRefundID) {
		var f refund
		if err := p.call(ctx, cfg, http.MethodGet, "/v2/payments/refunds/"+r.ProviderRefundID, "", nil, &f); err != nil {
			return gateway.RefundResult{}, err
		}
		return f.result(r)
	}
	o, err := p.orderOf(ctx, cfg, r.ProviderTxnID)
	if err != nil {
		return gateway.RefundResult{}, err
	}
	for _, f := range o.Units[0].Payments.Refunds {
		if f.CustomID == r.Ref {
			return f.result(r)
		}
	}
	return gateway.RefundResult{Status: gateway.StatusNotFound, RawCode: "not_found"}, nil
}

// orderOf tìm đơn của một khoản thu: PayPal không có lệnh liệt kê lần hoàn theo khoản thu, nhưng đơn có ghi.
func (p *Provider) orderOf(ctx context.Context, cfg gateway.Config, captureID string) (order, error) {
	if !idRE.MatchString(captureID) {
		return order{}, errors.New("giao dịch không có mã khoản thu của PayPal")
	}
	var c capture
	if err := p.call(ctx, cfg, http.MethodGet, "/v2/payments/captures/"+captureID, "", nil, &c); err != nil {
		return order{}, err
	}
	return p.order(ctx, cfg, c.Related.IDs.OrderID)
}

func (p *Provider) Reversals(ctx context.Context, cfg gateway.Config, r gateway.ReversalRequest) (v gateway.Reversals, err error) {
	o, err := p.orderOf(ctx, cfg, r.ProviderTxnID)
	if err == nil {
		for _, f := range o.Units[0].Payments.Refunds {
			st, serr := f.status()
			n, merr := f.Amount.cents()
			if serr != nil || merr != nil || n == 0 || !idRE.MatchString(f.ID) {
				err = errors.Join(errors.New("PayPal trả lần hoàn tiền không đọc được"), serr, merr)
				break
			}
			v.Refunds = append(v.Refunds, gateway.SeenRefund{ID: f.ID, Ref: f.CustomID, Amount: n, Status: st, RawCode: f.Status})
		}
	}
	var derr error
	v.Disputes, derr = p.disputes(ctx, cfg, r.ProviderTxnID)
	return v, errors.Join(err, derr)
}

type dispute struct {
	ID      string `json:"dispute_id"`
	Status  string
	Stage   string `json:"dispute_life_cycle_stage"`
	Reason  string
	Amount  money     `json:"dispute_amount"`
	Due     time.Time `json:"seller_response_due_date"`
	Outcome struct {
		Code     string `json:"outcome_code"`
		Refunded *money `json:"amount_refunded"`
	} `json:"dispute_outcome"`
}

func (d dispute) status() gateway.DisputeStatus {
	switch {
	case d.Status != "RESOLVED" && d.Stage == "INQUIRY":
		return gateway.DisputeInquiry
	case d.Status != "RESOLVED":
		return gateway.DisputeOpen
	}
	switch d.Outcome.Code {
	case "RESOLVED_BUYER_FAVOUR", "ACCEPTED":
		return gateway.DisputeLost
	case "RESOLVED_SELLER_FAVOUR", "DENIED", "CANCELED_BY_BUYER", "RESOLVED_WITH_PAYOUT": // PayPal tự trả cho khách
		return gateway.DisputeWon
	case "NONE":
		return gateway.DisputeClosed
	}
	return gateway.DisputeOpen // mã lạ: thà chặn hoàn tiền còn hơn hoàn một khoản đã bị rút
}

func (p *Provider) disputes(ctx context.Context, cfg gateway.Config, captureID string) (out []gateway.Dispute, err error) {
	var l struct{ Items []dispute }
	q := url.Values{"disputed_transaction_id": {captureID}, "page_size": {"50"}}
	if err := p.call(ctx, cfg, http.MethodGet, "/v1/customer/disputes?"+q.Encode(), "", nil, &l); err != nil {
		return nil, err
	}
	for _, d := range l.Items {
		if d.Status == "RESOLVED" { // danh sách không có kết luận
			id := d.ID
			if err := p.call(ctx, cfg, http.MethodGet, "/v1/customer/disputes/"+url.PathEscape(id), "", nil, &d); err != nil {
				return out, err
			}
			if d.ID != id {
				return out, errors.New("PayPal trả khiếu nại khác với khiếu nại đã hỏi")
			}
		}
		g := gateway.Dispute{ID: d.ID, Status: d.status(), Currency: d.Amount.Currency, Reason: d.Reason, RespondBy: d.Due}
		m := d.Amount
		if g.Status == gateway.DisputeLost && d.Outcome.Refunded != nil {
			m = *d.Outcome.Refunded
		}
		if g.Amount, err = m.cents(); err != nil || g.Amount == 0 || d.ID == "" {
			return out, errors.Join(errors.New("PayPal trả khiếu nại không đọc được"), err)
		}
		out = append(out, g)
	}
	return out, nil
}
