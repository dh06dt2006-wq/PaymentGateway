package vnpay

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.Refunder = (*Provider)(nil)

// refundOutcome: 05 là VNPAY đang xử lý, 06 là đã gửi sang ngân hàng, 09 là bị từ chối.
func refundOutcome(status string) (gateway.Status, error) {
	switch status {
	case "00":
		return gateway.StatusPaid, nil
	case "01", "05", "06":
		return gateway.StatusPending, nil
	case "02", "09":
		return gateway.StatusFailed, nil
	}
	return "", fmt.Errorf("trạng thái hoàn tiền VNPAY %q cần kiểm tra thủ công", status)
}

func (p *Provider) Refund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if err := p.check(cfg); err != nil {
		return gateway.RefundResult{}, &gateway.Rejection{Code: "config", Message: err.Error()}
	}
	return p.refund(ctx, cfg, r, time.Now())
}

func (p *Provider) refund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest, now time.Time) (gateway.RefundResult, error) {
	key, tmn := cfg.Get("hash_secret"), cfg.Get("tmn_code")
	kind := "03"
	if r.Amount == r.Paid && r.RefundedBefore == 0 {
		kind = "02"
	}
	b := map[string]string{
		"vnp_RequestId": r.Ref, "vnp_Version": version, "vnp_Command": "refund", "vnp_TmnCode": tmn, "vnp_TransactionType": kind,
		"vnp_TxnRef": r.PaymentRef, "vnp_Amount": strconv.FormatInt(r.Amount*scale, 10), "vnp_TransactionNo": r.ProviderTxnID,
		"vnp_TransactionDate": r.PaymentCreatedAt.In(ict).Format(dateLayout), "vnp_CreateBy": "paymentgateway",
		"vnp_CreateDate": now.In(ict).Format(dateLayout), "vnp_IpAddr": "127.0.0.1", "vnp_OrderInfo": "Hoan tien " + r.PaymentRef,
	}
	b["vnp_SecureHash"] = mac(key, join(b, "vnp_RequestId", "vnp_Version", "vnp_Command", "vnp_TmnCode", "vnp_TransactionType", "vnp_TxnRef",
		"vnp_Amount", "vnp_TransactionNo", "vnp_TransactionDate", "vnp_CreateBy", "vnp_CreateDate", "vnp_IpAddr", "vnp_OrderInfo"))
	a, err := p.call(ctx, cfg, b)
	if err != nil {
		return gateway.RefundResult{}, err
	}
	switch code := a["vnp_ResponseCode"]; code {
	case "00":
	case "02", "03", "91", "95", "97":
		return gateway.RefundResult{}, &gateway.Rejection{Code: code, Message: a["vnp_Message"]}
	default: // 94: đang có một yêu cầu hoàn khác; 99: lỗi khác. Cả hai đều chưa chắc là không hoàn.
		return gateway.RefundResult{}, fmt.Errorf("VNPAY trả mã %s: %s", code, a["vnp_Message"])
	}
	if !validMAC(key, join(a, "vnp_ResponseId", "vnp_Command", "vnp_ResponseCode", "vnp_Message", "vnp_TmnCode", "vnp_TxnRef", "vnp_Amount",
		"vnp_BankCode", "vnp_PayDate", "vnp_TransactionNo", "vnp_TransactionType", "vnp_TransactionStatus", "vnp_OrderInfo"), a["vnp_SecureHash"]) {
		return gateway.RefundResult{}, fmt.Errorf("phản hồi VNPAY: %w", gateway.ErrInvalidSignature)
	}
	if a["vnp_TmnCode"] != tmn || a["vnp_TxnRef"] != r.PaymentRef || a["vnp_Amount"] != b["vnp_Amount"] {
		return gateway.RefundResult{}, errors.New("VNPAY trả kết quả của lần hoàn khác")
	}
	s, err := refundOutcome(a["vnp_TransactionStatus"])
	return gateway.RefundResult{Status: s, ProviderRefundID: txnNo(a["vnp_TransactionNo"]), RawCode: a["vnp_TransactionStatus"]}, err
}

// QueryRefund: VNPAY không có API tra riêng từng lần hoàn. Truy vấn giao dịch gốc có thể trả về lần hoàn gần
// nhất, nên chỉ kết luận khi đúng mã giao dịch hoàn đã nhận được lúc gửi.
func (p *Provider) QueryRefund(ctx context.Context, cfg gateway.Config, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if err := p.check(cfg); err != nil {
		return gateway.RefundResult{}, err
	}
	if r.ProviderRefundID == "" {
		return gateway.RefundResult{}, errors.New("VNPAY không cho tra lần hoàn này, hãy xem trên trang quản trị của VNPAY")
	}
	a, err := p.lookup(ctx, cfg, r.PaymentRef, r.PaymentCreatedAt, rand.Text(), time.Now())
	if err != nil {
		return gateway.RefundResult{}, err
	}
	return matchRefund(a, r)
}

// matchRefund: a là nil khi VNPAY báo không có giao dịch; đọc map nil vẫn an toàn và rơi vào nhánh chưa có kết quả.
func matchRefund(a map[string]string, r gateway.RefundRequest) (gateway.RefundResult, error) {
	if t := a["vnp_TransactionType"]; t != "02" && t != "03" || a["vnp_TransactionNo"] != r.ProviderRefundID || a["vnp_Amount"] != strconv.FormatInt(r.Amount*scale, 10) {
		return gateway.RefundResult{}, errors.New("VNPAY chưa trả kết quả của lần hoàn này, hãy xem trên trang quản trị của VNPAY")
	}
	s, err := refundOutcome(a["vnp_TransactionStatus"])
	return gateway.RefundResult{Status: s, ProviderRefundID: r.ProviderRefundID, RawCode: a["vnp_TransactionStatus"]}, err
}
