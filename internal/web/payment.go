package web

import (
	"embed"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

func (s *server) createPayment(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	var req payment.PaymentRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	scope := payment.ScopeCheckout
	if req.CardID != "" {
		scope = payment.ScopeCharge
	}
	if err := c.Require(scope); err != nil {
		return err
	}
	p, created, err := s.svc.CreatePayment(r.Context(), c, req)
	if err != nil {
		return err
	}
	return writeJSON(w, createdStatus(created), p.View())
}

func (s *server) getPayment(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	p, err := s.svc.GetPayment(r.Context(), c.MerchantID, r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p.View())
}

func (s *server) listPayments(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	q := r.URL.Query()
	limit := 50
	if v := q.Get("limit"); v != "" {
		var err error
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 200 {
			return invalid("limit phải từ 1 đến 200")
		}
	}
	ps, err := s.svc.ListPayments(r.Context(), c.MerchantID, payment.PaymentFilter{Status: q.Get("status"), Search: q.Get("q"),
		Unacked: q.Get("credit_unacked") == "true", Connection: c.ConnectionID, After: q.Get("after"), Limit: limit + 1})
	if err != nil {
		return err
	}
	var next *string
	if len(ps) > limit {
		ps = ps[:limit]
		next = &ps[limit-1].UID
	}
	out := make([]payment.PaymentView, len(ps))
	for i, p := range ps {
		out[i] = p.View()
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": out, "next_after": next})
}

func (s *server) createRefund(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	var req payment.GatewayRefundRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	f, created, err := s.svc.CreateRefund(r.Context(), c, r.PathValue("id"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, createdStatus(created), f)
}

func (s *server) listRefunds(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	fs, err := s.svc.ListRefunds(r.Context(), c.MerchantID, r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": append([]payment.GatewayRefund{}, fs...)})
}

func (s *server) ackCredit(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	p, err := s.svc.AckCredit(r.Context(), apiActor, c.MerchantID, r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p.View())
}

// connect đổi mã dùng một lần lấy key. Chỉ máy chủ của website gọi, không bao giờ từ trình duyệt.
func (s *server) connect(w http.ResponseWriter, r *http.Request) {
	s.reply(w, r, func() error {
		if !s.allowIP(r) {
			return tooFast
		}
		var req struct {
			Code     string `json:"code"`
			Verifier string `json:"verifier"`
		}
		if err := decode(w, r, &req); err != nil {
			return err
		}
		out, err := s.svc.Connect(r.Context(), req.Code, req.Verifier)
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "no-store")
		return writeJSON(w, http.StatusOK, out)
	}())
}

// disconnect: website tự ngắt kết nối; key vừa dùng để gọi cũng hết hiệu lực.
func (s *server) disconnect(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	if c.ConnectionID == 0 {
		return &payment.Error{Code: payment.CodeNotFound, Message: "key này không thuộc website nào nối bằng nút Kết nối"}
	}
	if err := s.svc.Disconnect(r.Context(), apiActor, c.MerchantID, c.ConnectionID); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]bool{"disconnected": true})
}

func (s *server) quoteCredit(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	var req struct {
		Amount   int64  `json:"amount"`
		Currency string `json:"currency"`
	}
	if err := decode(w, r, &req); err != nil {
		return err
	}
	credit, _, err := s.svc.QuoteCredit(r.Context(), c.MerchantID, req.Amount, req.Currency)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{"amount": req.Amount, "currency": req.Currency, "credit": credit})
}

func (s *server) creditRules(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	rs, err := s.svc.CreditRules(r.Context(), c.MerchantID)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": append([]payment.CreditRule{}, rs...)})
}

// ---- Trang khách chọn cách thanh toán ----

//go:embed checkout.html checkout.css checkout.js link.html status.html
var checkoutFiles embed.FS

var checkoutPage = template.Must(template.New("checkout.html").Funcs(template.FuncMap{"money": payment.FormatMoney}).ParseFS(checkoutFiles, "checkout.html", "link.html"))

func checkoutCSS(w http.ResponseWriter, r *http.Request) { checkoutFile(w, r, "checkout.css") }

// checkoutJS là đoạn mở cửa sổ thanh toán trong trang của merchant; chính trang của core không chạy script nào.
func checkoutJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*") // để merchant dùng được thuộc tính integrity
	checkoutFile(w, r, "checkout.js")
}

