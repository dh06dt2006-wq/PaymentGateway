package admin

import (
	"html/template"
	"net/http"
	"strconv"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

type linkForm struct {
	Title, Amount, Currency, AccountRef, RefLabel, Days string
	Credit, Once                                        bool
}

func (f linkForm) parse() (n payment.NewLink, err error) {
	n = payment.NewLink{Title: f.Title, Currency: f.Currency, AccountRef: f.AccountRef, RefLabel: f.RefLabel, Credit: f.Credit, Once: f.Once}
	if f.Amount != "" {
		if n.Amount, err = payment.ParseMoney(f.Amount, f.Currency); err != nil {
			return n, err
		}
	}
	days, err := strconv.Atoi(f.Days)
	if err != nil || days < 0 || days > 3650 {
		return n, account.Error("Hạn dùng không hợp lệ.")
	}
	n.ValidFor = time.Duration(days) * 24 * time.Hour
	return n, nil
}

func (u *ui) links(w http.ResponseWriter, r *http.Request, p page) {
	var d struct {
		Links []payment.Link
		Form  linkForm
	}
	d.Form = linkForm{Currency: "VND", Days: "30"}
	if r.Method == http.MethodPost {
		v := r.PostFormValue
		d.Form = linkForm{v("title"), v("amount"), v("currency"), v("account_ref"), v("ref_label"), v("days"), v("credit") == "1", v("once") == "1"}
		n, err := d.Form.parse()
		if err == nil {
			var l payment.Link
			if l, err = u.svc.CreateLink(r.Context(), p.User.Actor(), p.Merchant.ID, n); err == nil {
				done(w, r, p.base()+"/links/"+l.UID, "saved")
				return
			}
		}
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
	}
	var err error
	if d.Links, err = u.svc.ListLinks(r.Context(), p.Merchant.ID); err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "links", d
	u.render(w, r, statusFor(p), "links.html", p)
}

func (u *ui) linkPage(w http.ResponseWriter, r *http.Request, p page) {
	var d struct {
		L  payment.Link
		QR template.HTML
	}
	var err error
	if d.L, err = u.svc.GetLink(r.Context(), p.Merchant.ID, r.PathValue("id")); err == nil {
		d.QR, err = qrSVG(d.L.URL, "Mã QR mở link thanh toán")
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "links", d
	u.render(w, r, http.StatusOK, "link.html", p)
}

func (u *ui) setLink(w http.ResponseWriter, r *http.Request, p page) {
	id := r.PathValue("id")
	if err := u.svc.SetLinkEnabled(r.Context(), p.User.Actor(), p.Merchant.ID, id, r.PostFormValue("on") == "1"); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/links/"+id, "saved")
}
