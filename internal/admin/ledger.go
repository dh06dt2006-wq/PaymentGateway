package admin

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

type ledgerData struct {
	Account, Type, From, To string
	Balances                []payment.Balance
	Entries                 []payment.Entry
	First, NextURL          string
}

func (u *ui) ledger(w http.ResponseWriter, r *http.Request, p page) {
	const size = 50
	ctx, q := r.Context(), r.URL.Query()
	dates, err := filter(q)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	d := ledgerData{Account: strings.TrimSpace(q.Get("account")), Type: q.Get("type"), From: q.Get("from"), To: q.Get("to")}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	d.Entries, err = u.svc.ListLedger(ctx, p.Merchant.ID, payment.LedgerFilter{Account: d.Account, Type: d.Type, From: dates.From, To: dates.To, Before: before, Limit: size + 1})
	if err == nil && d.Account != "" {
		d.Balances, err = u.svc.Balances(ctx, p.Merchant.ID, d.Account)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	keep := url.Values{}
	for k, v := range map[string]string{"account": d.Account, "type": d.Type, "from": d.From, "to": d.To} {
		if v != "" {
			keep.Set(k, v)
		}
	}
	if before > 0 {
		d.First = p.base() + "/ledger?" + keep.Encode()
	}
	if len(d.Entries) > size {
		d.Entries = d.Entries[:size]
		keep.Set("before", strconv.FormatInt(d.Entries[size-1].ID, 10))
		d.NextURL = p.base() + "/ledger?" + keep.Encode()
	}
	p.Nav, p.Data = "ledger", d
	u.render(w, r, http.StatusOK, "ledger.html", p)
}
