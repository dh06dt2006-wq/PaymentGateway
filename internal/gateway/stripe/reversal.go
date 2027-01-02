package stripe

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.ReversalReader = (*Provider)(nil)

// reversalEvents: https://docs.stripe.com/api/events/types. Nội dung sự kiện chỉ dùng để biết phải hỏi lại khoản nào,
// vì các sự kiện có thể tới sai thứ tự.
var reversalEvents = map[string]bool{
	"refund.created": true, "refund.updated": true, "refund.failed": true,
	"charge.dispute.created": true, "charge.dispute.updated": true, "charge.dispute.closed": true,
	"charge.dispute.funds_withdrawn": true, "charge.dispute.funds_reinstated": true,
}

type list[T any] struct {
	Object  string
	Data    []T
	HasMore bool `json:"has_more"`
}

func (l list[T]) check() error {
	if l.Object != "list" || l.HasMore { // quá 100 lần hoàn cho một khoản: không đoán phần còn lại
		return errInvalidBody
	}
	return nil
}

type dispute struct {
	ID            string
	Object        string
	Amount        int64
	Currency      string
	PaymentIntent string `json:"payment_intent"`
	Reason        string
	Status        string
	Evidence      struct {
		DueBy int64 `json:"due_by"`
	} `json:"evidence_details"`
}

func (d dispute) status() gateway.DisputeStatus {
	switch d.Status {
	case "warning_needs_response", "warning_under_review":
		return gateway.DisputeInquiry
	case "warning_closed", "prevented":
		return gateway.DisputeClosed
	case "won":
		return gateway.DisputeWon
	case "lost":
		return gateway.DisputeLost
	}
	return gateway.DisputeOpen // gồm cả trạng thái lạ: thà chặn hoàn tiền còn hơn hoàn một khoản đang bị rút
}

func (p *Provider) Reversals(ctx context.Context, cfg gateway.Config, r gateway.ReversalRequest) (gateway.Reversals, error) {
	if !intentRE.MatchString(r.ProviderTxnID) {
		return gateway.Reversals{}, errors.New("giao dịch không có mã PaymentIntent")
	}
	refunds, err := p.reversedRefunds(ctx, cfg, r)
	disputes, derr := p.disputes(ctx, cfg, r)
	return gateway.Reversals{Refunds: refunds, Disputes: disputes}, errors.Join(err, derr)
}

func (p *Provider) reversedRefunds(ctx context.Context, cfg gateway.Config, r gateway.ReversalRequest) (out []gateway.SeenRefund, err error) {
	var l list[refund]
	if err := p.call(ctx, cfg, http.MethodGet, "/refunds", "", url.Values{"payment_intent": {r.ProviderTxnID}, "limit": {"100"}}, &l); err != nil {
		return nil, err
	}
	if err := l.check(); err != nil {
		return nil, err
	}
	for _, f := range l.Data {
		res, err := f.result(gateway.RefundRequest{Ref: f.Metadata["ref"], ProviderTxnID: r.ProviderTxnID, Amount: f.Amount, Currency: r.Currency})
		if err != nil || f.Amount <= 0 {
			return nil, errInvalidBody
		}
		out = append(out, gateway.SeenRefund{ID: f.ID, Ref: f.Metadata["ref"], Amount: f.Amount, Status: res.Status, RawCode: res.RawCode})
	}
	return out, nil
}

func (p *Provider) disputes(ctx context.Context, cfg gateway.Config, r gateway.ReversalRequest) (out []gateway.Dispute, err error) {
	var l list[dispute]
	if err := p.call(ctx, cfg, http.MethodGet, "/disputes", "", url.Values{"payment_intent": {r.ProviderTxnID}, "limit": {"100"}}, &l); err != nil {
		return nil, err
	}
	if err := l.check(); err != nil {
		return nil, err
	}
	for _, d := range l.Data {
		if d.Object != "dispute" || d.ID == "" || d.PaymentIntent != r.ProviderTxnID || d.Amount <= 0 {
			return nil, errInvalidBody
		}
		g := gateway.Dispute{ID: d.ID, Status: d.status(), Amount: d.Amount, Currency: strings.ToUpper(d.Currency), Reason: d.Reason}
		if d.Evidence.DueBy > 0 {
			g.RespondBy = time.Unix(d.Evidence.DueBy, 0)
		}
		out = append(out, g)
	}
	return out, nil
}
