package mock

import (
	"context"
	"errors"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.Refunder = (*Provider)(nil)

// RefundMode là cách cổng giả lập trả lời các lần hoàn tiếp theo.
type RefundMode string

const (
	RefundOK      RefundMode = ""
	RefundReject  RefundMode = "reject"  // từ chối ngay
	RefundPending RefundMode = "pending" // nhận nhưng chưa xong; FinishRefund để kết thúc
	RefundTimeout RefundMode = "timeout" // đã hoàn nhưng mất phản hồi
	RefundLost    RefundMode = "lost"    // yêu cầu không tới được cổng
)

// SetRefund đặt cách trả lời, cho test.
func (p *Provider) SetRefund(m RefundMode) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refundMode = m
}

// FinishRefund kết thúc các lần hoàn đang chờ.
func (p *Provider) FinishRefund(s gateway.Status) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ref, v := range p.refunds {
		if v == gateway.StatusPending {
			p.refunds[ref] = s
		}
	}
}

func (p *Provider) Refund(_ context.Context, _ gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Refunds++
	if _, again := p.refunds[r.Ref]; again {
		return gateway.RefundResult{}, errors.New("cổng giả lập: lần hoàn này đã được gửi")
	}
	if p.refunds == nil {
		p.refunds = map[string]gateway.Status{}
	}
	switch p.refundMode {
	case RefundReject:
		return gateway.RefundResult{}, &gateway.Rejection{Code: "refused", Message: "cổng giả lập từ chối"}
	case RefundLost:
		return gateway.RefundResult{}, errors.New("cổng giả lập: không kết nối được")
	case RefundPending:
		p.refunds[r.Ref] = gateway.StatusPending
	default:
		p.refunds[r.Ref] = gateway.StatusPaid
	}
	if p.refundMode == RefundTimeout {
		return gateway.RefundResult{}, errors.New("cổng giả lập: hết giờ chờ")
	}
	return gateway.RefundResult{Status: p.refunds[r.Ref], ProviderRefundID: "MOCKREFUND-" + r.Ref, RawCode: "ok"}, nil
}

func (p *Provider) QueryRefund(_ context.Context, _ gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.refunds[r.Ref]
	if !ok {
		return gateway.RefundResult{Status: gateway.StatusNotFound, RawCode: "not_found"}, nil
	}
	return gateway.RefundResult{Status: s, ProviderRefundID: "MOCKREFUND-" + r.Ref, RawCode: string(s)}, nil
}
