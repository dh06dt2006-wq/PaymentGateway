package zalopay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.Refunder = (*Provider)(nil)

// refundID theo dạng ZaloPay bắt buộc: yymmdd_appid_mã.
func refundID(appID, ref string) (string, error) {
	if len(ref) <= 6 {
		return "", fmt.Errorf("mã %q không dùng làm m_refund_id được", ref)
	}
	return ref[:6] + "_" + appID + "_" + ref[6:], nil
}

// Refund: ZaloPay chỉ xác nhận đã nhận yêu cầu, kết quả phải hỏi bằng QueryRefund.
func (p *Provider) Refund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	app := cfg.Get("app_id")
	id, err := refundID(app, r.Ref)
	if err = errors.Join(err, p.checkEndpoint(cfg.Get("endpoint")), checkAppID(app)); err != nil || r.ProviderTxnID == "" {
		return gateway.RefundResult{}, &gateway.Rejection{Code: "config", Message: fmt.Sprint("thiếu mã giao dịch hoặc cấu hình sai: ", err)}
	}
	desc, now := "Hoan tien "+r.PaymentRef, time.Now().UnixMilli()
	a, err := p.call(ctx, cfg, "refund", map[string]any{"app_id": json.Number(app), "m_refund_id": id, "zp_trans_id": r.ProviderTxnID,
		"amount": r.Amount, "timestamp": now, "description": desc,
		"mac": mac(cfg.Get("key1"), app, r.ProviderTxnID, strconv.FormatInt(r.Amount, 10), desc, strconv.FormatInt(now, 10))})
	if err != nil {
		return gateway.RefundResult{}, err
	}
	if a.ReturnCode == 1 || a.ReturnCode == 3 {
		res := gateway.RefundResult{Status: gateway.StatusPending, RawCode: strconv.Itoa(a.SubReturnCode)}
		if a.RefundID > 0 {
			res.ProviderRefundID = strconv.FormatInt(a.RefundID, 10)
		}
		return res, nil
	}
	switch a.SubReturnCode {
	case -2, -13, -14, -32, -101, -401, -402, -429, -999: // tài liệu ghi rõ là khởi tạo không thành công
		return gateway.RefundResult{}, a.rejection()
	}
	return gateway.RefundResult{}, fmt.Errorf("ZaloPay chưa cho biết kết quả hoàn: %w", errors.New(a.rejection().Error()))
}

func (p *Provider) QueryRefund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	app := cfg.Get("app_id")
	id, err := refundID(app, r.Ref)
	if err != nil {
		return gateway.RefundResult{}, err
	}
	now := time.Now().UnixMilli()
	a, err := p.call(ctx, cfg, "query_refund", map[string]any{"app_id": json.Number(app), "m_refund_id": id, "timestamp": now,
		"mac": mac(cfg.Get("key1"), app, id, strconv.FormatInt(now, 10))})
	if err != nil {
		return gateway.RefundResult{}, err
	}
	res := gateway.RefundResult{Status: gateway.StatusPending, ProviderRefundID: r.ProviderRefundID, RawCode: strconv.Itoa(a.SubReturnCode)}
	switch a.ReturnCode {
	case 1:
		res.Status = gateway.StatusPaid
		return res, nil
	case 3:
		return res, nil
	}
	switch a.SubReturnCode {
	case -1, -16: // chờ duyệt, đang xử lý
		return res, nil
	case -2, -13, -14, -32:
		res.Status = gateway.StatusFailed
		return res, nil
	case -101:
		res.Status = gateway.StatusNotFound
		return res, nil
	}
	return gateway.RefundResult{}, a.rejection() // lỗi của chính lệnh truy vấn
}
