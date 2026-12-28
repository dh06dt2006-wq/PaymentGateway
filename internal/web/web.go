// Package web phục vụ API, webhook và trang khách quay về.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const (
	maxAPIBody     = 64 << 10
	maxWebhookBody = 1 << 20
)

type server struct {
	svc                        *payment.Service
	log                        *slog.Logger
	perIP, perKey, perMerchant *limiter
	links                      *limiter
}

// Options chọn phần nào của dịch vụ được mở trên tiến trình này.
type Options struct {
	Limits   config.Limits
	Public   bool         // API, trang khách, webhook từ cổng
	Admin    http.Handler // giao diện quản trị, nil thì không mở
	AdminURL string       // nơi có trang quản trị, để đưa người bấm Kết nối tới
	// AdminHost khác rỗng: trang quản trị chỉ mở ở tên miền này, và tên miền này không có gì khác.
	AdminHost string
	MockPay   http.Handler // trang của cổng giả lập, nil thì không mở
	Ready     func(context.Context) error
	Status    func(context.Context) (ops.Status, error) // trang trạng thái, nil thì không mở
	Metrics   func(context.Context, io.Writer) error    // số liệu cho Prometheus
	// MetricsToken rỗng: không mở /metrics.
	MetricsToken string
}

// Handler dựng router.
func Handler(svc *payment.Service, log *slog.Logger, o Options) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") })
	// Bộ cân bằng tải hỏi ở đây: mất database thì ngừng nhận khách mới, nhưng không cần khởi động lại.
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if o.Ready != nil {
			if err := o.Ready(ctx); err != nil {
				log.Error("chưa sẵn sàng", "err", err)
				http.Error(w, "chưa sẵn sàng", http.StatusServiceUnavailable)
				return
			}
		}
		io.WriteString(w, "ok")
	})
	if o.Status != nil {
		st := &status{load: o.Status, log: log}
		mux.HandleFunc("GET /status", st.page)
		mux.HandleFunc("GET /status.json", st.page)
	}
	if o.Status != nil || o.Public {
		mux.HandleFunc("GET /pay/style.css", checkoutCSS)
	}
	var seen traffic
	if o.MetricsToken != "" {
		mux.HandleFunc("GET /metrics", metrics(o.MetricsToken, &seen, o.Metrics, log))
	}
	if o.Public {
		public(mux, svc, log, o.Limits, o.AdminURL)
	}
	if o.Admin != nil {
		host := o.AdminHost // rỗng là mọi tên miền
		mux.Handle(host+"/admin/", o.Admin)
		mux.Handle("GET "+host+"/{$}", http.RedirectHandler("/admin/", http.StatusFound))
		if host != "" {
			mux.Handle(host+"/", http.NotFoundHandler())
		}
	}
	if o.MockPay != nil {
		mux.Handle("GET /mock/pay/{ref}", o.MockPay)
		mux.Handle("POST /mock/pay/{ref}", o.MockPay)
	}
	if o.MetricsToken == "" {
		return mux
	}
	return seen.count(mux)
}

func public(mux *http.ServeMux, svc *payment.Service, log *slog.Logger, l config.Limits, adminURL string) {
	share := func(perSecond, burst float64) *limiter {
		n := max(l.Replicas, 1)
		return newLimiter(perSecond/n, max(perSecond*burst/n, 1)) // burst tính bằng số giây dồn lại
	}
	s := &server{svc: svc, log: log, perIP: share(l.PerIP, 7), perKey: share(l.PerKey, 5), perMerchant: share(l.PerMerchant, 6),
		links: share(l.PerIP/10, 7)} // mở link là tạo dòng mới trong database, nên siết hơn xem trang
	for _, a := range s.api() {
		mux.HandleFunc(a.pattern, s.auth(a.scope, a.fn))
	}
	mux.HandleFunc("GET /connect", s.public(func(w http.ResponseWriter, r *http.Request) { // plugin chỉ biết địa chỉ core
		http.Redirect(w, r, adminURL+"/admin/connect?"+r.URL.RawQuery, http.StatusSeeOther)
	}))
	mux.HandleFunc("POST /connect/token", s.connect)
	mux.HandleFunc("GET /pay/{id}", s.public(s.checkout))
	mux.Handle("POST /pay/{id}", http.NewCrossOriginProtection().Handler(s.public(s.startPayment)))
	mux.HandleFunc("GET /l/{id}", s.public(s.link))
	mux.Handle("POST /l/{id}", http.NewCrossOriginProtection().Handler(s.public(s.openLink)))
	mux.HandleFunc("GET /return/card/{id}", s.public(s.cardReturned))
	mux.HandleFunc("GET /webhooks/{uid}", s.webhook)
	mux.HandleFunc("POST /webhooks/{uid}", s.webhook)
	mux.HandleFunc("GET /return/{ref}", s.public(s.returned))
}

