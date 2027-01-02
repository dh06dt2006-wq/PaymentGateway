package mock

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

var _ gateway.CardVault = (*Provider)(nil)

type card struct {
	setup  gateway.CardSetup
	secret string
	status gateway.Status
	method string
}

// Các thẻ giả lập, chọn trên trang lưu thẻ.
const (
	CardOK      = "mock_ok"
	CardDecline = "mock_decline" // luôn báo không đủ tiền
	CardExpired = "mock_expired" // từ chối mà thử lại vô ích
	CardTimeout = "mock_timeout" // đã trừ tiền nhưng mất phản hồi
	CardLost    = "mock_lost"    // yêu cầu không tới được cổng
)

var cardLast4 = map[string]string{CardOK: "4242", CardDecline: "0341", CardExpired: "0069", CardTimeout: "0119", CardLost: "0127"}

func (p *Provider) SetupCard(_ context.Context, cfg gateway.Config, r gateway.CardSetup) (gateway.CardSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.down[cfg.Get("secret")]; err != nil {
		return gateway.CardSession{}, err
	}
	p.cards[r.Ref] = &card{setup: r, secret: cfg.Get("secret"), status: gateway.StatusPending}
	return gateway.CardSession{ID: "MOCK-" + r.Ref, URL: p.payBase + r.Ref}, nil
}

// SaveCard giả lập khách nhập xong thẻ, không gửi webhook.
func (p *Provider) SaveCard(ref, method string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.cards[ref]
	if ok {
		c.status, c.method = gateway.StatusPaid, method
	}
	return ok
}

func (p *Provider) CardResult(_ context.Context, _ gateway.Config, id string) (gateway.CardResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ref, c := range p.cards {
		if id == "MOCK-"+ref {
			r := gateway.CardResult{Ref: ref, Status: c.status}
			if c.status == gateway.StatusPaid {
				r.Card = gateway.Card{Customer: "CUS-" + ref, Method: c.method}
				r.Brand, r.Last4, r.ExpMonth, r.ExpYear = "visa", cardLast4[c.method], 12, 2030
			}
			return r, nil
		}
	}
	return gateway.CardResult{}, errors.New("không có phiên lưu thẻ này")
}

func (p *Provider) ChargeCard(_ context.Context, cfg gateway.Config, r gateway.PaymentRequest, c gateway.Card) (string, gateway.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Charges++
	res := gateway.Result{Ref: r.Ref, ProviderTxnID: "MOCKTXN-" + r.Ref, Status: gateway.StatusPaid, Amount: r.Amount, Currency: r.Currency, RawCode: "paid"}
	switch c.Method {
	case CardOK, CardTimeout:
	case CardDecline:
		res.Status, res.RawCode = gateway.StatusFailed, "insufficient_funds"
	case CardExpired:
		res.Status, res.RawCode = gateway.StatusFailed, "expired_card"
	case CardLost:
		return "", gateway.Result{}, errors.New("mất kết nối")
	default:
		return "", gateway.Result{}, &gateway.Rejection{Code: "no_card", Message: "không có thẻ này"}
	}
	p.orders[r.Ref] = &order{req: r, secret: cfg.Get("secret"), status: res.Status, amount: r.Amount}
	if c.Method == CardTimeout {
		return "", gateway.Result{}, errors.New("hết thời gian chờ")
	}
	return "MOCK-" + r.Ref, res, nil
}

func (p *Provider) RemoveCard(_ context.Context, _ gateway.Config, c gateway.Card) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Removed = append(p.Removed, c.Customer)
	return nil
}

var cardPage = template.Must(template.New("").Parse(`<!doctype html><html lang="vi"><meta charset="utf-8">
<meta name="viewport" content="width=device-width"><title>Lưu thẻ giả lập</title>
<body style="font-family:system-ui;max-width:26rem;margin:3rem auto;padding:0 1rem">
<h1>Lưu thẻ giả lập</h1><form method="post" style="display:grid;gap:.6rem">
<button name="method" value="mock_ok">Lưu thẻ 4242 (trừ tiền được)</button>
<button name="method" value="mock_decline">Lưu thẻ 0341 (luôn không đủ tiền)</button>
<button name="method" value="mock_expired">Lưu thẻ 0069 (báo hết hạn)</button>
<button name="method" value="">Quay lại, không lưu</button></form>`))

func (p *Provider) serveCard(w http.ResponseWriter, r *http.Request, ref string, c card) {
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		cardPage.Execute(w, nil)
		return
	}
	if m := r.FormValue("method"); cardLast4[m] != "" {
		p.SaveCard(ref, m)
		body, _ := json.Marshal(payload{Ref: ref, CardSession: "MOCK-" + ref})
		if err := p.send(r.Context(), c.setup.NotifyURL, body, header(c.secret, body)); err != nil {
			http.Error(w, "gửi webhook lỗi: "+err.Error(), http.StatusBadGateway)
			return
		}
	}
	http.Redirect(w, r, c.setup.ReturnURL, http.StatusSeeOther)
}
