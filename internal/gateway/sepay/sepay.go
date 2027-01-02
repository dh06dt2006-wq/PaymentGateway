// Package sepay nối Cổng thanh toán SePay (QR chuyển khoản, QR NAPAS, thẻ quốc tế).
//
// Giao thức theo https://developer.sepay.vn/en/cong-thanh-toan: API/don-hang/form-thanh-toan,
// API/don-hang/chi-tiet-don-hang, API/giao-dich/huy-giao-dich, IPN và sandbox.
package sepay

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	liveURL     = "https://pgapi.sepay.vn"
	testURL     = "https://pgapi-sandbox.sepay.vn"
	liveForm    = "https://pay.sepay.vn"
	testForm    = "https://pay-sandbox.sepay.vn"
	maxResponse = 1 << 20
)

type Provider struct {
	client     *http.Client
	production bool
}

// New: production cấm môi trường thử, vì tiền thử sẽ được tính như tiền thật.
func New(production bool) *Provider { return NewWith(production, nil) }

// NewWith dùng đường truyền khác, cho test.
func NewWith(production bool, rt http.RoundTripper) *Provider {
	return &Provider{production: production, client: &http.Client{
		Transport:     rt,
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *Provider) Info() gateway.Info {
	return gateway.Info{
		Code: "sepay", Name: "SePay", Currencies: []string{"VND"},
		Fields: []gateway.Field{
			{Key: "merchant_id", Label: "Merchant ID", Required: true, Check: checkMerchant, Help: "SePay → Cổng thanh toán → Cấu hình → Thông tin đơn vị."},
			{Key: "secret_key", Label: "Secret Key", Secret: true, Required: true, Check: p.checkSecret, Help: "SePay chỉ hiện một lần lúc tạo. Mất thì phải tạo lại và nhập lại ở đây."},
			{Key: "ipn_secret", Label: "IPN Secret Key", Secret: true, Required: true, Check: checkIPNSecret,
				Help: "Tự đặt một chuỗi ngẫu nhiên từ 16 ký tự, rồi nhập đúng chuỗi đó ở SePay → Cổng thanh toán → Cấu hình → IPN, kiểu xác thực SECRET_KEY."},
			{Key: "endpoint", Label: "Địa chỉ API", Required: true, Check: p.checkEndpoint,
				Help: "Môi trường thử: " + testURL + ". Môi trường thật: " + liveURL + "."},
		},
	}
}

var merchantRE = regexp.MustCompile(`\A[A-Za-z0-9_-]{1,64}\z`)

func checkMerchant(v string) error {
	if !merchantRE.MatchString(v) { // dấu ":" làm lệch Basic Auth, dấu "," làm lệch chuỗi ký
		return errors.New("chỉ gồm chữ, số, gạch ngang và gạch dưới")
	}
	return nil
}

func (p *Provider) checkSecret(v string) error {
	if p.production && strings.HasPrefix(v, "spsk_test_") {
		return errors.New("không dùng khoá thử của SePay khi APP_ENV=production")
	}
	return nil
}

func checkIPNSecret(v string) error {
	if len(v) < 16 {
		return errors.New("cần ít nhất 16 ký tự")
	}
	return nil
}

func (p *Provider) checkEndpoint(v string) error {
	switch {
	case v == liveURL, v == testURL && !p.production:
		return nil
	case v == testURL:
		return errors.New("không dùng môi trường thử của SePay khi APP_ENV=production")
	}
	return errors.New("chỉ nhận " + liveURL + " hoặc " + testURL)
}

func (p *Provider) check(cfg gateway.Config) error {
	return errors.Join(p.checkEndpoint(cfg.Get("endpoint")), checkMerchant(cfg.Get("merchant_id")), p.checkSecret(cfg.Get("secret_key")))
}

// sign ký theo đúng thứ tự các trường trong tài liệu.
func sign(key string, fields [][2]string) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = f[0] + "=" + f[1]
	}
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(strings.Join(parts, ",")))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// CreatePayment gửi form thay cho trình duyệt: SePay kiểm tra chữ ký, tạo đơn rồi trả địa chỉ trang thanh toán trong
// Location. Nhờ vậy khách chỉ cần mở một link, và chữ ký sai bị phát hiện trước khi khách thấy.
func (p *Provider) CreatePayment(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	if err := p.check(cfg); err != nil {
		return gateway.Payment{}, err
	}
	amount, merchant := strconv.FormatInt(r.Amount, 10), cfg.Get("merchant_id")
	fields := [][2]string{{"order_amount", amount}, {"merchant", merchant}, {"currency", "VND"}, {"operation", "PURCHASE"},
		{"order_description", "Thanh toan " + r.Ref}, {"order_invoice_number", r.Ref},
		{"success_url", r.ReturnURL}, {"error_url", r.ReturnURL}, {"cancel_url", r.ReturnURL}}
	form := url.Values{"signature": {sign(cfg.Get("secret_key"), fields)}}
	for _, f := range fields {
		form.Set(f[0], f[1])
	}
	host := liveForm
	if cfg.Get("endpoint") == testURL {
		host = testForm
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/v1/checkout/init", strings.NewReader(form.Encode()))
	if err != nil {
		return gateway.Payment{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := p.client.Do(req)
	if err != nil {
		return gateway.Payment{}, err
	}
	defer res.Body.Close()
	if res.StatusCode >= http.StatusInternalServerError {
		return gateway.Payment{}, fmt.Errorf("SePay trả HTTP %d", res.StatusCode)
	}
	if res.StatusCode != http.StatusFound && res.StatusCode != http.StatusSeeOther { // sai chữ ký hay sai đơn vị đều là trang lỗi HTTP 200
		return gateway.Payment{}, &gateway.Rejection{Code: "HTTP " + strconv.Itoa(res.StatusCode), Message: "SePay không nhận đơn, hãy kiểm tra Merchant ID, Secret Key và môi trường"}
	}
	u, err := res.Location()
	if err != nil {
		return gateway.Payment{}, errors.New("SePay không trả link thanh toán")
	}
	q := u.Query()
	if u.Scheme+"://"+u.Host != host || q.Get("merchant") != merchant || q.Get("order_invoice_number") != r.Ref || q.Get("order_amount") != amount {
		return gateway.Payment{}, errors.New("SePay trả link không khớp yêu cầu")
	}
	return gateway.Payment{PayURL: u.String(), ProviderOrderID: q.Get("order_id")}, nil
}

// money nhận "50000.00", "50000" và 50000. VND không có phần lẻ, nên phần lẻ khác 0 là dữ liệu sai.
type money int64

var moneyRE = regexp.MustCompile(`\A"?([0-9]{1,15})(\.0{1,2})?"?\z`)

func (m *money) UnmarshalJSON(b []byte) error {
	v := moneyRE.FindSubmatch(b)
	if v == nil {
		return errors.New("số tiền không hợp lệ")
	}
	n, err := strconv.ParseInt(string(v[1]), 10, 64)
	*m = money(n)
	return err
}

type transaction struct {
	ID       string `json:"id"`
	Method   string `json:"payment_method"`
	Type     string `json:"transaction_type"`
	Amount   money  `json:"transaction_amount"`
	Currency string `json:"transaction_currency"`
	Status   string `json:"transaction_status"`
}

type order struct {
	OrderID      string        `json:"order_id"`
	Ref          string        `json:"order_invoice_number"`
	Status       string        `json:"order_status"`
	Amount       money         `json:"order_amount"`
	Currency     string        `json:"order_currency"`
	Transactions []transaction `json:"transactions"`
}

var errBody = errors.New("SePay trả nội dung không hợp lệ")

func (p *Provider) order(ctx context.Context, cfg gateway.Config, ref string) (o order, err error) {
	var e struct {
		Data *order `json:"data"`
	}
	if err := p.call(ctx, cfg, http.MethodGet, "/v1/order/detail/"+url.PathEscape(ref), nil, &e); err != nil {
		return o, err
	}
	if e.Data == nil || e.Data.Ref != ref || e.Data.Currency != "VND" {
		return o, errBody
	}
	for _, t := range e.Data.Transactions {
		if t.ID == "" || t.Currency != "VND" {
			return o, errBody
		}
	}
	return *e.Data, nil
}

// sum cộng các giao dịch đã được duyệt: tiền vào và tiền trả lại.
func (o order) sum() (in, back int64) {
	for _, t := range o.Transactions {
		switch {
		case t.Status != "APPROVED":
		case t.Type == "PAYMENT":
			in += int64(t.Amount)
		case t.Type == "VOID", t.Type == "REFUND":
			back += int64(t.Amount)
		}
	}
	return in, back
}

func (p *Provider) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	o, err := p.order(ctx, cfg, q.Ref)
	if isNotFound(err) {
		return gateway.Result{Ref: q.Ref, Status: gateway.StatusNotFound, Currency: "VND", RawCode: "404"}, nil
	}
	if err != nil {
		return gateway.Result{}, err
	}
	in, back := o.sum()
	if back > q.Refunded {
		return gateway.Result{}, gateway.ErrReversed
	}
	r := gateway.Result{Ref: o.Ref, ProviderTxnID: o.OrderID, Status: gateway.StatusPending, Amount: in, Currency: "VND", RawCode: o.Status}
	switch {
	case in > 0: // đơn đã huỷ mà vẫn có tiền vào thì không được bỏ qua
		r.Status = gateway.StatusPaid
	case o.Status == "CAPTURED":
		return gateway.Result{}, errors.New("SePay báo đã thu nhưng không có giao dịch nào được duyệt")
	case o.Status == "CANCELLED":
		r.Status = gateway.StatusFailed
	}
	return r, nil // trạng thái khác, kể cả trạng thái lạ: khách chưa trả xong
}

// ParseWebhook: IPN chỉ mang theo khoá, không có chữ ký cho nội dung. Khoá đúng cho biết phải hỏi lại đơn nào, còn số
// tiền và kết quả luôn lấy từ API (Unsigned).
func (*Provider) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	key := cfg.Get("ipn_secret")
	if key == "" || subtle.ConstantTimeCompare([]byte(key), []byte(r.Header.Get("X-Secret-Key"))) != 1 {
		return gateway.Result{}, gateway.ErrInvalidSignature
	}
	var e struct {
		Type  string `json:"notification_type"`
		Order order  `json:"order"`
	}
	if err := json.Unmarshal(r.Body, &e); err != nil {
		return gateway.Result{}, err
	}
	res := gateway.Result{Ref: e.Order.Ref, ProviderTxnID: e.Order.OrderID, Amount: int64(e.Order.Amount), Currency: e.Order.Currency, RawCode: e.Order.Status, Unsigned: true}
	switch e.Type {
	case "ORDER_PAID":
		res.Status = gateway.StatusPaid
	case "TRANSACTION_VOID":
		res.Status, res.Reversal = gateway.StatusPending, true
	default:
		return res, gateway.ErrIgnored
	}
	if res.Ref == "" || res.ProviderTxnID == "" {
		return gateway.Result{}, errors.New("IPN thiếu mã đơn")
	}
	return res, nil
}

// WebhookReply: SePay coi HTTP 200 là đã nhận. Đơn lạ cũng trả 200 vì tài khoản SePay có thể dùng chung với hệ thống khác.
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

func isNotFound(err error) bool {
	r, ok := errors.AsType[*gateway.Rejection](err)
	return ok && r.Code == "404"
}

// call: HTTP 4xx là SePay từ chối, chắc chắn không làm gì; các lỗi khác là chưa rõ kết quả.
func (p *Provider) call(ctx context.Context, cfg gateway.Config, method, path string, body, out any) error {
	if err := p.check(cfg); err != nil {
		return err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, cfg.Get("endpoint")+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.SetBasicAuth(cfg.Get("merchant_id"), cfg.Get("secret_key"))
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return err
	}
	if res.StatusCode >= 400 && res.StatusCode < 500 && json.Valid(raw) {
		var e struct {
			Message  string            `json:"message"`
			Messages map[string]string `json:"messages"`
		}
		_ = json.Unmarshal(raw, &e) // chỉ để lấy lời giải thích
		if e.Message == "" {
			e.Message = e.Messages["error"]
		}
		return &gateway.Rejection{Code: strconv.Itoa(res.StatusCode), Message: e.Message}
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("SePay trả HTTP %d", res.StatusCode)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errBody
	}
	return nil
}
