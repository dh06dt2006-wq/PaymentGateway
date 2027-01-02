package admin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
)

// ---- Báo cáo ----

type reportData struct {
	From, To, By, CSVURL string
	Lines, Totals        []payment.ReportLine
}

func (d reportData) Title() string {
	return map[string]string{"day": "Ngày", "channel": "Kênh", "site": "Website"}[d.By]
}

func (d reportData) Name(key string) string {
	if d.By == "day" {
		t, _ := time.Parse("2006-01-02", key)
		return t.Format("02/01/2006")
	}
	if key == "" {
		return "Không qua website đã kết nối"
	}
	return key
}

// loadReport đọc bộ lọc và tính báo cáo; mặc định là 30 ngày gần nhất.
func (u *ui) loadReport(r *http.Request, p page) (d reportData, err error) {
	q := r.URL.Query()
	f, err := filter(url.Values{"from": q["from"], "to": q["to"]})
	if err != nil {
		return d, err
	}
	now := time.Now().In(vnTime)
	to := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, vnTime)
	if f.To != nil {
		to = *f.To
	}
	from := to.AddDate(0, 0, -30)
	if f.From != nil {
		from = *f.From
	}
	d.By = q.Get("by")
	if d.By == "" {
		d.By = "day"
	}
	d.From, d.To = from.Format("2006-01-02"), to.AddDate(0, 0, -1).Format("2006-01-02")
	d.CSVURL = p.base() + "/reports.csv?" + url.Values{"from": {d.From}, "to": {d.To}, "by": {d.By}}.Encode()
	if d.Lines, err = u.svc.Report(r.Context(), p.Merchant.ID, d.By, from, to); err != nil {
		return d, err
	}
	d.Totals = payment.Totals(d.Lines)
	return d, nil
}

func (u *ui) report(w http.ResponseWriter, r *http.Request, p page) {
	d, err := u.loadReport(r, p)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "reports", d
	u.render(w, r, http.StatusOK, "reports.html", p)
}

func (u *ui) reportCSV(w http.ResponseWriter, r *http.Request, p page) {
	d, err := u.loadReport(r, p)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	u.sendCSV(w, r, p, "bao-cao", []string{d.By, "currency", "paid_count", "revenue", "refund_count", "refunded", "dispute_lost", "net", "attempts", "attempts_succeeded"}, func() (rows [][]string, more bool, err error) {
		n := func(v int64) string { return strconv.FormatInt(v, 10) }
		for _, l := range d.Lines {
			rows = append(rows, []string{cell(l.Key), l.Currency, n(l.Paid), n(l.Revenue), n(l.Refunds), n(l.Refunded), n(l.Lost), n(l.Net()), n(l.Tried), n(l.Won)})
		}
		return rows, false, nil
	})
}

// ---- Nhật ký mở khoá ----

type keyOpen struct {
	secret.Opening
	Part, Host string
}

func (u *ui) keyOpens(w http.ResponseWriter, r *http.Request, p page) {
	all, err := secret.Openings(r.Context(), u.db, p.Merchant.ID)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	var d []keyOpen
	for _, o := range all {
		part, host, _ := strings.Cut(o.Process, "@")
		d = append(d, keyOpen{o, processName(part), host})
	}
	p.Nav, p.Data = "audit", d
	u.render(w, r, http.StatusOK, "key_opens.html", p)
}

var processName = label(map[string]string{"all": "Toàn bộ dịch vụ", "public": "API, trang khách và webhook từ cổng", "admin": "Trang quản trị", "worker": "Việc chạy nền", "local": "Lệnh chạy tại máy chủ"})

// ---- Dữ liệu của người trả tiền ----

type privacyData struct {
	Days    string
	Min     int
	Account string
	Found   *payment.CustomerData
}

func (u *ui) privacy(w http.ResponseWriter, r *http.Request, p page) {
	u.showPrivacy(w, r, p, privacyData{Account: strings.TrimSpace(r.URL.Query().Get("account"))})
}

func (u *ui) showPrivacy(w http.ResponseWriter, r *http.Request, p page, d privacyData) {
	days, err := u.svc.Retention(r.Context(), p.Merchant.ID)
	if err == nil && d.Account != "" {
		var found payment.CustomerData
		if found, err = u.svc.Customer(r.Context(), p.Merchant.ID, d.Account); err == nil {
			d.Found = &found
		}
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	if d.Min = payment.MinRetention; d.Days == "" {
		d.Days = strconv.Itoa(days)
	}
	p.Nav, p.Data = "privacy", d
	u.render(w, r, statusFor(p), "privacy.html", p)
}

// privacyErr hiện lại trang kèm lỗi do người dùng, còn lại là trang lỗi.
func (u *ui) privacyErr(w http.ResponseWriter, r *http.Request, p page, d privacyData, err error) {
	var ok bool
	if p.Err, ok = userError(err); !ok {
		u.fail(w, r, p, err)
		return
	}
	u.showPrivacy(w, r, p, d)
}

func (u *ui) setRetention(w http.ResponseWriter, r *http.Request, p page) {
	d := privacyData{Days: strings.TrimSpace(r.PostFormValue("days"))}
	days, err := strconv.Atoi(d.Days)
	if err != nil {
		err = account.Error("Số ngày không hợp lệ.")
	} else {
		err = u.svc.SetRetention(r.Context(), p.User.Actor(), p.Merchant.ID, days)
	}
	if err != nil {
		u.privacyErr(w, r, p, d, err)
		return
	}
	done(w, r, p.base()+"/privacy", "saved")
}

func (u *ui) exportCustomer(w http.ResponseWriter, r *http.Request, p page) {
	d, err := u.svc.ExportCustomer(r.Context(), p.User.Actor(), p.Merchant.ID, r.PostFormValue("account"))
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="khach-`+p.Merchant.Code+`.json"`)
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	e.Encode(d)
}

func (u *ui) eraseCustomer(w http.ResponseWriter, r *http.Request, p page) {
	d := privacyData{Account: r.PostFormValue("account")}
	var err error = account.Error("Mã khách gõ lại không khớp.")
	if r.PostFormValue("confirm") == d.Account {
		_, err = u.svc.EraseCustomer(r.Context(), p.User.Actor(), p.Merchant.ID, d.Account)
	}
	if err != nil {
		u.privacyErr(w, r, p, d, err)
		return
	}
	done(w, r, p.base()+"/privacy", "erased")
}
