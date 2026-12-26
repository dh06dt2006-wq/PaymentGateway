package admin

import (
	"net/http"
	"strconv"

	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
)

type webhookData struct {
	notify.Endpoint
	Input     string
	NewSecret string // chỉ hiện một lần
	Items     []notify.Delivery
	Dead      bool
	Next      int64
}

func (u *ui) webhook(w http.ResponseWriter, r *http.Request, p page) {
	u.showWebhook(w, r, p, webhookData{})
}

func (u *ui) showWebhook(w http.ResponseWriter, r *http.Request, p page, d webhookData) {
	const size = 50
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	d.Dead = r.URL.Query().Get("dead") == "1"
	var err error
	if d.Endpoint, err = u.hooks.Endpoint(r.Context(), p.Merchant.ID); err == nil {
		d.Items, err = u.hooks.List(r.Context(), p.Merchant.ID, 0, d.Dead, before, size+1)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	if p.Err == "" {
		d.Input = d.URL
	}
	if len(d.Items) > size {
		d.Items, d.Next = d.Items[:size], d.Items[size-1].ID
	}
	p.Nav, p.Data = "webhook", d
	u.render(w, r, statusFor(p), "webhook.html", p)
}

func (u *ui) webhookURL(w http.ResponseWriter, r *http.Request, p page) {
	in := r.PostFormValue("url")
	sec, err := u.hooks.SetURL(r.Context(), p.User.Actor(), p.Merchant.ID, in)
	switch {
	case err != nil:
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
		u.showWebhook(w, r, p, webhookData{Input: in})
	case sec != "":
		u.showWebhook(w, r, p, webhookData{NewSecret: sec})
	default:
		done(w, r, p.base()+"/webhook", "saved")
	}
}

func (u *ui) webhookSecret(w http.ResponseWriter, r *http.Request, p page) {
	sec, err := u.hooks.ReplaceSecret(r.Context(), p.User.Actor(), p.Merchant.ID)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	u.showWebhook(w, r, p, webhookData{NewSecret: sec})
}

func (u *ui) webhookDropSecret(w http.ResponseWriter, r *http.Request, p page) {
	if err := u.hooks.DropOldSecret(r.Context(), p.User.Actor(), p.Merchant.ID); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/webhook", "saved")
}

func (u *ui) webhookPing(w http.ResponseWriter, r *http.Request, p page) {
	u.queued(w, r, p, u.hooks.Ping(r.Context(), p.User.Actor(), p.Merchant.ID))
}

func (u *ui) webhookRetry(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	u.queued(w, r, p, u.hooks.Retry(r.Context(), p.User.Actor(), p.Merchant.ID, id))
}

func (u *ui) queued(w http.ResponseWriter, r *http.Request, p page, err error) {
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/webhook", "queued")
}
