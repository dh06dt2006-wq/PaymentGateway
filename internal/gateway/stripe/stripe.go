// Package stripe nối Stripe Checkout (trang thanh toán do Stripe dựng).
//
// Giao thức theo https://docs.stripe.com/api/checkout/sessions,
// https://docs.stripe.com/checkout/fulfillment và https://docs.stripe.com/webhooks.
package stripe

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	baseURL     = "https://api.stripe.com/v1"
	apiVersion  = "2026-12-16.endive"
	tolerance   = 5 * time.Minute
	minLifetime = 31 * time.Minute // Stripe đòi ít nhất 30 phút kể từ lúc họ nhận yêu cầu
	maxResponse = 1 << 20
)

var (
	keyRE     = regexp.MustCompile(`^(sk|rk)_(test|live)_[A-Za-z0-9]+$`)
	sessionRE = regexp.MustCompile(`^cs_(test|live)_[A-Za-z0-9]+$`)
	intentRE  = regexp.MustCompile(`^pi_[A-Za-z0-9]+$`)
	methodRE  = regexp.MustCompile(`^pm_[A-Za-z0-9]+$`)
)

type Provider struct {
	client     *http.Client
	production bool
}

// New: production cấm khoá thử, vì tiền thử sẽ được cộng như tiền thật.
func New(production bool) *Provider { return NewWith(production, nil) }

