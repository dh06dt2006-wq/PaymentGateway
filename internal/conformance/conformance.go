// Package conformance kiểm tra một plugin hay ứng dụng tích hợp, viết bằng ngôn ngữ nào cũng
// được: đóng vai core giả, cố tình gây lỗi rồi xem ứng dụng có giao hàng đúng một lần, đúng
// đơn đã trả hay không. Cách nối ứng dụng vào bộ kiểm thử nằm ở docs/INTEGRATION.md.
package conformance

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

// Khoá cố định, chỉ dùng với core giả.
const (
	KeyID         = "KITKEYID"
	APIKey        = "pgs_" + KeyID + "_chi-dung-cho-bo-kiem-thu"
	WebhookSecret = "whsec_chi-dung-cho-bo-kiem-thu"
)

type Config struct {
	App     string        // gốc của hai địa chỉ thử /orders trên ứng dụng
	Webhook string        // nơi plugin nhận webhook
	Quiet   time.Duration // chờ bao lâu để chắc ứng dụng không giao hàng sai
	Settle  time.Duration // chờ tối đa bao lâu cho ứng dụng giao hàng đúng
}

type Result struct {
	Name string
	Err  error
}

type fault int

const (
	none         fault = iota
	lostResponse       // tạo xong nhưng đứt kết nối trước khi trả lời
	earlyWebhook       // khách trả xong, webhook tới trước cả câu trả lời tạo thanh toán
	serverError
)

type entry struct {
	payment.PaymentView
}

type Kit struct {
	cfg    Config
	base   string
	client *http.Client

	mu       sync.Mutex
	payments []*entry
	nonces   map[string]bool
	next     fault
	problems []string // lỗi của ứng dụng thấy từ phía core
	early    int      // mã trả lời của webhook tới sớm
}