type apiRoute struct {
	pattern, scope string // scope rỗng: hàm xử lý tự kiểm tra
	fn             apiFunc
}

// api là mọi đường dẫn API. Kiểm thử quét hết danh sách này bằng key của merchant khác.
func (s *server) api() []apiRoute {
	return []apiRoute{
		{"POST /api/v1/payments", "", s.createPayment},
		{"GET /api/v1/payments", payment.ScopeRead, s.listPayments},
		{"GET /api/v1/payments/{id}", payment.ScopeRead, s.own(s.getPayment)},
		{"POST /api/v1/payments/{id}/refunds", payment.ScopeRefund, s.own(s.createRefund)},
		{"GET /api/v1/payments/{id}/refunds", payment.ScopeRead, s.own(s.listRefunds)},
		{"POST /api/v1/payments/{id}/credit_ack", payment.ScopeCheckout, s.own(s.ackCredit)},
		{"DELETE /api/v1/connection", payment.ScopeRead, s.disconnect},
		{"POST /api/v1/credit_quotes", payment.ScopeCheckout, s.quoteCredit},
		{"GET /api/v1/credit_rules", payment.ScopeCheckout, s.creditRules},
		{"POST /api/v1/topups", payment.ScopeWallet, wallet(s.createTopup)},
		{"GET /api/v1/topups/{ref}", payment.ScopeRead, whole(s.getTopup)},
		{"GET /api/v1/transactions", payment.ScopeRead, whole(s.listTransactions)},
		{"GET /api/v1/channels", payment.ScopeRead, s.listChannels},
		{"GET /api/v1/wallets/{account}", payment.ScopeWallet, wallet(s.getWallet)},
		{"POST /api/v1/wallets/{account}/debits", payment.ScopeWallet, wallet(s.debitWallet)},
		{"POST /api/v1/wallets/{account}/refunds", payment.ScopeWallet, wallet(s.refundDebit)},
		{"POST /api/v1/cards", payment.ScopeCharge, s.setupCard},
		{"GET /api/v1/cards", payment.ScopeCharge, s.listCards},
		{"GET /api/v1/cards/{id}", payment.ScopeCharge, s.getCard},
		{"DELETE /api/v1/cards/{id}", payment.ScopeCharge, s.removeCard},
		{"POST /api/v1/autopays", payment.ScopeCharge, s.createAutopay},
		{"GET /api/v1/autopays", payment.ScopeCharge, s.listAutopays},
		{"GET /api/v1/autopays/{id}", payment.ScopeCharge, s.getAutopay},
		{"POST /api/v1/autopays/{id}/{action}", payment.ScopeCharge, s.setAutopay},
	}
}

// own và whole giữ key của một website (nút Kết nối) trong phạm vi thanh toán của chính website đó.
func (s *server) own(next apiFunc) apiFunc {
	return func(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
		if err := s.svc.Owns(r.Context(), c, r.PathValue("id")); err != nil {
			return err
		}
		return next(w, r, c)
	}
}

func whole(next apiFunc) apiFunc {
	return func(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
		if c.ConnectionID != 0 {
			return &payment.Error{Code: payment.CodeScope, Message: "key của website đã kết nối chỉ xem được thanh toán của website đó"}
		}
		return next(w, r, c)
	}
}

type apiFunc func(w http.ResponseWriter, r *http.Request, c payment.Caller) error

