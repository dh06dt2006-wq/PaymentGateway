package admin

import (
	"crypto/rand"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

type ledgerData struct {
	Account, Type, From, To string
	Balances                []payment.Balance
	Entries                 []payment.Entry
	First, NextURL, CSVURL  string
}

func (u *ui) ledger(w http.ResponseWriter, r *http.Request, p page) {
	const size = 50
	ctx, q := r.Context(), r.URL.Query()
	f, err := ledgerFilter(q)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	f.Limit = size + 1
	f.Before, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	d := ledgerData{Account: f.Account, Type: f.Type, From: q.Get("from"), To: q.Get("to")}
	d.Entries, err = u.svc.ListLedger(ctx, p.Merchant.ID, f)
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
	d.CSVURL = p.base() + "/ledger.csv?" + keep.Encode()
	if f.Before > 0 {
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

func ledgerFilter(q url.Values) (payment.LedgerFilter, error) {
	dates, err := filter(q)
	return payment.LedgerFilter{Account: strings.TrimSpace(q.Get("account")), Type: q.Get("type"), From: dates.From, To: dates.To}, err
}

func (u *ui) ledgerCSV(w http.ResponseWriter, r *http.Request, p page) {
	f, err := ledgerFilter(r.URL.Query())
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	f.Limit = csvBatch
	u.sendCSV(w, r, p, "lich-su-so-du", []string{"created_at", "account_ref", "type", "auto", "amount", "balance_after", "currency",
		"request_id", "ref", "debit_request_id", "refunded_amount", "description"}, func() (rows [][]string, more bool, err error) {
		es, err := u.svc.ListLedger(r.Context(), p.Merchant.ID, f)
		for _, e := range es {
			refunded := ""
			if e.DebitID != 0 {
				refunded = strconv.FormatInt(e.Refunded, 10)
			}
			rows = append(rows, []string{e.At.In(vnTime).Format(time.RFC3339), cell(e.AccountRef), e.Type, strconv.FormatBool(e.Auto),
				strconv.FormatInt(e.Amount, 10), strconv.FormatInt(e.BalanceAfter, 10), e.Currency,
				cell(e.RequestID), e.Ref, cell(e.DebitRequestID), refunded, cell(e.Description)})
			f.Before = e.ID
		}
		return rows, len(es) == csvBatch, err
	})
}

type refundData struct {
	D                         payment.AdminDebit
	RequestID, Amount, Reason string
}

func (u *ui) refundForm(w http.ResponseWriter, r *http.Request, p page) {
	u.showRefund(w, r, p, refundData{RequestID: "admin-" + rand.Text()}) // bấm gửi hai lần cũng chỉ hoàn một lần
}

func (u *ui) showRefund(w http.ResponseWriter, r *http.Request, p page, d refundData) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var err error
	if d.D, err = u.svc.GetDebit(r.Context(), p.Merchant.ID, id); err != nil {
		u.fail(w, r, p, err)
		return
	}
	if d.Amount == "" {
		d.Amount = strconv.FormatInt(d.D.Remaining(), 10)
	}
	p.Nav, p.Data = "ledger", d
	u.render(w, r, statusFor(p), "refund.html", p)
}

func (u *ui) refund(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	d := refundData{RequestID: r.PostFormValue("request_id"), Amount: strings.TrimSpace(r.PostFormValue("amount")), Reason: r.PostFormValue("reason")}
	amount, _ := strconv.ParseInt(d.Amount, 10, 64) // sai thì bằng 0 và bị từ chối
	if err := u.svc.AdminRefund(r.Context(), p.User.Actor(), p.Merchant.ID, id, d.RequestID, amount, d.Reason); err != nil {
		msg, ok := userError(err)
		if !ok || payment.IsCode(err, payment.CodeNotFound) {
			u.fail(w, r, p, err)
			return
		}
		p.Err = msg
		u.showRefund(w, r, p, d)
		return
	}
	done(w, r, p.base()+"/ledger", "refunded")
}
