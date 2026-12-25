package web

import (
	"net/http"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

var apiActor = audit.Actor{Name: "api"}

func (s *server) debitWallet(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	var req payment.DebitRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	d, created, err := s.svc.DebitWallet(r.Context(), c, r.PathValue("account"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, createdStatus(created), d)
}

func (s *server) refundDebit(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	var req payment.RefundRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	f, created, err := s.svc.RefundDebit(r.Context(), c, r.PathValue("account"), req)
	if err != nil {
		return err
	}
	return writeJSON(w, createdStatus(created), f)
}

func (s *server) setupCard(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	var req payment.CardRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	k, err := s.svc.SetupCard(r.Context(), c, req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, k)
}

func (s *server) listCards(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	account := r.URL.Query().Get("account_ref")
	if account == "" {
		return invalid("thiếu account_ref")
	}
	ks, err := s.svc.ListCards(r.Context(), c.MerchantID, account)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": append([]payment.Card{}, ks...)})
}

func (s *server) getCard(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	k, err := s.svc.GetCard(r.Context(), c.MerchantID, r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, k)
}

func (s *server) removeCard(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	if err := s.svc.RemoveCard(r.Context(), apiActor, c.MerchantID, r.PathValue("id")); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]string{"id": r.PathValue("id"), "status": "removed"})
}

func (s *server) createAutopay(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	var req payment.AutopayRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	a, created, err := s.svc.CreateAutopay(r.Context(), apiActor, c.MerchantID, req)
	if err != nil {
		return err
	}
	return writeJSON(w, createdStatus(created), a)
}

func (s *server) listAutopays(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	account := r.URL.Query().Get("account_ref")
	if account == "" {
		return invalid("thiếu account_ref")
	}
	as, err := s.svc.ListAutopays(r.Context(), c.MerchantID, account)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, map[string]any{"data": append([]payment.Autopay{}, as...)})
}

func (s *server) getAutopay(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	a, err := s.svc.GetAutopay(r.Context(), c.MerchantID, r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, a)
}

func (s *server) setAutopay(w http.ResponseWriter, r *http.Request, c payment.Caller) error {
	a, err := s.svc.SetAutopay(r.Context(), apiActor, c.MerchantID, r.PathValue("id"), r.PathValue("action"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, a)
}

var cardLabels = map[string]string{payment.CardActive: "Đã lưu thẻ", payment.CardPending: "Chưa lưu thẻ", "expired": "Phiên lưu thẻ đã hết hạn", "removed": "Thẻ đã được gỡ"}

func (s *server) cardReturned(w http.ResponseWriter, r *http.Request) {
	k, returnURL, err := s.svc.OnCardReturn(r.Context(), r.PathValue("id"))
	if payment.IsCode(err, payment.CodeNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.Error("trang quay về sau lưu thẻ lỗi", "err", err)
		http.Error(w, "lỗi hệ thống", http.StatusInternalServerError)
		return
	}
	back(w, r, returnURL, "card_id", k.UID, k.Status, cardLabels[k.Status])
}
