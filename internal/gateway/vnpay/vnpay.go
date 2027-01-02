// Package vnpay nối cổng VNPAY (PAY 2.1.0).
//
// Giao thức theo hai trang tài liệu chính thức "thanh-toan-pay" và
// "truy-van-hoan-tien"; xem docs/TECHNICAL_DESIGN.md mục 2.1.
package vnpay

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	version    = "2.1.0"
	dateLayout = "20060102150405"
	// VNPAY tính tiền theo đơn vị nhỏ hơn đồng 100 lần.
	scale       = 100
	maxAmount   = 9_999_999_999 // vnp_Amount tối đa 12 chữ số, đã nhân 100
	maxResponse = 1 << 20
	sandboxHost = "sandbox.vnpayment.vn"
)

var ict = time.FixedZone("ICT", 7*3600)

type Provider struct {
	client     *http.Client
	production bool
}

// New: production cấm địa chỉ sandbox, vì tiền thử sẽ được cộng như tiền thật.
func New(production bool) *Provider { return NewWith(production, nil) }

// NewWith dùng đường truyền khác, cho test.
func NewWith(production bool, rt http.RoundTripper) *Provider {
	return &Provider{production: production, client: gateway.Client(20*time.Second, rt)}
}

func (p *Provider) Info() gateway.Info {
	return gateway.Info{
		Code: "vnpay", Name: "VNPAY", Currencies: []string{"VND"},
		Fields: []gateway.Field{
			{Key: "tmn_code", Label: "Mã website (TmnCode)", Required: true, Help: "VNPAY cấp khi đăng ký."},
			{Key: "hash_secret", Label: "Chuỗi bí mật (HashSecret)", Secret: true, Required: true},
			{Key: "pay_url", Label: "URL thanh toán", Required: true, Check: p.checkURL,
				Help: "Môi trường thử: https://" + sandboxHost + "/paymentv2/vpcpay.html. Môi trường thật: dùng URL VNPAY cấp."},
			{Key: "api_url", Label: "URL truy vấn giao dịch", Required: true, Check: p.checkURL,
				Help: "Môi trường thử: https://" + sandboxHost + "/merchant_webapi/api/transaction. Môi trường thật: dùng URL VNPAY cấp."},
		},
	}
}

// checkURL chỉ nhận tên miền của VNPAY, để cấu hình kênh không thể bắt máy chủ
// gọi vào nơi khác hay đưa khách tới trang giả.
func (p *Provider) checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" ||
		!(strings.HasSuffix(u.Hostname(), ".vnpay.vn") || strings.HasSuffix(u.Hostname(), ".vnpayment.vn")) {
		return errors.New("phải là URL https thuộc vnpay.vn hoặc vnpayment.vn")
	}
	if p.production && strings.EqualFold(u.Hostname(), sandboxHost) {
		return errors.New("không dùng môi trường thử của VNPAY khi APP_ENV=production")
	}
	return nil
}

// check bắt cả kênh được lưu trước khi máy chủ chuyển sang production.
func (p *Provider) check(cfg gateway.Config) error {
	return errors.Join(p.checkURL(cfg.Get("pay_url")), p.checkURL(cfg.Get("api_url")))
}

func mac(key, data string) string {
	m := hmac.New(sha512.New, []byte(key))
	m.Write([]byte(data))
	return hex.EncodeToString(m.Sum(nil))
}

func validMAC(key, data, got string) bool {
	return key != "" && hmac.Equal([]byte(mac(key, data)), []byte(strings.ToLower(got)))
}

func (p *Provider) CreatePayment(_ context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	if err := p.check(cfg); err != nil {
		return gateway.Payment{}, err
	}
	if r.Amount > maxAmount {
		return gateway.Payment{}, &gateway.Rejection{Code: "amount", Message: "số tiền vượt giới hạn của VNPAY"}
	}
	q := url.Values{
		"vnp_Version": {version}, "vnp_Command": {"pay"}, "vnp_TmnCode": {cfg.Get("tmn_code")},
		"vnp_Amount": {strconv.FormatInt(r.Amount*scale, 10)}, "vnp_CurrCode": {"VND"}, "vnp_Locale": {"vn"},
		"vnp_TxnRef": {r.Ref}, "vnp_OrderInfo": {"Nap tien " + r.Ref}, "vnp_OrderType": {"other"},
		"vnp_ReturnUrl": {r.ReturnURL}, "vnp_IpAddr": {r.ClientIP},
		"vnp_CreateDate": {r.CreatedAt.In(ict).Format(dateLayout)}, "vnp_ExpireDate": {r.ExpiresAt.In(ict).Format(dateLayout)},
	}
	s := q.Encode() // khoá đã sắp xếp
	return gateway.Payment{PayURL: cfg.Get("pay_url") + "?" + s + "&vnp_SecureHash=" + mac(cfg.Get("hash_secret"), s)}, nil
}

