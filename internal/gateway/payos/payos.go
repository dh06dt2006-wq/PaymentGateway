// Package payos nối cổng payOS (chuyển khoản VietQR).
//
// Giao thức theo https://payos.vn/docs/api/ và SDK Go chính thức
// github.com/payOSHQ/payos-lib-golang/v2 v2.0.2. payOS không có môi trường thử riêng.
package payos

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	baseURL     = "https://api-merchant.payos.vn"
	codeOK      = "00"
	maxSafeInt  = 1<<53 - 1
	maxResponse = 1 << 20
)

type Provider struct {
	base   string
	client *http.Client
}

func New() *Provider { return NewAt(baseURL) }

// NewAt dùng địa chỉ API khác, cho test.
func NewAt(base string) *Provider {
	return &Provider{base: base, client: &http.Client{
		Timeout: 20 * time.Second,
		// Không chuyển key sang nơi khác theo redirect.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (*Provider) Info() gateway.Info {
	return gateway.Info{
		Code: "payos", Name: "payOS", Currencies: []string{"VND"},
		Fields: []gateway.Field{
			{Key: "client_id", Label: "Client ID", Required: true, Help: "Lấy trong trang quản trị payOS, mục kênh thanh toán."},
			{Key: "api_key", Label: "API Key", Secret: true, Required: true},
			{Key: "checksum_key", Label: "Checksum Key", Secret: true, Required: true},
		},
	}
}

func mac(key, data string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(data))
	return hex.EncodeToString(m.Sum(nil))
}

type createBody struct {
	OrderCode   int64  `json:"orderCode"`
	Amount      int64  `json:"amount"`
	Description string `json:"description"`
	CancelURL   string `json:"cancelUrl"`
	ReturnURL   string `json:"returnUrl"`
	ExpiredAt   int64  `json:"expiredAt"`
	Signature   string `json:"signature"`
}

func (p *Provider) CreatePayment(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	order, err := strconv.ParseInt(r.Ref, 10, 64)
	if err != nil || order <= 0 || order > maxSafeInt {
		return gateway.Payment{}, fmt.Errorf("mã %q không dùng làm orderCode được", r.Ref)
	}
	b := createBody{OrderCode: order, Amount: r.Amount, CancelURL: r.ReturnURL, ReturnURL: r.ReturnURL, ExpiredAt: r.ExpiresAt.Unix(),
		// Tài khoản ngân hàng không liên kết qua payOS bị giới hạn 9 ký tự, nên chỉ dùng 9 số cuối của mã giao dịch.
		Description: r.Ref[max(0, len(r.Ref)-9):]}
	b.Signature = mac(cfg.Get("checksum_key"), fmt.Sprintf("amount=%d&cancelUrl=%s&description=%s&orderCode=%d&returnUrl=%s",
		b.Amount, b.CancelURL, b.Description, b.OrderCode, b.ReturnURL))
	data, err := p.call(ctx, cfg, http.MethodPost, "/v2/payment-requests", b)
	if err != nil {
		return gateway.Payment{}, err
	}
	if integer(data["orderCode"]) != order || integer(data["amount"]) != r.Amount || text(data["checkoutUrl"]) == "" {
		return gateway.Payment{}, errors.New("payOS trả link không khớp yêu cầu")
	}
	return gateway.Payment{PayURL: text(data["checkoutUrl"]), QRData: text(data["qrCode"]), ProviderOrderID: text(data["paymentLinkId"])}, nil
}

func (p *Provider) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	data, err := p.call(ctx, cfg, http.MethodGet, "/v2/payment-requests/"+q.Ref, nil)
	if err != nil {
		return gateway.Result{}, err
	}
	status, paid, amount := text(data["status"]), integer(data["amountPaid"]), integer(data["amount"])
	if paid < 0 || amount <= 0 {
		return gateway.Result{}, errors.New("payOS trả số tiền không hợp lệ")
	}
	r := gateway.Result{Ref: strconv.FormatInt(integer(data["orderCode"]), 10), RawCode: status, Currency: "VND", Amount: paid, Status: gateway.StatusPending}
	if list, _ := data["transactions"].([]any); len(list) > 0 {
		first, _ := list[0].(map[string]any)
		r.ProviderTxnID = text(first["reference"])
	}
	switch status {
	case "PAID":
		if paid == 0 {
			return gateway.Result{}, errors.New("payOS báo PAID nhưng số tiền đã nhận bằng 0")
		}
		r.Status = gateway.StatusPaid
	case "PENDING", "PROCESSING":
		// Đã nhận một phần: báo để người duyệt thấy. Đủ tiền thì chờ payOS chốt PAID.
		if paid > 0 && paid < amount {
			r.Status = gateway.StatusPaid
		}
	case "CANCELLED", "FAILED", "UNDERPAID", "EXPIRED":
		switch {
		case paid > 0: // link đã đóng nhưng có tiền vào: không được bỏ qua
			r.Status = gateway.StatusPaid
		case status == "CANCELLED" || status == "FAILED":
			r.Status = gateway.StatusFailed
		}
	default:
		return gateway.Result{}, fmt.Errorf("trạng thái payOS lạ: %q", status)
	}
	return r, nil
}

type envelope struct {
	Code      string          `json:"code"`
	Desc      string          `json:"desc"`
	Data      json.RawMessage `json:"data"`
	Signature string          `json:"signature"`
}

