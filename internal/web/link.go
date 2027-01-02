package web

import (
	"errors"
	"net/http"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

type linkView struct {
	payment.Link
	Err, TypedAmount, TypedRef string
}

func (s *server) link(w http.ResponseWriter, r *http.Request) {
	s.showLink(w, r, http.StatusOK, linkView{})
}

func (s *server) showLink(w http.ResponseWriter, r *http.Request, status int, v linkView) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	var err error
	if v.Link, err = s.svc.PublicLink(r.Context(), r.PathValue("id")); payment.IsCode(err, payment.CodeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.Error("trang link thanh toán lỗi", "err", err)
		http.Error(w, "lỗi hệ thống", http.StatusInternalServerError)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := checkoutPage.ExecuteTemplate(w, "link.html", v); err != nil {
		s.log.Error("render trang link lỗi", "err", err)
	}
}

func (s *server) openLink(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	id := r.PathValue("id")
	v := linkView{TypedAmount: r.PostFormValue("amount"), TypedRef: r.PostFormValue("ref")}
	if !allowIP(s.links, r) {
		v.Err = "Bạn thao tác quá nhanh, hãy thử lại sau giây lát."
		s.showLink(w, r, http.StatusTooManyRequests, v)
		return
	}
	l, err := s.svc.PublicLink(r.Context(), id)
	var amount int64
	if err == nil && l.Amount == 0 {
		amount, err = payment.ParseMoney(v.TypedAmount, l.Currency)
	}
	var uid string
	if err == nil {
		uid, err = s.svc.OpenLink(r.Context(), id, amount, v.TypedRef)
	}
	if err == nil {
		http.Redirect(w, r, "/pay/"+uid, http.StatusSeeOther)
		return
	}
	if payment.IsCode(err, payment.CodeNotFound) {
		http.NotFound(w, r)
		return
	}
	v.Err = "Chưa mở được trang thanh toán. Hãy thử lại."
	status := http.StatusBadRequest
	if pe, ok := errors.AsType[*payment.Error](err); ok {
		switch pe.Code {
		case payment.CodeInvalid, payment.CodeOutOfRange:
			v.Err = "Chưa hợp lệ: " + pe.Message + "."
		case payment.CodePlan, payment.CodeClosing:
			v.Err = "Cửa hàng hiện chưa nhận thêm được khoản này. Hãy liên hệ cửa hàng."
		}
	} else {
		status = http.StatusInternalServerError
		s.log.Error("mở link thanh toán lỗi", "link", id, "err", err)
	}
	s.showLink(w, r, status, v)
}
