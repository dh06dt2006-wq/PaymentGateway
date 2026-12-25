package stripe

// Lưu thẻ và trừ tiền khi khách vắng mặt, theo
// https://docs.stripe.com/payments/checkout/save-and-reuse.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.CardVault = (*Provider)(nil)

type cardError struct{ code, intent string }

func (e *cardError) Error() string { return "thẻ bị từ chối: " + e.code }

type paymentIntent struct {
	ID               string            `json:"id"`
	Object           string            `json:"object"`
	Status           string            `json:"status"`
	AmountReceived   int64             `json:"amount_received"`
	Currency         string            `json:"currency"`
	Livemode         bool              `json:"livemode"`
	Metadata         map[string]string `json:"metadata"`
	LastPaymentError struct {
		Code        string `json:"code"`
		DeclineCode string `json:"decline_code"`
	} `json:"last_payment_error"`
}

// result chỉ dùng cho PaymentIntent do ChargeCard tạo: không ai có client_secret để
// trả tiếp, nên mọi trạng thái đòi khách thao tác đều là thất bại.
func (pi paymentIntent) result(ref string, liveKey bool) (gateway.Result, error) {
	r := gateway.Result{Ref: ref, ProviderTxnID: pi.ID, Amount: pi.AmountReceived, Currency: strings.ToUpper(pi.Currency), RawCode: pi.Status}
	if pi.Object != "payment_intent" || !intentRE.MatchString(pi.ID) || pi.Livemode != liveKey || pi.Metadata["ref"] != ref {
		return gateway.Result{}, errInvalidBody
	}
	switch pi.Status {
	case "succeeded":
		if pi.AmountReceived <= 0 || pi.Currency == "" {
			return gateway.Result{}, errInvalidBody
		}
		r.Status = gateway.StatusPaid
	case "processing":
		r.Status = gateway.StatusPending
	case "requires_action":
		r.Status, r.RawCode = gateway.StatusFailed, "authentication_required"
	case "requires_payment_method", "canceled":
		r.Status = gateway.StatusFailed
		if c := pi.LastPaymentError.DeclineCode; c != "" {
			r.RawCode = c
		} else if c := pi.LastPaymentError.Code; c != "" {
			r.RawCode = c
		}
	default:
		return gateway.Result{}, errors.New("Stripe trả trạng thái lạ: " + pi.Status)
	}
	return r, nil
}

func (p *Provider) SetupCard(ctx context.Context, cfg gateway.Config, r gateway.CardSetup) (gateway.CardSession, error) {
	if cfg.Get("webhook_secret") == "" {
		return gateway.CardSession{}, &gateway.Rejection{Code: "config", Message: "kênh chưa có Webhook signing secret"}
	}
	var c struct{ ID string }
	if err := p.call(ctx, cfg, http.MethodPost, "/customers", r.Ref+"-customer", url.Values{"metadata[ref]": {r.Ref}}, &c); err != nil {
		return gateway.CardSession{}, err
	}
	if !strings.HasPrefix(c.ID, "cus_") {
		return gateway.CardSession{}, errInvalidBody
	}
	s, err := p.session(ctx, cfg, http.MethodPost, "", r.Ref, url.Values{
		"mode":                            {"setup"},
		"customer":                        {c.ID},
		"client_reference_id":             {r.Ref},
		"allowed_payment_method_types[0]": {"card"},
		"success_url":                     {r.ReturnURL},
		"cancel_url":                      {r.ReturnURL},
		"expires_at":                      {strconv.FormatInt(r.CreatedAt.Add(minLifetime).Unix(), 10)},
	})
	if err != nil {
		return gateway.CardSession{}, err
	}
	if u, err := url.Parse(s.URL); err != nil || u.Scheme != "https" || u.Host == "" {
		return gateway.CardSession{}, errors.New("Stripe trả link lưu thẻ không hợp lệ")
	}
	return gateway.CardSession{ID: s.ID, URL: s.URL}, nil
}