// New: base là địa chỉ ứng dụng dùng để gọi core giả.
func New(base string, cfg Config) *Kit {
	cfg.App = strings.TrimSuffix(cfg.App, "/")
	cfg.Quiet, cfg.Settle = cmp.Or(cfg.Quiet, time.Second), cmp.Or(cfg.Settle, 10*time.Second)
	return &Kit{cfg: cfg, base: strings.TrimSuffix(base, "/"), nonces: map[string]bool{},
		client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// ---- Core giả ----

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, status int, code, msg string) {
	reply(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func (k *Kit) problem(format string, args ...any) {
	k.problems = append(k.problems, fmt.Sprintf(format, args...))
}

// signed kiểm tra chữ ký như core thật. Gọi khi đang giữ mu.
func (k *Kit) signed(r *http.Request, body []byte) string {
	h := r.Header
	if strings.HasPrefix(h.Get("Authorization"), "Bearer ") {
		return "gửi thẳng API key trong Authorization thay vì ký"
	}
	ts, nonce := h.Get("X-Timestamp"), h.Get("X-Nonce")
	n, err := strconv.ParseInt(ts, 10, 64)
	switch d := time.Since(time.Unix(n, 0)); {
	case h.Get("X-Key-Id") != KeyID:
		return "X-Key-Id phải là phần giữa của API key"
	case err != nil || d > 5*time.Minute || d < -5*time.Minute:
		return "X-Timestamp phải là số giây Unix hiện tại"
	case len(nonce) < 16 || len(nonce) > 64:
		return "X-Nonce phải dài 16 đến 64 ký tự"
	case k.nonces[nonce]:
		return "X-Nonce bị dùng lại; mỗi lần gửi, kể cả gửi lại, phải có nonce mới"
	case h.Get("X-Signature") != payment.SignRequest(APIKey, ts, nonce, r.Method, r.RequestURI, body):
		return "X-Signature sai"
	}
	k.nonces[nonce] = true
	return ""
}

func (k *Kit) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	k.mu.Lock()
	defer k.mu.Unlock()
	if why := k.signed(r, body); why != "" {
		k.problem("%s %s: %s", r.Method, r.URL.Path, why)
		refuse(w, http.StatusUnauthorized, payment.CodeUnauthorized, why)
		return
	}
	id, isGet := strings.CutPrefix(r.URL.Path, "/api/v1/payments/")
	switch {
	case r.Method == "POST" && r.URL.Path == "/api/v1/payments":
		k.create(w, r, body)
	case r.Method == "GET" && isGet:
		for _, e := range k.payments {
			if e.ID == id {
				reply(w, http.StatusOK, e.PaymentView)
				return
			}
		}
		refuse(w, http.StatusNotFound, payment.CodeNotFound, "không có thanh toán này")
	default:
		refuse(w, http.StatusNotFound, payment.CodeNotFound, "bộ kiểm thử không có địa chỉ này")
	}
}

func (k *Kit) create(w http.ResponseWriter, r *http.Request, body []byte) {
	var req payment.PaymentRequest
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil || req.RequestID == "" || req.Amount <= 0 || req.Currency == "" {
		k.problem("nội dung tạo thanh toán không hợp lệ: %s", body)
		refuse(w, http.StatusBadRequest, payment.CodeInvalid, "cần request_id, amount, currency")
		return
	}
	f := k.next
	k.next = none
	if f == serverError {
		refuse(w, http.StatusInternalServerError, "internal", "lỗi hệ thống")
		return
	}
	for _, e := range k.payments {
		if e.RequestID != req.RequestID {
			continue
		}
		if e.Amount != req.Amount || e.Currency != req.Currency {
			k.problem("dùng lại request_id %q với nội dung khác", req.RequestID)
			refuse(w, http.StatusConflict, payment.CodeConflict, "request_id đã dùng cho yêu cầu khác")
			return
		}
		reply(w, http.StatusOK, e.PaymentView)
		return
	}
	now := time.Now().UTC().Truncate(time.Second)
	id := "pay_" + rand.Text()
	e := &entry{PaymentView: payment.PaymentView{ID: id, RequestID: req.RequestID, Status: "pending", Amount: req.Amount, Currency: req.Currency,
		AccountRef: req.AccountRef, Description: req.Description, CheckoutURL: k.base + "/pay/" + id, CreatedAt: now, ExpiresAt: now.Add(30 * time.Minute)}}
	k.payments = append(k.payments, e)
	switch f {
	case lostResponse:
		if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
			c.Close()
			return
		}
		panic(http.ErrAbortHandler)
	case earlyWebhook:
		pay(e, e.Amount)
		m := newEvent("payment.paid", e.PaymentView)
		// Nhả khoá để ứng dụng hỏi lại được; ứng dụng một luồng sẽ không kịp trả lời, khi đó gửi lại sau.
		k.mu.Unlock()
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		code, _ := k.send(ctx, m, m.sign(time.Now()))
		cancel()
		k.mu.Lock()
		k.early = code
	}
	reply(w, http.StatusCreated, e.PaymentView)
}

func pay(e *entry, amount int64) {
	now := time.Now().UTC().Truncate(time.Second)
	e.Status, e.PaidAmount, e.PaidAt = "paid", &amount, &now
}

// ---- Webhook ----

type event string

func newEvent(typ string, p payment.PaymentView) event {
	p.CheckoutURL = ""
	b, _ := json.Marshal(p)
	var data map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	d.Decode(&data)
	data["truong_moi"] = "core có thể thêm trường, plugin phải bỏ qua trường lạ"
	b, _ = json.Marshal(map[string]any{"event_id": "evt_" + rand.Text(), "type": typ, "created_at": time.Now().UTC(), "data": data})
	return event(b)
}

func (m event) sign(t time.Time) string { return notify.Sign(t, string(m), WebhookSecret) }

func (k *Kit) send(ctx context.Context, m event, sig string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", k.cfg.Webhook, strings.NewReader(string(m)))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Signature", sig)
	res, err := k.client.Do(req)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

func ok(code int) bool { return code >= 200 && code < 300 }

// deliver gửi như core thật: không nhận được 2xx thì gửi lại.
func (k *Kit) deliver(ctx context.Context, m event) error {
	var code int
	var err error
	for i := range 3 {
		if i > 0 {
			sleep(ctx, k.cfg.Quiet)
		}
		if code, err = k.send(ctx, m, m.sign(time.Now())); err == nil && ok(code) {
			return nil
		}
	}
	return fmt.Errorf("webhook đúng nhưng ứng dụng không trả 2xx (mã %d, %v)", code, err)
}

// ---- Điều khiển ứng dụng ----

type order struct {
	ID       string `json:"order_id"`
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

type orderState struct {
	Paid      bool `json:"paid"`
	TimesPaid int  `json:"times_paid"`
}

func newOrder(amount int64, currency string) order {
	return order{"kit-" + rand.Text()[:10], amount, currency}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (k *Kit) checkout(ctx context.Context, o order) (checkoutURL string, err error) {
	b, _ := json.Marshal(o)
	req, err := http.NewRequestWithContext(ctx, "POST", k.cfg.App+"/orders", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := k.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if !ok(res.StatusCode) {
		return "", fmt.Errorf("POST /orders trả %d", res.StatusCode)
	}
	var out struct {
		CheckoutURL string `json:"checkout_url"`
	}
	err = json.NewDecoder(res.Body).Decode(&out)
	return out.CheckoutURL, err
}

func (k *Kit) state(ctx context.Context, o order) (s orderState, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", k.cfg.App+"/orders/"+url.PathEscape(o.ID), nil)
	if err != nil {
		return s, err
	}
	res, err := k.client.Do(req)
	if err != nil {
		return s, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return s, fmt.Errorf("GET /orders/{id} trả %d", res.StatusCode)
	}
	return s, json.NewDecoder(res.Body).Decode(&s)
}

// wantPaid chờ đơn được giao, rồi chờ thêm để chắc không giao lần hai.
func (k *Kit) wantPaid(ctx context.Context, o order) error {
	for end := time.Now().Add(k.cfg.Settle); ; sleep(ctx, 50*time.Millisecond) {
		s, err := k.state(ctx, o)
		if err != nil {
			return err
		}
		if s.Paid {
			break
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return errors.New("khách đã trả tiền nhưng đơn không được ghi nhận")
		}
	}
	sleep(ctx, k.cfg.Quiet)
	s, err := k.state(ctx, o)
	if err == nil && (!s.Paid || s.TimesPaid != 1) {
		err = fmt.Errorf("đơn phải được giao đúng một lần, đang là %d lần", s.TimesPaid)
	}
	return err
}

func (k *Kit) wantUnpaid(ctx context.Context, o order, why string) error {
	sleep(ctx, k.cfg.Quiet)
	s, err := k.state(ctx, o)
	if err == nil && (s.Paid || s.TimesPaid != 0) {
		err = errors.New("đơn bị coi là đã trả dù " + why)
	}
	return err
}

// open tạo đơn trên ứng dụng và trả thanh toán mà ứng dụng vừa tạo ở core.
func (k *Kit) open(ctx context.Context, amount int64, currency string) (order, *entry, error) {
	o := newOrder(amount, currency)
	k.mu.Lock()
	before := len(k.payments)
	k.mu.Unlock()
	to, err := k.checkout(ctx, o)
	if err != nil {
		return o, nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	switch n := len(k.payments) - before; {
	case n != 1:
		return o, nil, fmt.Errorf("một đơn phải tạo đúng một thanh toán, đang là %d", n)
	case k.payments[before].Amount != amount || k.payments[before].Currency != currency:
		return o, nil, fmt.Errorf("đơn %d %s nhưng ứng dụng yêu cầu %d %s (số tiền tính bằng đơn vị nhỏ nhất)", amount, currency, k.payments[before].Amount, k.payments[before].Currency)
	case to != k.payments[before].CheckoutURL:
		return o, nil, fmt.Errorf("checkout_url phải giữ nguyên như core trả, đang là %q", to)
	}
	return o, k.payments[before], nil
}

func (k *Kit) edit(f func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	f()
}

func (k *Kit) event(typ string, e *entry) event {
	k.mu.Lock()
	defer k.mu.Unlock()
	return newEvent(typ, e.PaymentView)
}

// ---- Các tình huống ----

type scenario struct {
	name string
	run  func(k *Kit, ctx context.Context) error
}

// rejected: webhook giả phải bị từ chối, đơn không được giao; webhook thật sau đó vẫn dùng được.
func rejected(why string, forge func(m event) (event, string)) func(*Kit, context.Context) error {
	return func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		k.edit(func() { pay(e, e.Amount) }) // core cũng nói đã trả: chỉ chữ ký mới chặn được
		m := k.event("payment.paid", e)
		fake, sig := forge(m)
		code, err := k.send(ctx, fake, sig)
		if err != nil {
			return err
		}
		if ok(code) {
			return fmt.Errorf("ứng dụng trả %d cho webhook có %s; phải trả 4xx", code, why)
		}
		if err := k.wantUnpaid(ctx, o, "webhook có "+why); err != nil {
			return err
		}
		if err := k.deliver(ctx, m); err != nil {
			return err
		}
		return k.wantPaid(ctx, o)
	}
}

// mismatch: core báo đã trả nhưng nội dung không khớp đơn.
func mismatch(why string, change func(p *payment.PaymentView)) func(*Kit, context.Context) error {
	return func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		k.edit(func() { pay(e, e.Amount); change(&e.PaymentView) })
		m := k.event("payment.paid", e)
		if _, err := k.send(ctx, m, m.sign(time.Now())); err != nil { // trả mã nào cũng được, miễn không giao hàng
			return err
		}
		return k.wantUnpaid(ctx, o, why)
	}
}

var scenarios = []scenario{
	{"Trả tiền bình thường", func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		if err := k.wantUnpaid(ctx, o, "khách chưa trả"); err != nil {
			return err
		}
		k.edit(func() { pay(e, e.Amount) })
		if err := k.deliver(ctx, k.event("payment.paid", e)); err != nil {
			return err
		}
		return k.wantPaid(ctx, o)
	}},
	{"Tiền có phần lẻ (12,34 USD)", func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 1234, "USD")
		if err != nil {
			return err
		}
		k.edit(func() { pay(e, e.Amount) })
		if err := k.deliver(ctx, k.event("payment.paid", e)); err != nil {
			return err
		}
		return k.wantPaid(ctx, o)
	}},
	{"Webhook sai chữ ký", rejected("chữ ký sai", func(m event) (event, string) {
		return m, notify.Sign(time.Now(), string(m), "khoa-khac")
	})},
	{"Webhook không có chữ ký", rejected("chữ ký trống", func(m event) (event, string) { return m, "" })},
	{"Webhook bị sửa nội dung", rejected("nội dung bị sửa", func(m event) (event, string) {
		return m + " ", m.sign(time.Now())
	})},
	{"Webhook cũ bị gửi lại", rejected("thời điểm ký cách đây một giờ", func(m event) (event, string) {
		return m, m.sign(time.Now().Add(-time.Hour))
	})},
	{"Đang đổi khoá: tin có hai chữ ký", func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		k.edit(func() { pay(e, e.Amount) })
		m := k.event("payment.paid", e)
		code, err := k.send(ctx, m, notify.Sign(time.Now(), string(m), "khoa-moi-ung-dung-chua-biet", WebhookSecret))
		if err != nil || !ok(code) {
			return fmt.Errorf("phải nhận khi có một trong các phần v1 khớp (mã %d, %v)", code, err)
		}
		return k.wantPaid(ctx, o)
	}},
	{"Webhook lặp, kể cả cùng lúc", func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		k.edit(func() { pay(e, e.Amount) })
		m := k.event("payment.paid", e)
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() { k.send(ctx, m, m.sign(time.Now())) })
		}
		wg.Wait()
		if err := k.deliver(ctx, m); err != nil {
			return err
		}
		// Cùng thanh toán nhưng tin khác mã: vẫn chỉ giao một lần.
		if err := k.deliver(ctx, k.event("payment.paid", e)); err != nil {
			return err
		}
		return k.wantPaid(ctx, o)
	}},
	{"Webhook nói đã trả nhưng core nói chưa", func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		p := *e
		pay(&p, p.Amount)
		m := newEvent("payment.paid", p.PaymentView)
		if _, err := k.send(ctx, m, m.sign(time.Now())); err != nil {
			return err
		}
		return k.wantUnpaid(ctx, o, "hỏi lại GET /payments/{id} thì vẫn là pending")
	}},
	{"Sai số tiền", mismatch("số tiền của thanh toán khác đơn", func(p *payment.PaymentView) {
		n := int64(1000)
		p.Amount, p.PaidAmount = n, &n
	})},
	{"Nhận thiếu tiền", mismatch("paid_amount ít hơn tiền đơn", func(p *payment.PaymentView) {
		n := p.Amount - 1
		p.PaidAmount = &n
	})},
	{"Sai tiền tệ", mismatch("tiền tệ khác đơn", func(p *payment.PaymentView) { p.Currency = "USD" })},
	{"Sai mã đơn", func(k *Kit, ctx context.Context) error {
		small, paid, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		other, target, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		// Chữ ký đúng và thanh toán có thật, nhưng tin lại ghi mã của đơn khác.
		k.edit(func() { pay(paid, paid.Amount) })
		p := *paid
		p.RequestID, p.AccountRef = target.RequestID, target.AccountRef
		m := newEvent("payment.paid", p.PaymentView)
		if _, err := k.send(ctx, m, m.sign(time.Now())); err != nil {
			return err
		}
		if err := k.wantUnpaid(ctx, other, "thanh toán là của đơn khác"); err != nil {
			return err
		}
		if err := k.deliver(ctx, k.event("payment.paid", paid)); err != nil {
			return err
		}
		return k.wantPaid(ctx, small)
	}},
	{"Hết hạn rồi tiền mới về", func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		k.edit(func() { e.Status = "expired" })
		late := k.event("payment.expired", e)
		if err := k.deliver(ctx, late); err != nil {
			return err
		}
		if err := k.wantUnpaid(ctx, o, "thanh toán đã hết hạn"); err != nil {
			return err
		}
		k.edit(func() { pay(e, e.Amount) })
		if err := k.deliver(ctx, k.event("payment.paid", e)); err != nil {
			return err
		}
		if err := k.deliver(ctx, late); err != nil { // tin cũ tới muộn không được huỷ đơn đã trả
			return err
		}
		return k.wantPaid(ctx, o)
	}},
	{"Tiền về lệch, chờ người duyệt", func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		k.edit(func() { e.Status = "review" })
		if err := k.deliver(ctx, k.event("payment.review", e)); err != nil {
			return err
		}
		if err := k.wantUnpaid(ctx, o, "thanh toán đang chờ duyệt"); err != nil {
			return err
		}
		k.edit(func() { pay(e, e.Amount) })
		if err := k.deliver(ctx, k.event("payment.paid", e)); err != nil {
			return err
		}
		return k.wantPaid(ctx, o)
	}},
	{"Webhook tới trước khi tạo đơn xong", func(k *Kit, ctx context.Context) error {
		k.edit(func() { k.next, k.early = earlyWebhook, 0 })
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		if !ok(k.early) {
			if err := k.deliver(ctx, k.event("payment.paid", e)); err != nil {
				return err
			}
		}
		return k.wantPaid(ctx, o)
	}},
	{"Mất câu trả lời khi tạo thanh toán", func(k *Kit, ctx context.Context) error {
		o := newOrder(100_000, "VND")
		var before int
		k.edit(func() { k.next, before = lostResponse, len(k.payments) })
		if to, err := k.checkout(ctx, o); err != nil || to == "" { // khách bấm lại nút thanh toán
			if to, err = k.checkout(ctx, o); err != nil || to == "" {
				return fmt.Errorf("bấm thanh toán lần hai vẫn không được: %v", err)
			}
		}
		var made []*entry
		k.edit(func() { made = k.payments[before:] })
		if len(made) != 1 {
			return fmt.Errorf("đơn có %d thanh toán, khách có thể trả hai lần; gửi lại phải dùng cùng request_id", len(made))
		}
		k.edit(func() { pay(made[0], made[0].Amount) })
		if err := k.deliver(ctx, k.event("payment.paid", made[0])); err != nil {
			return err
		}
		return k.wantPaid(ctx, o)
	}},
	{"Core lỗi khi tạo thanh toán", func(k *Kit, ctx context.Context) error {
		o := newOrder(100_000, "VND")
		k.edit(func() { k.next = serverError })
		if to, err := k.checkout(ctx, o); err != nil || to == "" {
			if s, err := k.state(ctx, o); err == nil && s.Paid {
				return errors.New("đơn bị coi là đã trả dù core lỗi")
			}
			if to, err = k.checkout(ctx, o); err != nil || to == "" {
				return fmt.Errorf("core đã chạy lại nhưng khách vẫn không thanh toán được: %v", err)
			}
		}
		return k.wantUnpaid(ctx, o, "khách chưa trả")
	}},
	{"Loại sự kiện lạ", func(k *Kit, ctx context.Context) error {
		o, e, err := k.open(ctx, 100_000, "VND")
		if err != nil {
			return err
		}
		for _, m := range []event{newEvent("ping", payment.PaymentView{}), k.event("payment.loai_moi", e)} {
			if err := k.deliver(ctx, m); err != nil {
				return fmt.Errorf("loại chưa biết phải được bỏ qua với 2xx: %w", err)
			}
		}
		return k.wantUnpaid(ctx, o, "chưa có tin payment.paid")
	}},
}

// Run chạy lần lượt mọi tình huống. k phải đang phục vụ ở địa chỉ base.
func (k *Kit) Run(ctx context.Context, report func(Result)) (failed int) {
	for _, s := range scenarios {
		k.edit(func() { k.next, k.problems = none, nil })
		err := s.run(k, ctx)
		k.edit(func() {
			if len(k.problems) > 0 { // nguyên nhân gốc thường nằm ở đây
				err = errors.Join(errors.New(k.problems[0]), err)
			}
		})
		if err != nil {
			failed++
		}
		report(Result{s.name, err})
		if ctx.Err() != nil {
			break
		}
	}
	return failed
}
