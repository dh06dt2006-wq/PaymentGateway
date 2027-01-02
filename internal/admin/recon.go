package admin

import (
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
)

const (
	uploadPattern = "/admin/m/{m}/recon/file"
	maxUpload     = 11 << 20
	maxFile       = 10 << 20
)

type reconListData struct {
	Runs     []recon.Run
	Next     int64
	Channels []payment.Channel
	Channel  string
	From, To string
}

func (u *ui) reconList(w http.ResponseWriter, r *http.Request, p page) {
	y := time.Now().In(vnTime).AddDate(0, 0, -1).Format("2006-01-02")
	u.showReconList(w, r, p, reconListData{From: y, To: y})
}

func (u *ui) showReconList(w http.ResponseWriter, r *http.Request, p page, d reconListData) {
	const size = 50
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	var err error
	if d.Runs, err = u.rec.Runs(r.Context(), p.Merchant.ID, before, size+1); err == nil {
		d.Channels, err = u.svc.ListChannels(r.Context(), p.Merchant.ID, true)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	if len(d.Runs) > size {
		d.Runs, d.Next = d.Runs[:size], d.Runs[size-1].ID
	}
	p.Nav, p.Data = "recon", d
	u.render(w, r, statusFor(p), "recon.html", p)
}

// reconTarget đọc kênh và kỳ đối soát từ form.
func (u *ui) reconTarget(r *http.Request, p page) (d reconListData, ch payment.Channel, from, to time.Time, err error) {
	d = reconListData{Channel: r.PostFormValue("channel"), From: r.PostFormValue("from"), To: r.PostFormValue("to")}
	f, err := filter(url.Values{"from": {d.From}, "to": {d.To}})
	if err == nil && (f.From == nil || f.To == nil) {
		err = account.Error("Cần chọn ngày bắt đầu và ngày kết thúc.")
	}
	if err != nil {
		return
	}
	ch, err = u.svc.GetChannel(r.Context(), p.Merchant.ID, d.Channel)
	return d, ch, *f.From, *f.To, err
}

func (u *ui) reconAPI(w http.ResponseWriter, r *http.Request, p page) {
	d, ch, from, to, err := u.reconTarget(r, p)
	var id int64
	if err == nil {
		id, err = u.rec.StartAPI(r.Context(), p.User.Actor(), ch, from, to)
	}
	u.reconStarted(w, r, p, d, id, err)
}

func (u *ui) reconStarted(w http.ResponseWriter, r *http.Request, p page, d reconListData, id int64, err error) {
	if err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
		u.showReconList(w, r, p, d)
		return
	}
	http.Redirect(w, r, p.base()+"/recon/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (u *ui) reconUpload(w http.ResponseWriter, r *http.Request, p page) {
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		u.fail(w, r, p, account.Error("Không nhận được file. Dung lượng tối đa 10 MB."))
		return
	}
	defer r.MultipartForm.RemoveAll()
	d, ch, from, to, err := u.reconTarget(r, p)
	var id int64
	if err == nil {
		var data []byte
		var name string
		if data, name, err = readUpload(r); err == nil {
			id, err = u.rec.Upload(r.Context(), p.User.Actor(), ch, from, to, name, data)
		}
	}
	u.reconStarted(w, r, p, d, id, err)
}

func readUpload(r *http.Request) ([]byte, string, error) {
	f, h, err := r.FormFile("file")
	if err != nil {
		return nil, "", account.Error("Cần chọn file CSV.")
	}
	defer f.Close()
	if h.Size > maxFile {
		return nil, "", account.Error("File tối đa 10 MB.")
	}
	data, err := io.ReadAll(f)
	return data, h.Filename, err
}

type reconData struct {
	Run   recon.Run
	Items []recon.Item
	Next  int64
	// Dùng khi còn là bản nháp
	Header   []string
	Preview  [][]string
	Columns  []columnPick
	Statuses []string
	Success  string
}

type columnPick struct {
	Name, Label string
	Index       int
	Optional    bool
}

func picks(m recon.Mapping) []columnPick {
	return []columnPick{{"ref", "Mã giao dịch của hệ thống", m.Ref, true}, {"provider_ref", "Mã phía cổng", m.ProviderRef, true},
		{"amount", "Số tiền", m.Amount, false}, {"status", "Trạng thái", m.Status, true}}
}

func (u *ui) reconRun(w http.ResponseWriter, r *http.Request, p page) { u.showRecon(w, r, p, nil) }

func (u *ui) showRecon(w http.ResponseWriter, r *http.Request, p page, chosen *recon.Mapping) {
	const size = 200
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var d reconData
	var err error
	if d.Run, err = u.rec.Run(r.Context(), p.Merchant.ID, id); err != nil {
		u.fail(w, r, p, err)
		return
	}
	if d.Run.Status == "draft" {
		t, m, err := u.rec.Draft(r.Context(), p.Merchant.ID, id)
		if err != nil {
			u.fail(w, r, p, err)
			return
		}
		if chosen != nil {
			m = *chosen
		}
		d.Header, d.Preview, d.Columns, d.Success = t.Header, t.Rows[:min(5, len(t.Rows))], picks(m), strings.Join(m.Success, ", ")
		if m.Status >= 0 {
			for _, row := range t.Rows {
				if len(d.Statuses) < 20 && m.Status < len(row) && !slices.Contains(d.Statuses, strings.TrimSpace(row[m.Status])) {
					d.Statuses = append(d.Statuses, strings.TrimSpace(row[m.Status]))
				}
			}
		}
	} else {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		if d.Items, err = u.rec.Items(r.Context(), p.Merchant.ID, id, after, size+1); err != nil {
			u.fail(w, r, p, err)
			return
		}
		if len(d.Items) > size {
			d.Items, d.Next = d.Items[:size], d.Items[size-1].ID
		}
	}
	p.Nav, p.Data = "recon", d
	u.render(w, r, statusFor(p), "recon_run.html", p)
}

func (u *ui) reconStart(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if _, err := u.rec.Run(r.Context(), p.Merchant.ID, id); err != nil {
		u.fail(w, r, p, err)
		return
	}
	col := func(name string) int {
		n, err := strconv.Atoi(r.PostFormValue(name))
		if err != nil {
			return -1
		}
		return n
	}
	m := recon.Mapping{Ref: col("ref"), ProviderRef: col("provider_ref"), Amount: col("amount"), Status: col("status")}
	for s := range strings.SplitSeq(r.PostFormValue("success"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			m.Success = append(m.Success, s)
		}
	}
	if err := u.rec.StartFile(r.Context(), p.User.Actor(), p.Merchant.ID, id, m); err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
		if m.Status < -1 { // chỉ số bịa đặt: không dùng để hiện lại form
			m.Status = -1
		}
		u.showRecon(w, r, p, &m)
		return
	}
	http.Redirect(w, r, p.base()+"/recon/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

func (u *ui) reconResolve(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	item, _ := strconv.ParseInt(r.PathValue("item"), 10, 64)
	if err := u.rec.Resolve(r.Context(), p.User.Actor(), p.Merchant.ID, id, item, r.PostFormValue("note")); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/recon/"+strconv.FormatInt(id, 10), "resolved")
}