// outcome chỉ kết luận khi chắc chắn. Mã 07 (ngân hàng đã trừ tiền nhưng nghi
// ngờ) và 04 (giao dịch đảo) được để chờ, không coi là thất bại.
func outcome(transactionStatus string) gateway.Status {
	switch transactionStatus {
	case "00":
		return gateway.StatusPaid
	case "02":
		return gateway.StatusFailed
	}
	return gateway.StatusPending
}

func amount(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n%scale != 0 {
		return 0, fmt.Errorf("số tiền VNPAY không hợp lệ: %q", s)
	}
	return n / scale, nil
}

func (p *Provider) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	signed, all := url.Values{}, url.Values{}
	for k, v := range r.Query {
		if len(v) != 1 {
			return gateway.Result{}, fmt.Errorf("tham số lặp: %s", k)
		}
		if strings.HasPrefix(k, "vnp_") && k != "vnp_SecureHash" && k != "vnp_SecureHashType" {
			all[k] = v
			if v[0] != "" {
				signed[k] = v
			}
		}
	}
	// Mã mẫu của VNPAY ký cả tham số rỗng, các thư viện khác thì bỏ: nhận cả hai.
	key, got := cfg.Get("hash_secret"), r.Query.Get("vnp_SecureHash")
	if !validMAC(key, signed.Encode(), got) && !validMAC(key, all.Encode(), got) {
		return gateway.Result{}, gateway.ErrInvalidSignature
	}
	if err := p.check(cfg); err != nil {
		return gateway.Result{}, err
	}
	if signed.Get("vnp_TmnCode") != cfg.Get("tmn_code") {
		return gateway.Result{}, errors.New("sai vnp_TmnCode")
	}
	a, err := amount(signed.Get("vnp_Amount"))
	if err != nil {
		return gateway.Result{}, err
	}
	code, status := signed.Get("vnp_ResponseCode"), signed.Get("vnp_TransactionStatus")
	res := gateway.Result{Ref: signed.Get("vnp_TxnRef"), ProviderTxnID: txnNo(signed.Get("vnp_TransactionNo")), Amount: a, Currency: "VND", RawCode: code + "/" + status, Status: outcome(status)}
	if res.Status == gateway.StatusPaid && code != "00" || res.Status == gateway.StatusFailed && (code == "00" || code == "07") {
		res.Status = gateway.StatusPending // hai mã mâu thuẫn: chờ truy vấn
	}
	return res, nil
}

// txnNo: VNPAY gửi "0" khi giao dịch chưa tới ngân hàng.
func txnNo(s string) string {
	if s == "0" {
		return ""
	}
	return s
}

func (*Provider) WebhookReply(o gateway.Outcome) gateway.Reply {
	code, msg := "99", "Unknown error"
	switch o {
	case gateway.OutcomeOK, gateway.OutcomeIgnored:
		code, msg = "00", "Confirm Success"
	case gateway.OutcomeDuplicate:
		code, msg = "02", "Order already confirmed"
	case gateway.OutcomeNotFound:
		code, msg = "01", "Order not found"
	case gateway.OutcomeAmountMismatch:
		code, msg = "04", "Invalid amount"
	case gateway.OutcomeInvalidSignature:
		code, msg = "97", "Invalid checksum"
	}
	return gateway.Reply{Status: http.StatusOK, ContentType: "application/json", Body: fmt.Sprintf(`{"RspCode":%q,"Message":%q}`, code, msg)}
}

func (p *Provider) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	if err := p.check(cfg); err != nil {
		return gateway.Result{}, err
	}
	return p.query(ctx, cfg, q, rand.Text(), time.Now())
}

