package admin

import (
	"crypto/rand"
	"net/http"
	"strconv"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

type autopayForm struct {
	RequestID, CardID, Amount, When, Threshold, MaxPerDay, Start string
	Credit                                                       bool
}

type autopayData struct {
	Account  string
	Rules    []payment.Autopay
	Cards    []payment.Card
	Form     autopayForm
	HasRules bool // có quy tắc credit
}

func (u *ui) autopay(w http.ResponseWriter, r *http.Request, p page) {
	u.showAutopay(w, r, p, autopayForm{MaxPerDay: "3"})
}

func (u *ui) showAutopay(w http.ResponseWriter, r *http.Request, p page, f autopayForm) {
	if f.RequestID == "" {
		f.RequestID = "admin-" + rand.Text() // bấm gửi hai lần cũng chỉ tạo một lịch
	}
	d := autopayData{Account: r.URL.Query().Get("account"), Form: f}
	var err error
	if d.Rules, err = u.svc.ListAutopays(r.Context(), p.Merchant.ID, d.Account); err == nil {
		d.Cards, err = u.svc.ListCards(r.Context(), p.Merchant.ID, d.Account)
	}
	if err == nil {
		var rules []payment.CreditRule
		rules, err = u.svc.CreditRules(r.Context(), p.Merchant.ID)
		d.HasRules = len(rules) > 0
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "autopay", d
	u.render(w, r, statusFor(p), "autopay.html", p)
}

func (u *ui) createAutopay(w http.ResponseWriter, r *http.Request, p page) {
	f := autopayForm{r.PostFormValue("request_id"), r.PostFormValue("card"), r.PostFormValue("amount"), r.PostFormValue("when"),
		r.PostFormValue("threshold"), r.PostFormValue("max_per_day"), r.PostFormValue("start"), r.PostFormValue("credit") == "1"}
	k, err := u.svc.GetCard(r.Context(), p.Merchant.ID, f.CardID)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	q := payment.AutopayRequest{RequestID: f.RequestID, AccountRef: k.AccountRef, CardID: k.UID, Credit: f.Credit}
	q.Amount, _ = strconv.ParseInt(f.Amount, 10, 64) // sai thì bằng 0 và bị từ chối bên dưới
	if f.When == payment.TypeThreshold {
		q.Type = payment.TypeThreshold
		q.Threshold, _ = strconv.ParseInt(f.Threshold, 10, 64)
		q.MaxPerDay, _ = strconv.Atoi(f.MaxPerDay)
	} else {
		q.Type, q.Every = payment.TypeSchedule, f.When
		if f.Start != "" {
			t, err := time.ParseInLocation("2006-01-02T15:04", f.Start, vnTime)
			if err != nil {
				p.Err = "Thời điểm lần đầu không hợp lệ."
				u.showAutopay(w, r, p, f)
				return
			}
			q.StartAt = &t
		}
	}
	if _, _, err := u.svc.CreateAutopay(r.Context(), p.User.Actor(), payment.Caller{MerchantID: p.Merchant.ID}, q); err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
		u.showAutopay(w, r, p, f)
		return
	}
	done(w, r, p.base()+"/autopay", "saved")
}

func (u *ui) setAutopay(w http.ResponseWriter, r *http.Request, p page) {
	if _, err := u.svc.SetAutopay(r.Context(), p.User.Actor(), p.Merchant.ID, r.PathValue("id"), r.PathValue("action")); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/autopay", "saved")
}

func (u *ui) removeCard(w http.ResponseWriter, r *http.Request, p page) {
	if err := u.svc.RemoveCard(r.Context(), p.User.Actor(), p.Merchant.ID, r.PathValue("id")); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/autopay", "saved")
}
