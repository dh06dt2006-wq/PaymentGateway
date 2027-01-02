// Package momo nối ví MoMo (API v2, captureWallet).
//
// Nguồn đối chiếu và phần chưa kiểm chứng: docs/TECHNICAL_DESIGN.md mục 2.1.
package momo

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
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
	liveURL     = "https://payment.momo.vn"
	testURL     = "https://test-payment.momo.vn"
	maxResponse = 1 << 20
)

type Provider struct {
	client     *http.Client
	production bool
}

// New: production cấm địa chỉ thử, vì tiền thử sẽ được cộng như tiền thật.
func New(production bool) *Provider { return NewWith(production, nil) }

// NewWith dùng đường truyền khác, cho test.
func NewWith(production bool, rt http.RoundTripper) *Provider {
	return &Provider{production: production, client: gateway.Client(35*time.Second, rt)} // MoMo yêu cầu chờ ít nhất 30 giây
}

func (p *Provider) Info() gateway.Info {
	return gateway.Info{
		Code: "momo", Name: "MoMo", Currencies: []string{"VND"},
		Fields: []gateway.Field{
			{Key: "partner_code", Label: "Partner Code", Required: true, Help: "Lấy trong trang MoMo dành cho doanh nghiệp, mục thông tin tích hợp."},
			{Key: "access_key", Label: "Access Key", Secret: true, Required: true},
			{Key: "secret_key", Label: "Secret Key", Secret: true, Required: true},
			{Key: "endpoint", Label: "Địa chỉ API", Required: true, Check: p.checkEndpoint,
				Help: "Môi trường thử: " + testURL + ". Môi trường thật: " + liveURL + "."},
			{Key: "public_key", Label: "Public Key", Check: checkPublicKey, Help: "Chỉ cần khi cho khách liên kết ví để trừ tiền định kỳ. MoMo phải duyệt tính năng này trước."},
		},
	}
}

func (p *Provider) checkEndpoint(v string) error {
	switch {
	case v == liveURL, v == testURL && !p.production:
		return nil
	case v == testURL:
		return errors.New("không dùng môi trường thử của MoMo khi APP_ENV=production")
	}
	return errors.New("chỉ nhận " + liveURL + " hoặc " + testURL)
}

// raw nối key=value theo đúng thứ tự keys, như MoMo quy định cho từng API.
func raw(m map[string]string, keys ...string) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + m[k]
	}
	return strings.Join(parts, "&")
}

func mac(key, data string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(data))
	return hex.EncodeToString(m.Sum(nil))
}

func createSignature(accessKey, secret string, m map[string]string) string {
	return mac(secret, "accessKey="+accessKey+"&"+raw(m, "amount", "extraData", "ipnUrl", "orderId", "orderInfo", "partnerCode", "redirectUrl", "requestId", "requestType"))
}

func ipnSignature(accessKey, secret string, m map[string]string) string {
	return mac(secret, "accessKey="+accessKey+"&"+raw(m, "amount", "extraData", "message", "orderId", "orderInfo", "orderType", "partnerCode", "payType", "requestId", "responseTime", "resultCode", "transId"))
}

func querySignature(accessKey, secret string, m map[string]string) string {
	return mac(secret, "accessKey="+accessKey+"&"+raw(m, "orderId", "partnerCode", "requestId"))
}

func (p *Provider) CreatePayment(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	if err := p.checkEndpoint(cfg.Get("endpoint")); err != nil {
		return gateway.Payment{}, err
	}
	return p.create(ctx, cfg, r)
}