func (p *Provider) CardResult(ctx context.Context, cfg gateway.Config, id string) (gateway.CardResult, error) {
	if !sessionRE.MatchString(id) {
		return gateway.CardResult{}, errors.New("mã phiên lưu thẻ không hợp lệ")
	}
	s, err := p.session(ctx, cfg, http.MethodGet, "/"+id, "", url.Values{"expand[]": {"setup_intent.payment_method"}})
	if err != nil {
		return gateway.CardResult{}, err
	}
	if s.ID != id || s.Mode != "setup" {
		return gateway.CardResult{}, errors.New("Stripe trả Checkout Session khác")
	}
	r := gateway.CardResult{Ref: s.ClientReferenceID, Status: gateway.StatusPending}
	switch s.Status {
	case "expired":
		r.Status = gateway.StatusFailed
		return r, nil
	case "complete":
	default:
		return r, nil
	}
	var si struct {
		Status        string
		PaymentMethod struct {
			ID   string
			Card struct {
				Brand, Last4 string
				ExpMonth     int `json:"exp_month"`
				ExpYear      int `json:"exp_year"`
			}
		} `json:"payment_method"`
	}
	if err := json.Unmarshal(s.SetupIntent, &si); err != nil {
		return gateway.CardResult{}, errInvalidBody
	}
	if si.Status != "succeeded" {
		return r, nil
	}
	m := si.PaymentMethod
	if !methodRE.MatchString(m.ID) || !strings.HasPrefix(s.Customer, "cus_") || m.Card.Last4 == "" {
		return gateway.CardResult{}, errInvalidBody
	}
	r.Status, r.Card = gateway.StatusPaid, gateway.Card{Customer: s.Customer, Method: m.ID}
	r.Brand, r.Last4, r.ExpMonth, r.ExpYear = m.Card.Brand, m.Card.Last4, m.Card.ExpMonth, m.Card.ExpYear
	return r, nil
}

func (p *Provider) ChargeCard(ctx context.Context, cfg gateway.Config, r gateway.PaymentRequest, c gateway.Card) (string, gateway.Result, error) {
	var pi paymentIntent
	err := p.call(ctx, cfg, http.MethodPost, "/payment_intents", r.Ref, url.Values{
		"amount":                          {strconv.FormatInt(r.Amount, 10)},
		"currency":                        {strings.ToLower(r.Currency)},
		"customer":                        {c.Customer},
		"payment_method":                  {c.Method},
		"allowed_payment_method_types[0]": {"card"},
		"off_session":                     {"true"},
		"confirm":                         {"true"},
		"description":                     {"Nap tien " + r.Ref},
		"metadata[ref]":                   {r.Ref},
	}, &pi)
	if ce, ok := errors.AsType[*cardError](err); ok {
		return ce.intent, gateway.Result{Ref: r.Ref, ProviderTxnID: ce.intent, Status: gateway.StatusFailed, Currency: r.Currency, RawCode: ce.code}, nil
	}
	if err != nil {
		return "", gateway.Result{}, err
	}
	res, err := pi.result(r.Ref, live(cfg.Get("secret_key")))
	return pi.ID, res, err
}

// queryCharge tra một lần trừ thẻ. Chưa có mã (mất phản hồi lúc tạo) thì tìm trong
// các PaymentIntent của khách, thay vì gửi lại yêu cầu và có thể trừ thêm lần nữa.
func (p *Provider) queryCharge(ctx context.Context, cfg gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	isLive := live(cfg.Get("secret_key"))
	if intentRE.MatchString(q.ProviderOrderID) {
		var pi paymentIntent
		if err := p.call(ctx, cfg, http.MethodGet, "/payment_intents/"+q.ProviderOrderID, "", nil, &pi); err != nil {
			return gateway.Result{}, err
		}
		return pi.result(q.Ref, isLive)
	}
	var list struct {
		Object  string
		Data    []paymentIntent
		HasMore bool `json:"has_more"`
	}
	if err := p.call(ctx, cfg, http.MethodGet, "/payment_intents", "", url.Values{"customer": {q.Card.Customer}, "limit": {"100"},
		"created[gte]": {strconv.FormatInt(q.CreatedAt.Add(-10*time.Minute).Unix(), 10)}, "created[lte]": {strconv.FormatInt(q.CreatedAt.Add(10*time.Minute).Unix(), 10)}}, &list); err != nil {
		return gateway.Result{}, err
	}
	for _, pi := range list.Data {
		if pi.Metadata["ref"] == q.Ref {
			return pi.result(q.Ref, isLive)
		}
	}
	if list.Object != "list" || list.HasMore {
		return gateway.Result{}, errInvalidBody
	}
	return gateway.Result{Ref: q.Ref, Status: gateway.StatusNotFound, Currency: q.Currency, RawCode: "not_found"}, nil
}

func (p *Provider) RemoveCard(ctx context.Context, cfg gateway.Config, c gateway.Card) error {
	if !methodRE.MatchString(c.Method) {
		return errors.New("mã thẻ không hợp lệ")
	}
	var m struct{ ID, Customer string }
	err := p.call(ctx, cfg, http.MethodPost, "/payment_methods/"+c.Method+"/detach", "", nil, &m)
	if _, rejected := errors.AsType[*gateway.Rejection](err); !rejected {
		return err
	}
	// Bị từ chối có thể vì thẻ đã được gỡ từ trước, ví dụ trong trang của Stripe.
	gerr := p.call(ctx, cfg, http.MethodGet, "/payment_methods/"+c.Method, "", nil, &m)
	if r, ok := errors.AsType[*gateway.Rejection](gerr); (ok && r.Code == "resource_missing") || (gerr == nil && m.ID == c.Method && m.Customer == "") {
		return nil
	}
	return err
}
