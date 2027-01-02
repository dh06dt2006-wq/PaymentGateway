package admin

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

type paymentsData struct {
	Items          []payment.Payment
	Attention      payment.Attention
	Summary        payment.Summary
	DeadHooks      int
	Incidents      []ops.Incident
	Q, Status      string
	Issue          string
	First, NextURL string
	Setup          *payment.Setup // khác nil: chưa có khoản nào, hiện các bước bắt đầu
}

func (u *ui) payments(w http.ResponseWriter, r *http.Request, p page) {
	const size = 50
	ctx, q := r.Context(), r.URL.Query()
	d := paymentsData{Q: strings.TrimSpace(q.Get("q")), Status: q.Get("status"), Issue: q.Get("issue")}
	f := payment.PaymentFilter{Status: d.Status, Search: d.Q, After: q.Get("after"), Unacked: d.Issue == "credit", Duplicate: d.Issue == "duplicate", Refunds: d.Issue == "refund", Disputed: d.Issue == "dispute", Limit: size + 1}
	var err error
	if d.Items, err = u.svc.ListPayments(ctx, p.Merchant.ID, f); err == nil {
		d.Attention, err = u.svc.PaymentAttention(ctx, p.Merchant.ID)
	}
	if err == nil {
		d.Summary, err = u.svc.Today(ctx, p.Merchant.ID)
	}
	if err == nil {
		d.Incidents, err = ops.Incidents(ctx, u.db, p.Merchant.ID, 0)
	}
	if err == nil && len(d.Items) == 0 && r.URL.RawQuery == "" && p.Can("admin") {
		d.Setup = new(payment.Setup)
		*d.Setup, err = u.svc.Setup(ctx, p.Merchant.ID)
	}
	if err == nil && p.Can("operator") {
		d.DeadHooks, err = u.hooks.DeadCount(ctx, p.Merchant.ID)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	keep := url.Values{}
	for _, k := range []string{"q", "status", "issue"} {
		if v := q.Get(k); v != "" {
			keep.Set(k, v)
		}
	}
	if f.After != "" {
		d.First = p.base() + "/payments?" + keep.Encode()
	}
	if len(d.Items) > size {
		d.Items = d.Items[:size]
		keep.Set("after", d.Items[size-1].UID)
		d.NextURL = p.base() + "/payments?" + keep.Encode()
	}
	p.Nav, p.Data = "payments", d
	u.render(w, r, http.StatusOK, "payments.html", p)
}

func (u *ui) payment(w http.ResponseWriter, r *http.Request, p page) {
	var d struct {
		P        payment.Payment
		View     payment.PaymentView
		Attempts []payment.Transaction
		Refunds  []payment.GatewayRefund
	}
	var err error
	if d.P, err = u.svc.GetPayment(r.Context(), p.Merchant.ID, r.PathValue("id")); err == nil {
		d.Attempts, err = u.svc.Attempts(r.Context(), d.P.ID)
	}
	if err == nil {
		d.Refunds, err = u.svc.ListRefunds(r.Context(), p.Merchant.ID, d.P.UID)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	d.View = d.P.View()
	p.Nav, p.Data = "payments", d
	u.render(w, r, http.StatusOK, "payment.html", p)
}

func (u *ui) closePayment(w http.ResponseWriter, r *http.Request, p page) {
	id := r.PathValue("id")
	var err error
	switch r.PathValue("action") {
	case "ack":
		_, err = u.svc.AckCredit(r.Context(), p.User.Actor(), p.Merchant.ID, id)
	case "refunded":
		_, err = u.svc.ResolveDuplicate(r.Context(), p.User.Actor(), p.Merchant.ID, id)
	default:
		u.notFound(w, r, p)
		return
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/payments/"+id, "saved")
}

// ---- Tích hợp: tên miền quay về, quy tắc credit, chế độ giữ số dư ----

type creditForm struct{ Currency, Unit, PerAmount, Credits, Bonuses, Packages string }

type integrationData struct {
	Origins    string
	Rules      []payment.CreditRule
	Currencies []string
	Form       creditForm
	Embed      bool
	Sites      []payment.Connection
}

func (u *ui) integration(w http.ResponseWriter, r *http.Request, p page) {
	d := integrationData{}
	in, err := u.svc.Integration(r.Context(), p.Merchant.ID)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	d.Origins = strings.Join(in.ReturnOrigins, "\n")
	u.showIntegration(w, r, p, d)
}

func (u *ui) showIntegration(w http.ResponseWriter, r *http.Request, p page, d integrationData) {
	var err error
	if d.Rules, err = u.svc.CreditRules(r.Context(), p.Merchant.ID); err != nil {
		u.fail(w, r, p, err)
		return
	}
	in, err := u.svc.Integration(r.Context(), p.Merchant.ID)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	if d.Sites, err = u.svc.Connections(r.Context(), p.Merchant.ID); err != nil {
		u.fail(w, r, p, err)
		return
	}
	d.Embed = in.EmbedEnabled
	d.Currencies = []string{"VND", "USD"}
	if edit := r.URL.Query().Get("edit"); edit != "" && d.Form == (creditForm{}) { // điền sẵn quy tắc đang dùng
		for _, c := range d.Rules {
			if c.Currency == edit {
				d.Form = formOf(c)
			}
		}
	}
	p.Nav, p.Data = "integration", d
	u.render(w, r, statusFor(p), "integration.html", p)
}

func formOf(c payment.CreditRule) creditForm {
	f := creditForm{Currency: c.Currency, Unit: c.Unit}
	if c.PerAmount > 0 {
		f.PerAmount, f.Credits = strconv.FormatInt(c.PerAmount, 10), strconv.FormatInt(c.Credits, 10)
	}
	for _, b := range c.Bonuses {
		f.Bonuses += fmt.Sprintf("%d = %d\n", b.MinAmount, b.Percent)
	}
	for _, k := range c.Packages {
		f.Packages += fmt.Sprintf("%d = %d\n", k.Amount, k.Credits)
	}
	return f
}

// pairs đọc mỗi dòng "số = số".
func pairs(name, text string) (out [][2]int64, err error) {
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		a, b, ok := strings.Cut(line, "=")
		x, e1 := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
		y, e2 := strconv.ParseInt(strings.TrimSpace(b), 10, 64)
		if !ok || e1 != nil || e2 != nil {
			return nil, account.Error(name + ": dòng “" + line + "” cần có dạng số = số, viết liền không dấu chấm.")
		}
		out = append(out, [2]int64{x, y})
	}
	return out, nil
}

func (f creditForm) config() (c payment.CreditConfig, err error) {
	for _, x := range []struct {
		v   string
		dst *int64
	}{{f.PerAmount, &c.PerAmount}, {f.Credits, &c.Credits}} {
		if v := strings.TrimSpace(x.v); v != "" {
			if *x.dst, err = strconv.ParseInt(v, 10, 64); err != nil {
				return c, account.Error("Tỉ lệ phải là số nguyên, viết liền không dấu chấm.")
			}
		}
	}
	bonuses, err := pairs("Mức thưởng", f.Bonuses)
	if err != nil {
		return c, err
	}
	for _, b := range bonuses {
		c.Bonuses = append(c.Bonuses, payment.CreditBonus{MinAmount: b[0], Percent: b[1]})
	}
	packages, err := pairs("Gói", f.Packages)
	for _, k := range packages {
		c.Packages = append(c.Packages, payment.CreditPackage{Amount: k[0], Credits: k[1]})
	}
	return c, err
}

func (u *ui) setIntegration(w http.ResponseWriter, r *http.Request, p page) {
	ctx, by, id := r.Context(), p.User.Actor(), p.Merchant.ID
	in, err := u.svc.Integration(ctx, id)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	d := integrationData{Origins: strings.Join(in.ReturnOrigins, "\n")}
	switch r.PathValue("part") {
	case "origins":
		d.Origins = r.PostFormValue("origins")
		err = u.svc.SetReturnOrigins(ctx, by, id, strings.Split(d.Origins, "\n"))
	case "credit":
		d.Form = creditForm{r.PostFormValue("currency"), r.PostFormValue("unit"), r.PostFormValue("per_amount"), r.PostFormValue("credits"),
			r.PostFormValue("bonuses"), r.PostFormValue("packages")}
		var c payment.CreditConfig
		if c, err = d.Form.config(); err == nil {
			err = u.svc.SetCreditRule(ctx, by, id, d.Form.Currency, d.Form.Unit, c)
		}
	case "credit-remove":
		err = u.svc.RemoveCreditRule(ctx, by, id, r.PostFormValue("currency"))
	case "embed":
		err = u.svc.SetEmbed(ctx, by, id, r.PostFormValue("on") == "1")
	default:
		u.notFound(w, r, p)
		return
	}
	if err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
		u.showIntegration(w, r, p, d)
		return
	}
	done(w, r, p.base()+"/integration", "saved")
}