func (p *Provider) create(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	amount := strconv.FormatInt(r.Amount, 10)
	m := map[string]string{
		"partnerCode": cfg.Get("partner_code"), "requestId": r.Ref, "amount": amount, "orderId": r.Ref, "orderInfo": "Nap tien " + r.Ref,
		"redirectUrl": r.ReturnURL, "ipnUrl": r.NotifyURL, "requestType": "captureWallet", "extraData": "", "lang": "vi",
	}
	m["signature"] = createSignature(cfg.Get("access_key"), cfg.Get("secret_key"), m)
	body := map[string]any{"autoCapture": true, "orderExpireTime": max(1, int64(r.ExpiresAt.Sub(r.CreatedAt).Minutes()))}
	for k, v := range m {
		body[k] = v
	}
	body["amount"] = r.Amount
	res, _, err := p.call(ctx, cfg, "create", body)
	if err != nil {
		return gateway.Payment{}, err
	}
	if res["resultCode"] != "0" {
		return gateway.Payment{}, rejection(res)
	}
	if !momoLink(res["payUrl"]) || res["orderId"] != r.Ref || res["amount"] != amount {
		return gateway.Payment{}, errors.New("MoMo trả link không khớp yêu cầu")
	}
	return gateway.Payment{PayURL: res["payUrl"]}, nil
}

// momoLink: chỉ đưa khách tới trang của MoMo.
func momoLink(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && strings.HasSuffix(u.Hostname(), ".momo.vn")
}

func equal(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

func rejection(m map[string]string) error {
	return &gateway.Rejection{Code: m["resultCode"], Message: m["message"]}
}

// outcome xếp loại resultCode của một giao dịch. ok = false: mã không có trong danh sách.
func outcome(code string) (s gateway.Status, ok bool) {
	switch code {
	case "0":
		return gateway.StatusPaid, true
	case "1000", "7000", "7002":
		return gateway.StatusPending, true
	case "1001", "1002", "1003", "1004", "1005", "1006", "1007":
		return gateway.StatusFailed, true
	}
	return gateway.StatusPending, false
}

func amount(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("số tiền MoMo không hợp lệ: %q", s)
	}
	return n, nil
}

func transID(s string) string {
	if s == "0" { // chưa có giao dịch bên MoMo
		return ""
	}
	return s
}

func (p *Provider) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	m, _, err := decode(bytes.NewReader(r.Body))
	if err != nil {
		return gateway.Result{}, err
	}
	secret := cfg.Get("secret_key")
	if secret == "" {
		return gateway.Result{}, gateway.ErrInvalidSignature
	}
	wallet, isWallet, werr := walletHook(m, cfg.Get("access_key"), secret)
	if errors.Is(werr, gateway.ErrInvalidSignature) || !isWallet && !equal(ipnSignature(cfg.Get("access_key"), secret, m), m["signature"]) {
		return gateway.Result{}, gateway.ErrInvalidSignature
	}
	if err := p.checkEndpoint(cfg.Get("endpoint")); err != nil {
		return gateway.Result{}, err
	}
	if m["partnerCode"] != cfg.Get("partner_code") {
		return gateway.Result{}, errors.New("sai partnerCode")
	}
	if isWallet {
		return wallet, werr
	}
	a, err := amount(m["amount"])
	if err != nil {
		return gateway.Result{}, err
	}
	// Mã lạ để chờ: bộ quét hỏi lại, không kết luận thất bại khi chưa chắc.
	s, _ := outcome(m["resultCode"])
	return gateway.Result{Ref: m["orderId"], ProviderTxnID: transID(m["transId"]), Status: s, Amount: a, Currency: "VND", RawCode: m["resultCode"]}, nil
}

// WebhookReply: MoMo yêu cầu 204 trong 15 giây. Lệch tiền cũng trả 204 vì đã ghi nhận để người duyệt.
func (*Provider) WebhookReply(o gateway.Outcome) gateway.Reply {
	switch o {
	case gateway.OutcomeError:
		return gateway.Reply{Status: http.StatusInternalServerError}
	case gateway.OutcomeInvalidSignature:
		return gateway.Reply{Status: http.StatusUnauthorized}
	case gateway.OutcomeBadRequest:
		return gateway.Reply{Status: http.StatusBadRequest}
	case gateway.OutcomeNotFound:
		return gateway.Reply{Status: http.StatusNotFound}
	}
	return gateway.Reply{Status: http.StatusNoContent}
}