func checkoutFile(w http.ResponseWriter, r *http.Request, name string) {
	w.Header().Set("Cache-Control", "max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFileFS(w, r, checkoutFiles, name)
}

type checkoutView struct {
	payment.Checkout
	Back template.URL // trang của merchant, kèm mã và trạng thái
	Err  string
	Wait bool
	// Embed: trang đang nằm trong iframe của merchant. Mọi bước tiếp theo mở ở cả cửa sổ, vì
	// trang của cổng không cho nhúng.
	Embed bool
	// Popup: iframe nằm trong cửa sổ do checkout.js mở. Trang của cổng mở ở tab khác, còn khung này đứng chờ kết quả.
	Popup bool
	// Reported: khách vừa báo lừa đảo.
	Reported bool
}

// Query giữ nguyên kiểu nhúng cho lần tải sau của khung.
func (v checkoutView) Query() string {
	if v.Popup {
		return "?embed=popup"
	}
	return ""
}

// Target là nơi mở trang của cổng.
func (v checkoutView) Target() string {
	if v.Popup {
		return "_blank"
	}
	return v.BackTarget()
}

func (v checkoutView) BackTarget() string {
	if v.Embed {
		return "_top"
	}
	return "_self"
}

func (s *server) checkout(w http.ResponseWriter, r *http.Request) {
	s.showCheckout(w, r, http.StatusOK, "")
}

func (s *server) showCheckout(w http.ResponseWriter, r *http.Request, status int, msg string) {
	h := w.Header()
	// form-action mở cho https vì trình duyệt áp nó cả cho lần chuyển hướng sang cổng.
	const csp = "default-src 'none'; style-src 'self'; form-action 'self' https:; base-uri 'none'; frame-ancestors "
	h.Set("Content-Security-Policy", csp+"'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	c, err := s.svc.Checkout(r.Context(), r.PathValue("id"))
	if payment.IsCode(err, payment.CodeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.Error("trang thanh toán lỗi", "err", err)
		http.Error(w, "lỗi hệ thống", http.StatusInternalServerError)
		return
	}
	v := checkoutView{Checkout: c, Err: msg, Reported: r.URL.Query().Get("reported") == "1", Wait: c.Waiting != "" && r.URL.Query().Get("wait") == "1"}
	if embed := r.URL.Query().Get("embed"); len(c.EmbedOn) > 0 && (embed == "1" || embed == "popup") {
		v.Embed = true
		v.Popup = embed == "popup"
		v.Wait = v.Wait || v.Popup && c.Waiting != ""
		h.Set("Content-Security-Policy", csp+strings.Join(c.EmbedOn, " "))
	}
	if u, ok := returnTo(c.ReturnURL, "payment_id", c.UID, c.Status); ok {
		v.Back = template.URL(u)
	}
	if v.Wait {
		h.Set("Refresh", "6; url=/return/"+c.Waiting+v.Query()) // hỏi lại cổng, không chỉ tải lại trang
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := checkoutPage.Execute(w, v); err != nil {
		s.log.Error("render trang thanh toán lỗi", "err", err)
	}
}

// report nhận lời báo lừa đảo của khách ở trang thanh toán.
func (s *server) report(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	id := r.PathValue("id")
	if !allowIP(s.links, r) {
		http.Error(w, "Bạn thao tác quá nhanh, hãy thử lại sau giây lát.", http.StatusTooManyRequests)
		return
	}
	err := s.svc.ReportAbuse(r.Context(), id, clientIP(r), r.PostFormValue("note"))
	if payment.IsCode(err, payment.CodeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.Error("nhận lời báo lỗi", "err", err)
		http.Error(w, "lỗi hệ thống", http.StatusInternalServerError)
		return
	}
	q := url.Values{"reported": {"1"}}
	if e := r.URL.Query().Get("embed"); e != "" {
		q.Set("embed", e)
	}
	http.Redirect(w, r, "/pay/"+id+"?"+q.Encode(), http.StatusSeeOther)
}

const popupCookie = "pgw_popup"

func (s *server) startPayment(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	id := r.PathValue("id")
	to, err := s.svc.StartPayment(r.Context(), id, r.PostFormValue("channel"), clientIP(r))
	if payment.IsCode(err, payment.CodeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		msg, status := "Hiện chưa mở được trang thanh toán. Hãy thử lại hoặc chọn cách khác.", http.StatusBadGateway
		s.log.Warn("khách chưa mở được trang của cổng", "payment", id, "err", err)
		s.showCheckout(w, r, status, msg)
		return
	}
	if to == "" {
		to = "/pay/" + id
	}
	if r.URL.Query().Get("embed") == "popup" {
		// Tab này do cửa sổ thanh toán mở ra. Nhớ lại để trả xong thì mời khách đóng tab, thay vì mở trang của
		// merchant thêm một lần nữa. Mất cookie cũng không sao.
		http.SetCookie(w, &http.Cookie{Name: popupCookie, Value: id, Path: "/return/", MaxAge: 3600, HttpOnly: true, Secure: s.svc.HTTPS(), SameSite: http.SameSiteLaxMode})
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// returnTo gắn mã và trạng thái vào URL của merchant. Chỉ để hiển thị: merchant phải
// tin webhook hoặc API, không tin tham số trên URL.
func returnTo(raw, key, id, status string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", false
	}
	q := u.Query()
	q.Set(key, id)
	q.Set("status", status)
	u.RawQuery = q.Encode()
	return u.String(), true
}