func (p *Provider) query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest, id string, now time.Time) (gateway.Result, error) {
	r, err := p.lookup(ctx, cfg, q.Ref, q.CreatedAt, id, now)
	if err != nil {
		return gateway.Result{}, err
	}
	if r == nil {
		return gateway.Result{Ref: q.Ref, Status: gateway.StatusNotFound, RawCode: "91"}, nil
	}
	if t := r["vnp_TransactionType"]; t != "" && t != "01" {
		if (t == "02" && (q.Refunded == 0 || q.Refunded < q.Amount)) || (t == "03" && q.Refunded == 0) { // 02: đã hoàn hết
			return gateway.Result{}, gateway.ErrReversed
		}
		if t == "02" || t == "03" { // chỉ hoàn được khoản đã thu, nên khoản gốc chắc chắn đã trả
			return gateway.Result{Ref: q.Ref, Status: gateway.StatusPaid, Amount: q.Amount, Currency: "VND", RawCode: t}, nil
		}
		return gateway.Result{}, fmt.Errorf("VNPAY trả giao dịch loại %s, cần kiểm tra thủ công", t)
	}
	a, err := amount(r["vnp_Amount"])
	if err != nil {
		return gateway.Result{}, err
	}
	status := r["vnp_TransactionStatus"]
	switch status {
	case "00", "01", "02", "04", "07":
	default:
		return gateway.Result{}, fmt.Errorf("trạng thái VNPAY %q cần kiểm tra thủ công", status)
	}
	return gateway.Result{Ref: q.Ref, ProviderTxnID: txnNo(r["vnp_TransactionNo"]), Status: outcome(status), Amount: a, Currency: "VND", RawCode: status}, nil
}

// lookup trả nil khi khách chưa mở trang thanh toán (mã 91); mã này không kết luận gì về tiền nên không cần chữ ký.
func (p *Provider) lookup(ctx context.Context, cfg gateway.Config, ref string, created time.Time, id string, now time.Time) (map[string]string, error) {
	key, tmn := cfg.Get("hash_secret"), cfg.Get("tmn_code")
	b := map[string]string{
		"vnp_RequestId": id, "vnp_Version": version, "vnp_Command": "querydr", "vnp_TmnCode": tmn, "vnp_TxnRef": ref,
		"vnp_TransactionDate": created.In(ict).Format(dateLayout), "vnp_CreateDate": now.In(ict).Format(dateLayout),
		"vnp_IpAddr": "127.0.0.1", "vnp_OrderInfo": "Truy van " + ref,
	}
	b["vnp_SecureHash"] = mac(key, join(b, "vnp_RequestId", "vnp_Version", "vnp_Command", "vnp_TmnCode", "vnp_TxnRef",
		"vnp_TransactionDate", "vnp_CreateDate", "vnp_IpAddr", "vnp_OrderInfo"))
	r, err := p.call(ctx, cfg, b)
	if err != nil {
		return nil, err
	}
	switch code := r["vnp_ResponseCode"]; code {
	case "00":
	case "91":
		return nil, nil
	default:
		return nil, &gateway.Rejection{Code: code, Message: r["vnp_Message"]}
	}
	if !validMAC(key, join(r, "vnp_ResponseId", "vnp_Command", "vnp_ResponseCode", "vnp_Message", "vnp_TmnCode", "vnp_TxnRef",
		"vnp_Amount", "vnp_BankCode", "vnp_PayDate", "vnp_TransactionNo", "vnp_TransactionType", "vnp_TransactionStatus",
		"vnp_OrderInfo", "vnp_PromotionCode", "vnp_PromotionAmount"), r["vnp_SecureHash"]) {
		return nil, fmt.Errorf("phản hồi VNPAY: %w", gateway.ErrInvalidSignature)
	}
	if r["vnp_TmnCode"] != tmn || r["vnp_TxnRef"] != ref {
		return nil, errors.New("VNPAY trả kết quả của giao dịch khác")
	}
	return r, nil
}

// call gửi một yêu cầu tới API truy vấn và hoàn tiền. Người gọi tự kiểm tra chữ ký của phản hồi.
func (p *Provider) call(ctx context.Context, cfg gateway.Config, b map[string]string) (map[string]string, error) {
	body, _ := json.Marshal(b) // toàn chuỗi, không thể lỗi
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Get("api_url"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("VNPAY trả HTTP %d", res.StatusCode)
	}
	var raw map[string]any
	d := json.NewDecoder(io.LimitReader(res.Body, maxResponse))
	d.UseNumber()
	if err := d.Decode(&raw); err != nil {
		return nil, errors.New("VNPAY trả nội dung không phải JSON hợp lệ")
	}
	r := map[string]string{}
	for k, v := range raw {
		if v != nil {
			r[k] = fmt.Sprint(v)
		}
	}
	return r, nil
}

func join(m map[string]string, keys ...string) string {
	v := make([]string, len(keys))
	for i, k := range keys {
		v[i] = m[k]
	}
	return strings.Join(v, "|")
}