// wallet chặn các API giữ số dư khi merchant chưa được bật chế độ này.
func wallet(next apiFunc) apiFunc {
	return func(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
		if !c.Wallet {
			return &payment.Error{Code: payment.CodeFeatureOff, Message: "dịch vụ không giữ số dư; hãy dùng /api/v1/payments"}
		}
		return next(w, r, c)
	}
}

// auth xác thực, kiểm tra quyền scope (rỗng: hàm xử lý tự kiểm tra) và giới hạn tốc độ rồi mới gọi next.
func (s *server) auth(scope string, next apiFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := func() error {
			if !s.allowIP(r) {
				return tooFast
			}
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAPIBody))
			if err != nil {
				return invalid("không đọc được nội dung, tối đa 64 KB")
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			h := r.Header
			bearer, _ := strings.CutPrefix(h.Get("Authorization"), "Bearer ")
			c, err := s.svc.Authenticate(r.Context(), payment.Credentials{Bearer: bearer, KeyID: h.Get("X-Key-Id"), Timestamp: h.Get("X-Timestamp"),
				Nonce: h.Get("X-Nonce"), Signature: h.Get("X-Signature"), Method: r.Method, URI: r.RequestURI, Body: body, IP: clientIP(r)})
			if err != nil {
				return err
			}
			if !s.perKey.allow(strconv.FormatInt(c.APIKeyID, 10)) || !s.perMerchant.allow(strconv.FormatInt(c.MerchantID, 10)) {
				return tooFast
			}
			if scope != "" {
				if err := c.Require(scope); err != nil {
					return err
				}
			}
			return next(w, r.WithContext(store.Merchant(r.Context(), c.MerchantID)), c)
		}()
		s.reply(w, r, err)
	}
}

// reply ghi lỗi dạng JSON; err nil là đã trả lời xong.
func (s *server) reply(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	var pe *payment.Error
	if !errors.As(err, &pe) {
		s.log.Error("API lỗi", "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "lỗi hệ thống")
		return
	}
	status := http.StatusBadRequest
	switch pe.Code {
	case payment.CodeNotFound:
		status = http.StatusNotFound
	case payment.CodeConflict, payment.CodeBalance, payment.CodeRefundExceeds, payment.CodeRefundOverPaid, payment.CodeNotRefundable:
		status = http.StatusConflict
	case payment.CodeUnauthorized:
		status = http.StatusUnauthorized
	case payment.CodeRate:
		w.Header().Set("Retry-After", "1")
		status = http.StatusTooManyRequests
	case payment.CodeFeatureOff, payment.CodeScope, payment.CodeIP, payment.CodeKeyLimit:
		status = http.StatusForbidden
	case payment.CodeProvider:
		status = http.StatusBadGateway
	}
	writeError(w, status, pe.Code, pe.Message)
}

func writeJSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v) // header đã gửi, lỗi ghi chỉ có thể là mất kết nối
	return nil
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

func invalid(msg string) error { return &payment.Error{Code: payment.CodeInvalid, Message: msg} }

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAPIBody))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return invalid("JSON không hợp lệ: " + err.Error())
	}
	return nil
}

func createdStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

func (s *server) createTopup(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	var req payment.TopupRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if req.CardID != "" {
		if err := c.Require(payment.ScopeCharge); err != nil {
			return err
		}
	}
	t, created, err := s.svc.CreateTopup(r.Context(), c, req)
	if err != nil {
		return err
	}
	return writeJSON(w, createdStatus(created), t.View())
}

func (s *server) getTopup(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	t, err := s.svc.GetTransaction(r.Context(), c.MerchantID, r.PathValue("ref"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, t.View())
}

func (s *server) listTransactions(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	q := r.URL.Query()
	f := payment.Filter{Status: q.Get("status"), AccountRef: q.Get("account_ref"), Channel: q.Get("channel"),
		After: q.Get("after"), Limit: 50}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			return invalid("limit phải từ 1 đến 200")
		}
		f.Limit = n
	}
	for name, dst := range map[string]**time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return invalid(name + " phải theo RFC 3339")
			}
			*dst = &t
		}
	}
	limit := f.Limit
	f.Limit++ // lấy dư một dòng để biết còn trang sau
	ts, err := s.svc.ListTransactions(r.Context(), c.MerchantID, f)
	if err != nil {
		return err
	}
	var next *string
	if len(ts) > limit {
		ts = ts[:limit]
		next = &ts[limit-1].Ref
	}
	out := make([]payment.View, len(ts))
	for i, t := range ts {
		out[i] = t.View()
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": out, "next_after": next})
}

