package stripe

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.Refunder = (*Provider)(nil)

var refundRE = regexp.MustCompile(`^(re|pyr)_[A-Za-z0-9]+$`)

type refund struct {
	ID            string            `json:"id"`
	Object        string            `json:"object"`
	Amount        int64             `json:"amount"`
	Currency      string            `json:"currency"`
	PaymentIntent string            `json:"payment_intent"`
	Status        string            `json:"status"`
	FailureReason string            `json:"failure_reason"`
	Metadata      map[string]string `json:"metadata"`
}

func (f refund) result(r gateway.RefundRequest) (gateway.RefundResult, error) {
	res := gateway.RefundResult{ProviderRefundID: f.ID, RawCode: f.Status}
	if f.Object != "refund" || !refundRE.MatchString(f.ID) || f.Metadata["ref"] != r.Ref || f.PaymentIntent != r.ProviderTxnID ||
		f.Amount != r.Amount || !strings.EqualFold(f.Currency, r.Currency) {
		return gateway.RefundResult{}, errInvalidBody
	}
	switch f.Status {
	case "succeeded":
		res.Status = gateway.StatusPaid
	case "pending", "requires_action":
		res.Status = gateway.StatusPending
	case "failed", "canceled":
		res.Status = gateway.StatusFailed
		if f.FailureReason != "" {
			res.RawCode = f.FailureReason
		}
	default:
		return gateway.RefundResult{}, errInvalidBody
	}
	return res, nil
}

func (p *Provider) Refund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if err := p.checkKey(cfg.Get("secret_key")); err != nil {
		return gateway.RefundResult{}, &gateway.Rejection{Code: "config", Message: err.Error()}
	}
	if !intentRE.MatchString(r.ProviderTxnID) {
		return gateway.RefundResult{}, &gateway.Rejection{Code: "no_payment_intent", Message: "giao dịch không có mã PaymentIntent"}
	}
	var f refund
	if err := p.call(ctx, cfg, http.MethodPost, "/refunds", "refund-"+r.Ref, url.Values{"payment_intent": {r.ProviderTxnID},
		"amount": {strconv.FormatInt(r.Amount, 10)}, "metadata[ref]": {r.Ref}}, &f); err != nil {
		return gateway.RefundResult{}, err
	}
	return f.result(r)
}

// QueryRefund: mất phản hồi lúc tạo thì chưa có mã, phải tìm trong các lần hoàn của đúng khoản thu đó.
func (p *Provider) QueryRefund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if refundRE.MatchString(r.ProviderRefundID) {
		var f refund
		if err := p.call(ctx, cfg, http.MethodGet, "/refunds/"+r.ProviderRefundID, "", nil, &f); err != nil {
			return gateway.RefundResult{}, err
		}
		return f.result(r)
	}
	var list struct {
		Object  string
		Data    []refund
		HasMore bool `json:"has_more"`
	}
	if err := p.call(ctx, cfg, http.MethodGet, "/refunds", "", url.Values{"payment_intent": {r.ProviderTxnID}, "limit": {"100"}}, &list); err != nil {
		return gateway.RefundResult{}, err
	}
	for _, f := range list.Data {
		if f.Metadata["ref"] == r.Ref {
			return f.result(r)
		}
	}
	if list.Object != "list" || list.HasMore {
		return gateway.RefundResult{}, errInvalidBody
	}
	return gateway.RefundResult{Status: gateway.StatusNotFound, RawCode: "not_found"}, nil
}
