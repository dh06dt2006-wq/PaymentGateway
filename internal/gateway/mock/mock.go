// Package mock giả lập một cổng thanh toán cho môi trường dev và test.
// Trạng thái chỉ nằm trong bộ nhớ. Không bao giờ bật ở production.
package mock

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"sync"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const signatureHeader = "X-Mock-Signature"

type order struct {
	req    gateway.PaymentRequest
	secret string
	status gateway.Status
	amount int64
	err    error // lỗi trả về khi hỏi
}

type Provider struct {
	payBase string
	client  *http.Client
	mu      sync.Mutex
	orders  map[string]*order
	down    map[string]error // khoá của kênh → lỗi khi tạo thanh toán
	cards   map[string]*card

	refunds    map[string]gateway.Status
	refundMode RefundMode
	reversals  map[string]*reversals

	Charges int      // số lần bị gọi trừ thẻ, cho test
	Refunds int      // số lần bị gọi hoàn tiền, cho test
	Removed []string // khách đã gỡ thẻ, cho test
}

func New(publicURL string) *Provider {
	return &Provider{
		payBase: publicURL + "/mock/pay/",
		client:  &http.Client{Timeout: 10 * time.Second},
		orders:  map[string]*order{},
		down:    map[string]error{},
		cards:   map[string]*card{},
	}
}

func (*Provider) Info() gateway.Info {
	return gateway.Info{
		Code: "mock", Name: "Cổng giả lập", Currencies: []string{"VND", "USD"},
		Fields: []gateway.Field{{Key: "secret", Label: "Khoá ký webhook", Secret: true, Required: true}},
	}
}

func (p *Provider) CreatePayment(_ context.Context, cfg gateway.Config, req gateway.PaymentRequest) (gateway.Payment, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.down[cfg.Get("secret")]; err != nil {
		return gateway.Payment{}, err
	}
	p.orders[req.Ref] = &order{req: req, secret: cfg.Get("secret"), status: gateway.StatusPending, amount: req.Amount}
	return gateway.Payment{PayURL: p.payBase + req.Ref, ProviderOrderID: "MOCK-" + req.Ref}, nil
}

type payload struct {
	Ref      string         `json:"ref"`
	TxnID    string         `json:"txn_id"`
	Status   gateway.Status `json:"status"`
	Amount   int64          `json:"amount"`
	Currency string         `json:"currency"`

	CardSession string `json:"card_session,omitempty"`
	Reversal    bool   `json:"reversal,omitempty"`
}

// Sign tạo body và header webhook, dùng chung cho trang giả lập và test.
func Sign(secret, ref string, status gateway.Status, amount int64, currency string) ([]byte, http.Header) {
	body, _ := json.Marshal(payload{Ref: ref, TxnID: "MOCKTXN-" + ref, Status: status, Amount: amount, Currency: currency})
	return body, header(secret, body)
}

func header(secret string, body []byte) http.Header {
	h := http.Header{"Content-Type": {"application/json"}}
	h.Set(signatureHeader, mac(secret, body))
	return h
}