func (p *Provider) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	if err := p.checkEndpoint(cfg.Get("endpoint")); err != nil {
		return gateway.Result{}, err
	}
	return p.query(ctx, cfg, q, rand.Text())
}

func (p *Provider) query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest, id string) (gateway.Result, error) {
	m := map[string]string{"partnerCode": cfg.Get("partner_code"), "requestId": id, "orderId": q.Ref, "lang": "vi"}
	m["signature"] = querySignature(cfg.Get("access_key"), cfg.Get("secret_key"), m)
	res, refunds, err := p.call(ctx, cfg, "query", m)
	if err != nil {
		return gateway.Result{}, err
	}
	code := res["resultCode"]
	if code == "42" { // không có orderId này
		return gateway.Result{Ref: q.Ref, Status: gateway.StatusNotFound, RawCode: code}, nil
	}
	s, ok := outcome(code)
	if !ok { // gồm 9000: MoMo đang giữ tiền, chưa thu
		return gateway.Result{}, rejection(res)
	}
	// Phản hồi truy vấn không có chữ ký; tin cậy dựa vào TLS tới địa chỉ cố định của MoMo.
	if res["orderId"] != q.Ref || res["partnerCode"] != cfg.Get("partner_code") {
		return gateway.Result{}, errors.New("MoMo trả kết quả của giao dịch khác")
	}
	r := gateway.Result{Ref: q.Ref, ProviderTxnID: transID(res["transId"]), Status: s, Currency: "VND", RawCode: code}
	if s != gateway.StatusPaid {
		return r, nil
	}
	var back int64
	for _, f := range refunds {
		if c := f["resultCode"]; c != "" && c != "0" { // lần hoàn không thành
			continue
		}
		a, err := amount(f["amount"])
		if err != nil { // có hoàn mà không đọc được số tiền: không đoán
			return gateway.Result{}, gateway.ErrReversed
		}
		back += a
	}
	if back > q.Refunded {
		return gateway.Result{}, gateway.ErrReversed
	}
	r.Amount, err = amount(res["amount"])
	return r, err
}

// decode giữ nguyên chữ số như MoMo gửi, vì chữ ký tính trên chuỗi đó.
func decode(r io.Reader) (m map[string]string, refunds []map[string]string, err error) {
	var in map[string]any
	d := json.NewDecoder(r)
	d.UseNumber()
	if err := d.Decode(&in); err != nil || in == nil {
		return nil, nil, errors.New("nội dung không phải JSON hợp lệ")
	}
	m = flat(in)
	for _, k := range []string{"refundTrans", "refundTransList"} {
		list, _ := in[k].([]any)
		for _, v := range list {
			item, _ := v.(map[string]any)
			refunds = append(refunds, flat(item))
		}
	}
	return m, refunds, nil
}

func flat(in map[string]any) map[string]string {
	m := map[string]string{}
	for k, v := range in {
		switch v := v.(type) {
		case string:
			m[k] = v
		case json.Number:
			m[k] = v.String()
		}
	}
	return m
}

func (p *Provider) call(ctx context.Context, cfg gateway.Config, op string, body any) (map[string]string, []map[string]string, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Get("endpoint")+"/v2/gateway/api/"+op, bytes.NewReader(b))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	res, err := p.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	// Lỗi nghiệp vụ có thể đi kèm HTTP 4xx, nên đọc JSON trước.
	m, refunds, err := decode(io.LimitReader(res.Body, maxResponse))
	if err != nil || m["resultCode"] == "" {
		return nil, nil, fmt.Errorf("MoMo trả HTTP %d không có resultCode", res.StatusCode)
	}
	if res.StatusCode >= 500 || m["resultCode"] == "0" && res.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("MoMo trả HTTP %d", res.StatusCode)
	}
	return m, refunds, nil
}