// NewWith dùng đường truyền khác, cho test.
func NewWith(production bool, rt http.RoundTripper) *Provider {
	return &Provider{production: production, client: &http.Client{
		Transport:     rt,
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *Provider) Info() gateway.Info {
	return gateway.Info{
		Code: "stripe", Name: "Stripe", Currencies: []string{"VND", "USD"},
		Fields: []gateway.Field{
			{Key: "secret_key", Label: "Secret key", Secret: true, Required: true, Check: p.checkKey,
				Help: "Bắt đầu bằng sk_ hoặc rk_. Khoá rk_ cần quyền ghi Checkout Sessions; để lưu thẻ và trừ định kỳ, thêm quyền ghi Customers, PaymentIntents, PaymentMethods và đọc SetupIntents; để hoàn tiền, thêm quyền ghi Refunds; để biết khách khiếu nại, thêm quyền đọc Disputes."},
			// Stripe chỉ cấp khoá này sau khi đã có URL webhook, tức là sau khi kênh được tạo.
			{Key: "webhook_secret", Label: "Webhook signing secret", Secret: true, Check: checkWebhookSecret,
				Help: "Bắt đầu bằng whsec_. Tạo kênh trước, khai báo URL webhook với Stripe rồi quay lại nhập. Chưa có khoá này thì kênh chưa nhận thanh toán."},
		},
	}
}

func (p *Provider) checkKey(v string) error {
	switch {
	case !keyRE.MatchString(v):
		return errors.New("phải là khoá bí mật dạng sk_test_, sk_live_, rk_test_ hoặc rk_live_")
	case p.production && !live(v):
		return errors.New("không dùng khoá thử của Stripe khi APP_ENV=production")
	}
	return nil
}

func checkWebhookSecret(v string) error {
	if !strings.HasPrefix(v, "whsec_") {
		return errors.New("phải bắt đầu bằng whsec_")
	}
	return nil
}

func live(key string) bool { return strings.Contains(key, "_live_") }

type session struct {
	ID                string `json:"id"`
	Object            string `json:"object"`
	ClientReferenceID string `json:"client_reference_id"`
	Mode              string `json:"mode"`
	Status            string `json:"status"`
	PaymentStatus     string `json:"payment_status"`
	AmountTotal       int64  `json:"amount_total"`
	Currency          string `json:"currency"`
	PaymentIntent     string `json:"payment_intent"`
	Livemode          bool   `json:"livemode"`
	URL               string `json:"url"`
	// Chỉ dùng khi lưu thẻ. RawMessage vì là chuỗi nếu không yêu cầu expand.
	Customer    string          `json:"customer"`
	SetupIntent json.RawMessage `json:"setup_intent"`
}

// result: chỉ payment_status=paid mới là đã có tiền. status=complete mà unpaid là
// phương thức trả chậm, tiền có thể về sau.
func (s session) result() (gateway.Result, error) {
	r := gateway.Result{Ref: s.ClientReferenceID, ProviderTxnID: s.PaymentIntent, Status: gateway.StatusPending,
		Amount: s.AmountTotal, Currency: strings.ToUpper(s.Currency), RawCode: s.Status + "/" + s.PaymentStatus}
	switch {
	case s.PaymentStatus == "paid":
		if s.AmountTotal <= 0 || s.Currency == "" || s.PaymentIntent == "" {
			return gateway.Result{}, errors.New("Stripe báo đã trả nhưng thiếu số tiền hoặc mã thanh toán")
		}
		r.Status = gateway.StatusPaid
	case s.PaymentStatus != "unpaid":
		return gateway.Result{}, fmt.Errorf("Stripe trả payment_status lạ: %q", s.PaymentStatus)
	case s.Status == "expired":
		r.Status = gateway.StatusFailed
	}
	return r, nil
}

func (p *Provider) CreatePayment(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest) (gateway.Payment, error) {
	if cfg.Get("webhook_secret") == "" {
		return gateway.Payment{}, &gateway.Rejection{Code: "config", Message: "kênh chưa có Webhook signing secret"}
	}
	expires := r.ExpiresAt
	if t := r.CreatedAt.Add(minLifetime); expires.Before(t) {
		expires = t
	}
	name := "Nap tien " + r.Ref
	s, err := p.session(ctx, cfg, http.MethodPost, "", r.Ref, url.Values{
		"mode":                                          {"payment"},
		"client_reference_id":                           {r.Ref},
		"line_items[0][quantity]":                       {"1"},
		"line_items[0][price_data][currency]":           {strings.ToLower(r.Currency)},
		"line_items[0][price_data][unit_amount]":        {strconv.FormatInt(r.Amount, 10)},
		"line_items[0][price_data][product_data][name]": {name},
		"payment_intent_data[description]":              {name},
		"payment_intent_data[metadata][ref]":            {r.Ref}, // để có mã trong báo cáo xuất từ Stripe
		"adaptive_pricing[enabled]":                     {"false"},
		"success_url":                                   {r.ReturnURL},
		"cancel_url":                                    {r.ReturnURL},
		"expires_at":                                    {strconv.FormatInt(expires.Unix(), 10)},
	})
	if err != nil {
		return gateway.Payment{}, err
	}
	// Tên miền có thể là của merchant (Custom Domains) nên chỉ kiểm tra HTTPS.
	if u, err := url.Parse(s.URL); err != nil || u.Scheme != "https" || u.Host == "" {
		return gateway.Payment{}, errors.New("Stripe trả link thanh toán không hợp lệ")
	}
	return gateway.Payment{PayURL: s.URL, ProviderOrderID: s.ID}, nil
}

// verify kiểm tra header Stripe-Signature. Có thể có nhiều v1 trong lúc đổi khoá.
func verify(secret, header string, body []byte, now time.Time) bool {
	var ts string
	var sigs []string
	for part := range strings.SplitSeq(header, ",") {
		switch k, v, _ := strings.Cut(strings.TrimSpace(part), "="); k {
		case "t":
			ts = v
		case "v1":
			sigs = append(sigs, v)
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || secret == "" || now.Sub(time.Unix(sec, 0)).Abs() > tolerance {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	want := []byte(hex.EncodeToString(m.Sum(nil)))
	ok := false
	for _, s := range sigs {
		ok = hmac.Equal(want, []byte(s)) || ok
	}
	return ok
}

func (p *Provider) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	if !verify(cfg.Get("webhook_secret"), r.Header.Get("Stripe-Signature"), r.Body, time.Now()) {
		return gateway.Result{}, gateway.ErrInvalidSignature
	}
	if err := p.checkKey(cfg.Get("secret_key")); err != nil {
		return gateway.Result{}, err
	}
	var e struct {
		Type     string
		Livemode bool
		Data     struct{ Object json.RawMessage }
	}
	if err := json.Unmarshal(r.Body, &e); err != nil {
		return gateway.Result{}, err
	}
	switch {
	case reversalEvents[e.Type]:
	case e.Type == "checkout.session.completed", e.Type == "checkout.session.async_payment_succeeded", e.Type == "checkout.session.async_payment_failed", e.Type == "checkout.session.expired":
	default:
		return gateway.Result{}, gateway.ErrIgnored
	}
	if e.Livemode != live(cfg.Get("secret_key")) {
		return gateway.Result{}, errors.New("sự kiện Stripe khác môi trường (thử/thật) với khoá của kênh")
	}
	if reversalEvents[e.Type] {
		var o struct {
			PaymentIntent string `json:"payment_intent"`
		}
		if err := json.Unmarshal(e.Data.Object, &o); err != nil {
			return gateway.Result{}, err
		}
		if !intentRE.MatchString(o.PaymentIntent) { // thu qua cách khác, không phải của hệ thống này
			return gateway.Result{}, gateway.ErrIgnored
		}
		return gateway.Result{ProviderTxnID: o.PaymentIntent, Reversal: true}, nil
	}
	var s session
	if err := json.Unmarshal(e.Data.Object, &s); err != nil {
		return gateway.Result{}, err
	}
	// Tài khoản Stripe có thể dùng chung với hệ thống khác, kể cả thu định kỳ.
	if s.Object == "checkout.session" && s.Mode == "setup" && strings.HasPrefix(s.ClientReferenceID, "card_") && sessionRE.MatchString(s.ID) {
		return gateway.Result{Ref: s.ClientReferenceID, CardSession: s.ID}, nil
	}
	if s.Object != "checkout.session" || s.Mode != "payment" || s.ClientReferenceID == "" {
		return gateway.Result{}, gateway.ErrIgnored
	}
	res, err := s.result()
	if err == nil && e.Type == "checkout.session.async_payment_failed" && res.Status == gateway.StatusPending {
		res.Status = gateway.StatusFailed
	}
	return res, err
}

// WebhookReply: mã ngoài 2xx khiến Stripe gửi lại tới ba ngày, nên chỉ dùng khi gửi
// lại có ích hoặc để lỗi cấu hình hiện trong trang của Stripe.
func (*Provider) WebhookReply(o gateway.Outcome) gateway.Reply {
	code := http.StatusOK
	switch o {
	case gateway.OutcomeError:
		code = http.StatusInternalServerError
	case gateway.OutcomeInvalidSignature, gateway.OutcomeBadRequest:
		code = http.StatusBadRequest
	}
	return gateway.Reply{Status: code, ContentType: "application/json", Body: fmt.Sprintf(`{"result":%q}`, o)}
}

func (p *Provider) Query(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	if q.Card.Customer != "" {
		return p.queryCharge(ctx, cfg, q)
	}
	if !sessionRE.MatchString(q.ProviderOrderID) {
		return gateway.Result{}, errors.New("giao dịch chưa có mã Checkout Session để hỏi Stripe")
	}
	s, err := p.session(ctx, cfg, http.MethodGet, "/"+q.ProviderOrderID, "", nil)
	if r, ok := errors.AsType[*gateway.Rejection](err); ok && r.Code == "resource_missing" {
		return gateway.Result{Ref: q.Ref, Status: gateway.StatusNotFound, Currency: q.Currency, RawCode: r.Code}, nil
	}
	if err != nil {
		return gateway.Result{}, err
	}
	if s.ID != q.ProviderOrderID {
		return gateway.Result{}, errors.New("Stripe trả Checkout Session khác")
	}
	return s.result()
}

func (p *Provider) session(ctx context.Context, cfg gateway.Config, method, path, idempotency string, form url.Values) (s session, err error) {
	if err := p.call(ctx, cfg, method, "/checkout/sessions"+path, idempotency, form, &s); err != nil {
		return session{}, err
	}
	if s.Object != "checkout.session" || !sessionRE.MatchString(s.ID) || s.Livemode != live(cfg.Get("secret_key")) {
		return session{}, errInvalidBody
	}
	return s, nil
}

var errInvalidBody = errors.New("Stripe trả nội dung không hợp lệ")

// call trả Rejection khi Stripe đã từ chối yêu cầu. Lỗi 5xx không phải Rejection vì
// tài liệu yêu cầu coi là chưa rõ kết quả.
func (p *Provider) call(ctx context.Context, cfg gateway.Config, method, path, idempotency string, form url.Values, out any) error {
	key := cfg.Get("secret_key")
	if err := p.checkKey(key); err != nil {
		return err
	}
	target, payload := baseURL+path, form.Encode()
	if method != http.MethodPost && payload != "" {
		target, payload = target+"?"+payload, ""
	}
	req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Stripe-Version", apiVersion)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if idempotency != "" {
			req.Header.Set("Idempotency-Key", idempotency)
		}
	}
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponse))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Type, Code, Message string
				DeclineCode         string        `json:"decline_code"`
				PaymentIntent       paymentIntent `json:"payment_intent"`
			}
		}
		if res.StatusCode >= 500 || json.Unmarshal(body, &e) != nil || e.Error.Type == "" {
			return fmt.Errorf("Stripe trả HTTP %d", res.StatusCode)
		}
		if e.Error.Type == "card_error" {
			return &cardError{code: cmp.Or(e.Error.DeclineCode, e.Error.Code, "card_error"), intent: e.Error.PaymentIntent.ID}
		}
		code := e.Error.Code
		if code == "" {
			code = strconv.Itoa(res.StatusCode)
		}
		return &gateway.Rejection{Code: code, Message: e.Error.Message}
	}
	if json.Unmarshal(body, out) != nil {
		return errInvalidBody
	}
	return nil
}
