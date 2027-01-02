package momo

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.Refunder = (*Provider)(nil)

// refundID: lần hoàn là một đơn riêng bên MoMo, mã không được trùng mã của khoản thu.
func refundID(ref string) string { return "R" + ref }

func refundSignature(access, secret string, m map[string]string) string {
	s := map[string]string{"accessKey": access}
	for k, v := range m {
		s[k] = v
	}
	return mac(secret, raw(s, "accessKey", "amount", "description", "orderId", "partnerCode", "requestId", "transId"))
}

func (p *Provider) Refund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	txn, err := strconv.ParseInt(r.ProviderTxnID, 10, 64)
	if err = errors.Join(err, p.checkEndpoint(cfg.Get("endpoint"))); err != nil {
		return gateway.RefundResult{}, &gateway.Rejection{Code: "config", Message: err.Error()}
	}
	id := refundID(r.Ref)
	s := map[string]string{"partnerCode": cfg.Get("partner_code"), "requestId": id, "orderId": id, "amount": strconv.FormatInt(r.Amount, 10),
		"transId": strconv.FormatInt(txn, 10), "description": "Hoan tien " + r.PaymentRef}
	a, _, err := p.call(ctx, cfg, "refund", map[string]any{"partnerCode": s["partnerCode"], "requestId": id, "orderId": id, "amount": r.Amount,
		"transId": txn, "lang": "vi", "description": s["description"], "signature": refundSignature(cfg.Get("access_key"), cfg.Get("secret_key"), s)})
	if err != nil {
		return gateway.RefundResult{}, err
	}
	switch code := a["resultCode"]; code {
	case "0", "1000", "7000", "7002":
		return refundResult(cfg, r, a)
	case "11", "12", "13", "20", "21", "22", "42", "1081", "1088": // sai cấu hình, sai nội dung, hoặc MoMo từ chối hoàn
		return gateway.RefundResult{}, rejection(a)
	default: // 1080 và mã lạ: có thể đang xử lý, phải tra lại
		return gateway.RefundResult{}, fmt.Errorf("MoMo trả mã %s: %s", code, a["message"])
	}
}

// refundResult kiểm tra phản hồi nói về đúng lần hoàn này. Phản hồi không có chữ ký; tin cậy dựa vào TLS tới địa chỉ cố định của MoMo.
func refundResult(cfg gateway.Config, r gateway.RefundRequest, a map[string]string) (gateway.RefundResult, error) {
	if a["orderId"] != refundID(r.Ref) || a["partnerCode"] != cfg.Get("partner_code") {
		return gateway.RefundResult{}, errors.New("MoMo trả kết quả của lần hoàn khác")
	}
	if v := a["amount"]; a["resultCode"] == "0" && v != strconv.FormatInt(r.Amount, 10) {
		return gateway.RefundResult{}, fmt.Errorf("MoMo báo hoàn %q, khác số đã yêu cầu", v)
	}
	s, _ := outcome(a["resultCode"])
	return gateway.RefundResult{Status: s, ProviderRefundID: transID(a["transId"]), RawCode: a["resultCode"]}, nil
}

func (p *Provider) QueryRefund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if err := p.checkEndpoint(cfg.Get("endpoint")); err != nil {
		return gateway.RefundResult{}, err
	}
	m := map[string]string{"partnerCode": cfg.Get("partner_code"), "requestId": rand.Text(), "orderId": refundID(r.Ref), "lang": "vi"}
	m["signature"] = querySignature(cfg.Get("access_key"), cfg.Get("secret_key"), m)
	a, _, err := p.call(ctx, cfg, "refund/query", m)
	if err != nil {
		return gateway.RefundResult{}, err
	}
	switch code := a["resultCode"]; code {
	case "0", "1000", "7000", "7002":
		return refundResult(cfg, r, a)
	case "42":
		return gateway.RefundResult{Status: gateway.StatusNotFound, RawCode: code}, nil
	case "1081", "1088":
		return gateway.RefundResult{Status: gateway.StatusFailed, RawCode: code}, nil
	}
	return gateway.RefundResult{}, rejection(a)
}