func mac(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func (*Provider) ParseWebhook(cfg gateway.Config, r gateway.WebhookRequest) (gateway.Result, error) {
	if !hmac.Equal([]byte(mac(cfg.Get("secret"), r.Body)), []byte(r.Header.Get(signatureHeader))) {
		return gateway.Result{}, gateway.ErrInvalidSignature
	}
	var b payload
	if err := json.Unmarshal(r.Body, &b); err != nil {
		return gateway.Result{}, err
	}
	return gateway.Result{Ref: b.Ref, ProviderTxnID: b.TxnID, Status: b.Status, Amount: b.Amount,
		Currency: b.Currency, RawCode: string(b.Status), CardSession: b.CardSession, Reversal: b.Reversal}, nil
}

func (*Provider) WebhookReply(o gateway.Outcome) gateway.Reply {
	code := http.StatusOK
	switch o {
	case gateway.OutcomeError:
		code = http.StatusInternalServerError
	case gateway.OutcomeInvalidSignature:
		code = http.StatusUnauthorized
	case gateway.OutcomeBadRequest:
		code = http.StatusBadRequest
	case gateway.OutcomeNotFound:
		code = http.StatusNotFound
	}
	return gateway.Reply{Status: code, ContentType: "text/plain; charset=utf-8", Body: string(o)}
}

func (p *Provider) Query(_ context.Context, _ gateway.Config, q gateway.QueryRequest) (gateway.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	o, ok := p.orders[q.Ref]
	if !ok {
		return gateway.Result{Ref: q.Ref, Status: gateway.StatusNotFound}, nil
	}
	if o.err != nil {
		return gateway.Result{}, o.err
	}
	return gateway.Result{Ref: q.Ref, ProviderTxnID: "MOCKTXN-" + q.Ref, Status: o.status, Amount: o.amount,
		Currency: o.req.Currency, RawCode: string(o.status)}, nil
}

// FailCreate làm kênh dùng khoá này không tạo được thanh toán; err nil là hết lỗi.
func (p *Provider) FailCreate(secret string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down[secret] = err
}

// FailQuery làm các lần hỏi sau về đơn này trả lỗi.
func (p *Provider) FailQuery(ref string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.orders[ref].err = err
}

// SetStatus đặt trạng thái phía cổng mà không gửi webhook.
func (p *Provider) SetStatus(ref string, s gateway.Status, amount int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if o, ok := p.orders[ref]; ok {
		o.status, o.amount = s, amount
	}
}

var page = template.Must(template.New("").Parse(`<!doctype html><html lang="vi"><meta charset="utf-8">
<meta name="viewport" content="width=device-width"><title>Cổng giả lập</title>
<body style="font-family:system-ui;max-width:26rem;margin:3rem auto;padding:0 1rem">
<h1>Cổng giả lập</h1><p>Mã {{.Ref}}<br>Số tiền {{.Amount}} {{.Currency}}</p>
<form method="post" style="display:grid;gap:.6rem">
{{if .Paid}}<p>Khách đã trả. Giả lập việc xảy ra ở phía cổng:</p>
<button name="action" value="refund">Người bán hoàn một nửa trên trang của cổng</button>
<button name="action" value="dispute">Khách khiếu nại với ngân hàng</button>
<button name="action" value="won">Người bán thắng khiếu nại</button>
<button name="action" value="lost">Người bán thua khiếu nại</button>{{else}}
<button name="action" value="paid">Thanh toán thành công</button>
<button name="action" value="silent">Thành công nhưng không gửi webhook</button>
<button name="action" value="short">Trả thiếu một nửa</button>
<button name="action" value="failed">Huỷ thanh toán</button>{{end}}</form>`))

// ServeHTTP phục vụ trang thanh toán giả lập tại /mock/pay/{ref}.
func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	p.mu.Lock()
	o, ok := p.orders[ref]
	var cp order
	if ok {
		cp = *o
	}
	if c := p.cards[ref]; c != nil {
		saved := *c
		p.mu.Unlock()
		p.serveCard(w, r, ref, saved)
		return
	}
	p.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page.Execute(w, struct {
			gateway.PaymentRequest
			Paid bool
		}{cp.req, cp.status == gateway.StatusPaid})
		return
	}
	status, amount := gateway.StatusPaid, cp.req.Amount
	action := r.FormValue("action")
	if cp.status == gateway.StatusPaid && p.reverse(cp, action) {
		body, h := SignReversal(cp.secret, ref)
		if err := p.send(r.Context(), cp.req.NotifyURL, body, h); err != nil {
			http.Error(w, "gửi webhook lỗi: "+err.Error(), http.StatusBadGateway)
			return
		}
		http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
		return
	}
	switch action {
	case "paid", "silent":
	case "short":
		amount /= 2
	case "failed":
		status = gateway.StatusFailed
	default:
		http.Error(w, "action không hợp lệ", http.StatusBadRequest)
		return
	}
	p.SetStatus(ref, status, amount)
	if action != "silent" {
		if err := p.notify(r.Context(), cp, status, amount); err != nil {
			http.Error(w, "gửi webhook lỗi: "+err.Error(), http.StatusBadGateway)
			return
		}
	}
	http.Redirect(w, r, cp.req.ReturnURL, http.StatusSeeOther)
}

func (p *Provider) notify(ctx context.Context, o order, s gateway.Status, amount int64) error {
	body, h := Sign(o.secret, o.req.Ref, s, amount, o.req.Currency)
	return p.send(ctx, o.req.NotifyURL, body, h)
}

func (p *Provider) send(ctx context.Context, url string, body []byte, h http.Header) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header = h
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return nil
}
