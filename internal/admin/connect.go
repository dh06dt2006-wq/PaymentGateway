package admin

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

type connectData struct {
	R                    payment.ConnectRequest
	Host                 string
	Merchants            []account.Merchant
	Pick                 string
	WantRefund, Refund   bool
	RefundVND, RefundUSD string
	Scopes, Cancel       string
}

// connect là trang người quản trị cửa hàng đồng ý cho một website nối vào. Yêu cầu nằm trên URL, ai cũng gửi được
// link này cho người khác bấm, nên trang phải nói rõ tên miền và không tự làm gì cho tới khi có người đồng ý.
func (u *ui) connect(w http.ResponseWriter, r *http.Request, p page) {
	v := r.FormValue
	d := connectData{Pick: v("merchant"), Refund: v("refund") == "1", RefundVND: v("refund_vnd"), RefundUSD: v("refund_usd"), R: payment.ConnectRequest{
		Site: v("site"), Name: v("name"), Platform: v("platform"), WebhookURL: v("webhook_url"), ReturnURL: v("return_url"),
		State: v("state"), Challenge: v("challenge"), Scopes: strings.Fields(v("scope"))}}
	if err := d.R.Validate(); err != nil { // không bao giờ chuyển hướng về một địa chỉ chưa kiểm tra
		u.fail(w, r, p, err)
		return
	}
	site, _ := url.Parse(d.R.Site)
	d.Host, d.Scopes = site.Host+site.Path, strings.Join(d.R.Scopes, " ")
	d.WantRefund = slices.Contains(d.R.Scopes, payment.ScopeRefund)
	d.Cancel = d.R.Return("error", "access_denied")
	all, err := u.acc.Merchants(r.Context(), p.User)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	for _, m := range all {
		if m.Enabled && m.SupportEnds == nil && m.Role.Allows(account.Admin) {
			d.Merchants = append(d.Merchants, m)
		}
	}
	if r.Method == http.MethodPost {
		var code string
		if code, err = u.approve(r, p, d); err == nil {
			http.Redirect(w, r, d.R.Return("code", code), http.StatusSeeOther)
			return
		}
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
	}
	// Trình duyệt áp form-action cả cho lần chuyển hướng sau khi gửi form, nên phải mở đúng tên miền của website này.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; form-action 'self' "+d.R.Origin()+"; base-uri 'none'; frame-ancestors 'none'")
	p.Data = d
	u.render(w, r, statusFor(p), "connect.html", p)
}

func (u *ui) approve(r *http.Request, p page, d connectData) (string, error) {
	i := slices.IndexFunc(d.Merchants, func(m account.Merchant) bool { return m.Code == d.Pick })
	if i < 0 {
		return "", account.Error("Hãy chọn cửa hàng để nối website vào.")
	}
	if r.PostFormValue("mine") != "1" {
		return "", account.Error("Hãy đánh dấu xác nhận đây là website của bạn.")
	}
	var limits map[string]int64
	if d.Refund && d.WantRefund {
		var err error
		if limits, err = dailyLimits(d.RefundVND, d.RefundUSD); err != nil {
			return "", err
		}
		if len(limits) == 0 {
			return "", account.Error("Cho hoàn tiền thì cần đặt số tiền tối đa mỗi ngày.")
		}
	}
	id := d.Merchants[i].ID
	return u.svc.ApproveConnection(store.Merchant(r.Context(), id), p.User.Actor(), id, d.R, limits)
}

func (u *ui) disconnect(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := u.svc.Disconnect(r.Context(), p.User.Actor(), p.Merchant.ID, id); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/integration", "disconnected")
}
