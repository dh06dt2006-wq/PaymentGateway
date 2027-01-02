package mock

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.ReversalReader = (*Provider)(nil)

type reversals struct {
	refunds  []gateway.SeenRefund
	disputes []gateway.Dispute
	err      error
}

func (p *Provider) Reversals(_ context.Context, _ gateway.Config, r gateway.ReversalRequest) (gateway.Reversals, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.reversals[r.Ref]
	if v == nil {
		return gateway.Reversals{}, nil
	}
	return gateway.Reversals{Refunds: append([]gateway.SeenRefund(nil), v.refunds...), Disputes: append([]gateway.Dispute(nil), v.disputes...)}, v.err
}

// EditReversals sửa những gì cổng đang ghi về một khoản đã thu, không gửi webhook.
func (p *Provider) EditReversals(ref string, edit func(refunds *[]gateway.SeenRefund, disputes *[]gateway.Dispute)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := p.reversal(ref)
	edit(&v.refunds, &v.disputes)
}

// FailReversals làm các lần hỏi sau trả lỗi; nil để hết lỗi.
func (p *Provider) FailReversals(ref string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reversal(ref).err = err
}

func (p *Provider) reversal(ref string) *reversals {
	if p.reversals == nil {
		p.reversals = map[string]*reversals{}
	}
	v := p.reversals[ref]
	if v == nil {
		v = &reversals{}
		p.reversals[ref] = v
	}
	return v
}

// SignReversal tạo webhook báo khoản này vừa được hoàn hoặc bị khiếu nại.
func SignReversal(secret, ref string) ([]byte, http.Header) {
	body, _ := json.Marshal(payload{TxnID: "MOCKTXN-" + ref, Reversal: true})
	return body, header(secret, body)
}

// reverse làm việc mà người bán hoặc ngân hàng làm trên trang của cổng. Trả false nếu action lạ.
func (p *Provider) reverse(o order, action string) bool {
	ok := true
	p.EditReversals(o.req.Ref, func(refunds *[]gateway.SeenRefund, disputes *[]gateway.Dispute) {
		switch action {
		case "refund":
			*refunds = append(*refunds, gateway.SeenRefund{ID: fmt.Sprintf("MOCKOUT-%s-%d", o.req.Ref, len(*refunds)+1), Amount: max(o.amount/2, 1), Status: gateway.StatusPaid, RawCode: "succeeded"})
		case "dispute", "won", "lost":
			d := gateway.Dispute{ID: "MOCKDISPUTE-" + o.req.Ref, Status: gateway.DisputeOpen, Amount: o.amount, Currency: o.req.Currency, Reason: "product_not_received"}
			if action != "dispute" {
				d.Status = gateway.DisputeStatus(action)
			}
			*disputes = []gateway.Dispute{d}
		default:
			ok = false
		}
	})
	return ok
}
