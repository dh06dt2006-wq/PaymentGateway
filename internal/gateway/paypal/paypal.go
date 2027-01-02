// Package paypal nối PayPal Checkout qua Orders v2, khách trả trên trang của PayPal.
//
// Giao thức theo https://developer.paypal.com/api/orders/v2/, https://developer.paypal.com/api/payments/v2/,
// https://developer.paypal.com/api/rest/webhooks/rest/ và https://developer.paypal.com/api/customer-disputes/v1/.
package paypal

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	liveURL     = "https://api-m.paypal.com"
	testURL     = "https://api-m.sandbox.paypal.com"
	maxResponse = 1 << 20
)

var (
	idRE      = regexp.MustCompile(`^[A-Z0-9]{8,36}$`) // mã đơn, khoản thu, lần hoàn
	webhookRE = regexp.MustCompile(`^[A-Za-z0-9]{8,50}$`)
	moneyRE   = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})\.([0-9]{2})$`)
	captureRE = regexp.MustCompile(`/v2/payments/captures/([A-Z0-9]{8,36})$`)
)

type token struct {
	value   string
	expires time.Time
}

type Provider struct {
	client     *http.Client
	production bool
	mu         sync.Mutex
	tokens     map[[32]byte]token // theo mã băm của địa chỉ và khoá
	certs      map[string]cert    // theo địa chỉ chứng thư
}

type cert struct {
	key         *rsa.PublicKey
	since, till time.Time
}

// New: production cấm địa chỉ thử, vì tiền thử sẽ được tính như tiền thật.
func New(production bool) *Provider { return NewWith(production, nil) }

// NewWith dùng đường truyền khác, cho test.
func NewWith(production bool, rt http.RoundTripper) *Provider {
	return &Provider{production: production, tokens: map[[32]byte]token{}, certs: map[string]cert{}, client: &http.Client{
		Transport:     rt,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *Provider) Info() gateway.Info {
	def := testURL
	if p.production {
		def = liveURL
	}
	return gateway.Info{
		Code: "paypal", Name: "PayPal", Currencies: []string{"USD"}, // PayPal không nhận VND
		Fields: []gateway.Field{
			{Key: "client_id", Label: "Client ID", Required: true},
			{Key: "client_secret", Label: "Client secret", Secret: true, Required: true,
				Help: "Của REST App trong PayPal Developer. Muốn biết khách khiếu nại thì bật thêm Customer disputes cho App."},
			// PayPal chỉ cấp mã này sau khi đã có URL webhook, tức là sau khi kênh được tạo.
			{Key: "webhook_id", Label: "Webhook ID", Check: checkWebhookID,
				Help: "Tạo kênh trước, khai báo URL webhook trong App rồi quay lại nhập. Chưa có mã này thì kênh chưa nhận thanh toán."},
			{Key: "endpoint", Label: "Địa chỉ API", Required: true, Default: def, Check: p.checkEndpoint,
				Help: "Thật: " + liveURL + ". Thử: " + testURL},
		},
	}
}

func checkWebhookID(v string) error {
	if !webhookRE.MatchString(v) {
		return errors.New("chỉ gồm chữ và số, lấy trong phần Webhooks của App")
	}
	return nil
}

func (p *Provider) checkEndpoint(v string) error {
	switch {
	case v == liveURL:
		return nil
	case v != testURL:
		return errors.New("phải là " + liveURL + " hoặc " + testURL)
	case p.production:
		return errors.New("không dùng địa chỉ thử của PayPal khi APP_ENV=production")
	}
	return nil
}

// money: số tiền trong hệ thống tính bằng cent, của PayPal là chuỗi có đúng hai số lẻ.
type money struct {
	Currency string `json:"currency_code"`
	Value    string `json:"value"`
}

func toMoney(cents int64, currency string) money {
	return money{currency, fmt.Sprintf("%d.%02d", cents/100, cents%100)}
}

func (m money) cents() (int64, error) {
	v := moneyRE.FindStringSubmatch(m.Value)
	if v == nil || m.Currency != "USD" {
		return 0, fmt.Errorf("PayPal trả số tiền lạ: %q %q", m.Value, m.Currency)
	}
	n, err := strconv.ParseInt(v[1]+v[2], 10, 64)
	return n, err
}

type link struct{ Href, Rel string }

type capture struct {
	ID       string
	Status   string
	Amount   money
	CustomID string `json:"custom_id"`
	Related  struct {
		IDs struct {
			OrderID string `json:"order_id"`
		} `json:"related_ids"`
	} `json:"supplementary_data"`
}

type order struct {
	ID     string
	Status string
	Intent string
	Links  []link
	Units  []struct {
		CustomID string `json:"custom_id"`
		Payments struct {
			Captures []capture
			Refunds  []refund
		}
	} `json:"purchase_units"`
}

func (p *Provider) CreatePayment(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	if cfg.Get("webhook_id") == "" {
		return gateway.Payment{}, &gateway.Rejection{Code: "config", Message: "kênh chưa có Webhook ID"}
	}
	var o order
	err := p.call(ctx, cfg, http.MethodPost, "/v2/checkout/orders", "order-"+r.Ref, map[string]any{
		"intent": "CAPTURE",
		"purchase_units": []any{map[string]any{
			"custom_id": r.Ref, "invoice_id": r.Ref, // invoice_id không lặp lại được nên PayPal cũng chặn thu hai lần
			"description": "Payment " + r.Ref, "amount": toMoney(r.Amount, r.Currency)}},
		"payment_source": map[string]any{"paypal": map[string]any{"experience_context": map[string]any{
			"return_url": r.ReturnURL, "cancel_url": r.ReturnURL, "user_action": "PAY_NOW",
			"shipping_preference": "NO_SHIPPING", "payment_method_preference": "IMMEDIATE_PAYMENT_REQUIRED"}}},
	}, &o)
	if err != nil {
		return gateway.Payment{}, err
	}
	host := "www.paypal.com"
	if cfg.Get("endpoint") == testURL {
		host = "www.sandbox.paypal.com"
	}
	for _, l := range o.Links {
		if l.Rel != "payer-action" && l.Rel != "approve" {
			continue
		}
		if u, err := url.Parse(l.Href); err == nil && u.Scheme == "https" && u.Host == host && u.User == nil && idRE.MatchString(o.ID) {
			return gateway.Payment{PayURL: l.Href, ProviderOrderID: o.ID}, nil
		}
	}
	return gateway.Payment{}, errors.New("PayPal trả link thanh toán không hợp lệ")
}

// order đọc một đơn và chỉ nhận đúng dạng đơn do adapter này tạo.
func (p *Provider) order(ctx context.Context, cfg gateway.Config, id string) (order, error) {
	var o order
	if !idRE.MatchString(id) {
		return o, errors.New("giao dịch chưa có mã đơn để hỏi PayPal")
	}
	if err := p.call(ctx, cfg, http.MethodGet, "/v2/checkout/orders/"+id, "", nil, &o); err != nil {
		return o, err
	}
	return o, o.check(id)
}

func (o order) check(id string) error {
	if o.ID != id || o.Intent != "CAPTURE" || len(o.Units) != 1 {
		return errors.New("PayPal trả đơn khác với đơn đã hỏi")
	}
	return nil
}

// result: APPROVED mới chỉ là khách đồng ý, tiền chỉ về khi có lệnh thu thành công.
func (o order) result() (gateway.Result, error) {
	u := o.Units[0]
	r := gateway.Result{Ref: u.CustomID, Status: gateway.StatusPending, RawCode: o.Status}
	for _, c := range u.Payments.Captures {
		switch c.Status {
		case "COMPLETED", "PARTIALLY_REFUNDED", "REFUNDED":
			n, err := c.Amount.cents()
			if err != nil || n == 0 || !idRE.MatchString(c.ID) {
				return gateway.Result{}, errors.Join(errors.New("PayPal báo đã thu nhưng thiếu số tiền hoặc mã"), err)
			}
			if r.Status == gateway.StatusPaid {
				return gateway.Result{}, errors.New("PayPal báo thu hai lần cho một đơn")
			}
			r.Status, r.Amount, r.Currency, r.ProviderTxnID, r.RawCode = gateway.StatusPaid, n, c.Amount.Currency, c.ID, c.Status
		case "PENDING", "DECLINED", "FAILED":
			if r.Status != gateway.StatusPaid {
				r.RawCode = c.Status
			}
		default:
			return gateway.Result{}, fmt.Errorf("PayPal trả trạng thái khoản thu lạ: %q", c.Status)
		}
	}
	if r.Status == gateway.StatusPaid {
		return r, nil
	}
	switch o.Status {
	case "CREATED", "SAVED", "PAYER_ACTION_REQUIRED":
	case "APPROVED":
		r.Approved = true
	case "VOIDED":
		r.Status = gateway.StatusFailed
	case "COMPLETED":
		if r.RawCode == "DECLINED" || r.RawCode == "FAILED" {
			r.Status = gateway.StatusFailed
		}
	default:
		return gateway.Result{}, fmt.Errorf("PayPal trả trạng thái đơn lạ: %q", o.Status)
	}
	return r, nil
}

func (p *Provider) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	o, err := p.order(ctx, cfg, q.ProviderOrderID)
	if r, ok := errors.AsType[*gateway.Rejection](err); ok && r.Code == "RESOURCE_NOT_FOUND" {
		return gateway.Result{Ref: q.Ref, Status: gateway.StatusNotFound, Currency: q.Currency, RawCode: r.Code}, nil
	}
	if err != nil {
		return gateway.Result{}, err
	}
	return o.result()
}

var _ gateway.Capturer = (*Provider)(nil)

// Capture ra lệnh thu tiền của đơn khách đã đồng ý. Lặp lại cùng mã yêu cầu không thu thêm lần nào.
func (p *Provider) Capture(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	if !idRE.MatchString(q.ProviderOrderID) {
		return gateway.Result{}, errors.New("giao dịch chưa có mã đơn để thu qua PayPal")
	}
	var o order
	err := p.call(ctx, cfg, http.MethodPost, "/v2/checkout/orders/"+q.ProviderOrderID+"/capture", "capture-"+q.Ref, struct{}{}, &o)
	if r, ok := errors.AsType[*gateway.Rejection](err); ok {
		switch r.Code {
		case "INSTRUMENT_DECLINED", "PAYER_ACTION_REQUIRED": // nguồn tiền không dùng được: khách chọn lại cách trả
			return gateway.Result{Ref: q.Ref, Status: gateway.StatusFailed, Currency: q.Currency, RawCode: r.Code}, nil
		case "ORDER_ALREADY_CAPTURED", "ORDER_NOT_APPROVED":
			r, err := p.Query(ctx, cfg, q)
			r.Approved = false
			return r, err
		}
	}
	if err != nil {
		return gateway.Result{}, err
	}
	if err := o.check(q.ProviderOrderID); err != nil {
		return gateway.Result{}, err
	}
	return o.result()
}

// call trả Rejection khi PayPal đã từ chối yêu cầu. Lỗi 5xx và 409 (yêu cầu trước còn đang chạy) là chưa rõ kết quả.
func (p *Provider) call(ctx context.Context, cfg gateway.Config, method, path, requestID string, in, out any) error {
	endpoint := cfg.Get("endpoint")
	if err := p.checkEndpoint(endpoint); err != nil {
		return err
	}
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return err
		}
	}
	for try := 0; ; try++ {
		tok, err := p.token(ctx, cfg, try > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Accept", "application/json")
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Prefer", "return=representation")
			req.Header.Set("PayPal-Request-Id", requestID)
		}
		status, body, err := p.send(req)
		switch {
		case err != nil:
			return err
		case status == http.StatusUnauthorized && try == 0: // mã truy cập bị thu hồi sớm; yêu cầu chắc chắn chưa chạy
			continue
		case status >= 200 && status < 300:
			if json.Unmarshal(body, out) != nil {
				return errors.New("PayPal trả nội dung không hợp lệ")
			}
			return nil
		}
		return failure(status, body)
	}
}

func (p *Provider) send(req *http.Request) (int, []byte, error) {
	res, err := p.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	return res.StatusCode, body, err
}

func failure(status int, body []byte) error {
	var e struct {
		Name, Message, Error string
		Description          string `json:"error_description"`
		Details              []struct{ Issue, Description string }
	}
	if status < 400 || status >= 500 || status == http.StatusConflict || json.Unmarshal(body, &e) != nil {
		return fmt.Errorf("PayPal trả HTTP %d", status)
	}
	r := &gateway.Rejection{Code: cmp.Or(e.Name, e.Error, strconv.Itoa(status)), Message: cmp.Or(e.Message, e.Description)}
	if len(e.Details) > 0 && e.Details[0].Issue != "" && e.Name != "RESOURCE_NOT_FOUND" {
		r.Code, r.Message = e.Details[0].Issue, cmp.Or(e.Details[0].Description, r.Message)
	}
	return r
}

func tokenKey(cfg gateway.Config) [32]byte {
	return sha256.Sum256([]byte(cfg.Get("endpoint") + "\n" + cfg.Get("client_id") + "\n" + cfg.Get("client_secret")))
}

// token lấy mã truy cập tạm của merchant, giữ trong bộ nhớ tới gần hết hạn.
func (p *Provider) token(ctx context.Context, cfg gateway.Config, fresh bool) (string, error) {
	key := tokenKey(cfg)
	p.mu.Lock()
	t := p.tokens[key]
	p.mu.Unlock()
	if !fresh && time.Now().Before(t.expires) {
		return t.value, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Get("endpoint")+"/v1/oauth2/token", strings.NewReader("grant_type=client_credentials"))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(cfg.Get("client_id"), cfg.Get("client_secret"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, body, err := p.send(req)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", failure(status, body)
	}
	var v struct {
		Token   string `json:"access_token"`
		Seconds int64  `json:"expires_in"`
	}
	if json.Unmarshal(body, &v) != nil || v.Token == "" {
		return "", errors.New("PayPal không cấp mã truy cập")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, old := range p.tokens {
		if time.Now().After(old.expires) {
			delete(p.tokens, k)
		}
	}
	p.tokens[key] = token{v.Token, time.Now().Add(time.Duration(v.Seconds)*time.Second - time.Minute)}
	return v.Token, nil
}