func (s *server) listChannels(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	chs, err := s.svc.ListChannels(r.Context(), c.MerchantID, false)
	if err != nil {
		return err
	}
	out := make([]map[string]any, len(chs))
	for i, ch := range chs {
		out[i] = map[string]any{"code": ch.Code, "provider": ch.Provider, "name": ch.Name, "currency": ch.Currency,
			"min_amount": ch.MinAmount, "max_amount": ch.MaxAmount}
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *server) getWallet(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	acc := r.PathValue("account")
	b, err := s.svc.Balances(r.Context(), c.MerchantID, acc)
	if err != nil {
		return err
	}
	if b == nil {
		b = []payment.Balance{}
	}
	return writeJSON(w, http.StatusOK, map[string]any{"account_ref": acc, "balances": b})
}

func (s *server) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	rep := s.svc.HandleWebhook(r.Context(), r.PathValue("uid"),
		gateway.WebhookRequest{Method: r.Method, Query: r.URL.Query(), Header: r.Header, Body: body})
	if rep.ContentType != "" {
		w.Header().Set("Content-Type", rep.ContentType)
	}
	w.WriteHeader(rep.Status)
	io.WriteString(w, rep.Body)
}

var returnPage = template.Must(template.New("").Parse(`<!doctype html><html lang="vi"><meta charset="utf-8">
<meta name="viewport" content="width=device-width"><title>Kết quả thanh toán</title>
<body style="font-family:system-ui;max-width:26rem;margin:3rem auto;padding:0 1rem">
<h1>{{.Label}}</h1><p>Mã {{.ID}}</p>`))

var statusLabels = map[string]string{"paid": "Nạp tiền thành công", "pending": "Đang chờ xác nhận",
	"failed": "Thanh toán không thành công", "expired": "Giao dịch đã hết hạn", "review": "Giao dịch đang được kiểm tra"}

var paymentLabels = map[string]string{"paid": "Đã thanh toán", "pending": "Đang chờ xác nhận",
	"failed": "Thanh toán không thành công", "expired": "Đã hết hạn thanh toán", "review": "Khoản tiền đang được kiểm tra"}

// returned không dùng tham số trên URL để cộng tiền; trạng thái lấy từ cổng.
func (s *server) returned(w http.ResponseWriter, r *http.Request) {
	t, err := s.svc.OnReturn(r.Context(), r.PathValue("ref"))
	if payment.IsCode(err, payment.CodeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.Error("trang quay về lỗi", "err", err)
		http.Error(w, "lỗi hệ thống", http.StatusInternalServerError)
		return
	}
	if t.PaymentFlow == payment.FlowDirect { // ứng dụng có giao diện riêng, core không có trang nào để hiện
		back(w, r, t.PaymentReturnURL, "payment_id", t.PaymentUID, t.Status, paymentLabels[t.Status])
		return
	}
	if t.PaymentUID != "" {
		to := "/pay/" + t.PaymentUID
		if t.Status == "pending" {
			to += "?wait=1"
		} else if t.Status == "paid" {
			if u, ok := returnTo(t.PaymentReturnURL, "payment_id", t.PaymentUID, "paid"); ok {
				to = u
			}
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	back(w, r, t.ReturnURL, "ref", t.Ref, t.Status, statusLabels[t.Status])
}

// back đưa khách về trang của merchant, hoặc hiện kết quả nếu merchant không đặt URL.
func back(w http.ResponseWriter, r *http.Request, returnURL, key, id, status, label string) {
	if u, ok := returnTo(returnURL, key, id, status); ok {
		http.Redirect(w, r, u, http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	returnPage.Execute(w, map[string]string{"Label": label, "ID": id})
}