func (p *Provider) call(ctx context.Context, cfg gateway.Config, method, path string, body any) (map[string]any, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-client-id", cfg.Get("client_id"))
	req.Header.Set("x-api-key", cfg.Get("api_key"))
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return nil, err
	}
	var e envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("payOS trả HTTP %d không phải JSON hợp lệ", res.StatusCode)
	}
	if res.StatusCode != http.StatusOK || e.Code != codeOK {
		code := e.Code
		if code == "" {
			code = "HTTP " + strconv.Itoa(res.StatusCode)
		}
		return nil, &gateway.Rejection{Code: code, Message: e.Desc}
	}
	data, err := verify(cfg.Get("checksum_key"), e, checkResponse)
	if err != nil {
		return nil, fmt.Errorf("phản hồi payOS: %w", err)
	}
	return data, nil
}

// verify kiểm tra chữ ký của data. Chuỗi ký nối key=value không escape, nên
// check phải loại trước các giá trị có thể giả ranh giới giữa hai trường.
func verify(key string, e envelope, check func(map[string]any) error) (map[string]any, error) {
	var data map[string]any
	d := json.NewDecoder(bytes.NewReader(e.Data))
	d.UseNumber() // giữ nguyên số như payOS đã ký
	if err := d.Decode(&data); err != nil || data == nil {
		return nil, errors.New("thiếu data")
	}
	if err := check(data); err != nil {
		return nil, err
	}
	s, err := canonical(data)
	if err != nil {
		return nil, err
	}
	if key == "" || !hmac.Equal([]byte(mac(key, s)), []byte(e.Signature)) {
		return nil, gateway.ErrInvalidSignature
	}
	return data, nil
}

func canonical(data map[string]any) (string, error) {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(data)) {
		var s string
		switch v := data[k].(type) {
		case nil:
		case string:
			if s = v; v == "null" || v == "undefined" { // SDK JS coi như rỗng
				s = ""
			}
		case json.Number:
			s = v.String()
		default: // danh sách và bool: JSON, khoá sắp xếp, không escape HTML như JavaScript
			var b strings.Builder
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(v); err != nil {
				return "", err
			}
			s = strings.TrimSuffix(b.String(), "\n")
		}
		parts = append(parts, k+"="+s)
	}
	return strings.Join(parts, "&"), nil
}

var (
	keyPattern   = regexp.MustCompile(`\A[A-Za-z0-9_]+\z`)
	smuggledPair = regexp.MustCompile(`&[A-Za-z0-9_]+=`)
)

func badField(k string) error { return fmt.Errorf("trường %q không hợp lệ", k) }

func validKey(k string) bool { return keyPattern.MatchString(k) && k != "__proto__" }

func safeInt(v any) bool {
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	return err == nil && i >= -maxSafeInt && i <= maxSafeInt
}

// checkWebhook áp đúng các luật của SDK cho data của webhook.
func checkWebhook(data map[string]any) error {
	for k, v := range data {
		s, isText := v.(string)
		if !validKey(k) || (isText && strings.Contains(s, "=")) || (!isText && v != nil && !safeInt(v)) {
			return badField(k)
		}
	}
	for _, k := range []string{"orderCode", "amount"} {
		if !safeInt(data[k]) {
			return badField(k)
		}
	}
	for _, k := range []string{"description", "accountNumber", "reference", "transactionDateTime", "currency", "paymentLinkId", "code", "desc"} {
		if _, ok := data[k].(string); !ok {
			return badField(k)
		}
	}
	return nil
}

// checkResponse: giá trị là vô hướng hoặc danh sách; object chỉ được nằm trong danh sách.
func checkResponse(data map[string]any) error {
	scalar := func(v any) bool {
		switch v := v.(type) {
		case nil, bool, json.Number:
			return true
		case string:
			return !smuggledPair.MatchString(v)
		}
		return false
	}
	for k, v := range data {
		if !validKey(k) {
			return badField(k)
		}
		list, isList := v.([]any)
		if !isList {
			if !scalar(v) {
				return badField(k)
			}
			continue
		}
		for _, item := range list {
			obj, isObj := item.(map[string]any)
			if !isObj && !scalar(item) {
				return badField(k)
			}
			for f, fv := range obj {
				if !validKey(f) || !scalar(fv) {
					return badField(k + "." + f)
				}
			}
		}
	}
	return nil
}

func text(v any) string { s, _ := v.(string); return s }

// integer trả -1 khi v không phải số nguyên an toàn.
func integer(v any) int64 {
	if !safeInt(v) {
		return -1
	}
	n, _ := v.(json.Number).Int64()
	return n
}

func (*Provider) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	var e envelope
	if err := json.Unmarshal(r.Body, &e); err != nil {
		return gateway.Result{}, err
	}
	data, err := verify(cfg.Get("checksum_key"), e, checkWebhook)
	if err != nil {
		return gateway.Result{}, err
	}
	res := gateway.Result{Ref: strconv.FormatInt(integer(data["orderCode"]), 10), ProviderTxnID: text(data["reference"]), Status: gateway.StatusPaid,
		Amount: integer(data["amount"]), Currency: text(data["currency"]), RawCode: text(data["code"]), SingleTransfer: true}
	if res.RawCode != codeOK || res.Amount <= 0 {
		return res, gateway.ErrIgnored
	}
	return res, nil
}

// WebhookReply trả 200 cả khi không có giao dịch: lúc lưu URL webhook, payOS gọi
// thử với một đơn mẫu và chỉ chấp nhận URL nếu được trả lời thành công.
func (*Provider) WebhookReply(o gateway.Outcome) gateway.Reply {
	code := http.StatusOK
	switch o {
	case gateway.OutcomeError:
		code = http.StatusInternalServerError
	case gateway.OutcomeInvalidSignature:
		code = http.StatusUnauthorized
	case gateway.OutcomeBadRequest:
		code = http.StatusBadRequest
	}
	return gateway.Reply{Status: code, ContentType: "application/json", Body: fmt.Sprintf(`{"success":%t}`, code == http.StatusOK)}
}
