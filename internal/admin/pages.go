package admin

import (
	"cmp"
	"encoding/csv"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

// ---- Nền tảng ----

type homeData struct {
	Merchants         []account.Merchant
	Code, Name, Owner string
	Website, TermsURL string    // TermsURL khác rỗng: người dùng tự mở thêm cửa hàng được
	State             ops.State // chỉ nạp cho quản trị nền tảng
}

func (u *ui) home(w http.ResponseWriter, r *http.Request, p page) { u.showHome(w, r, p, homeData{}) }

func (u *ui) showHome(w http.ResponseWriter, r *http.Request, p page, d homeData) {
	var err error
	list := u.acc.Merchants
	if p.User.IsPlatformAdmin {
		list = u.acc.AllMerchants
	}
	if d.Merchants, err = list(r.Context(), p.User); err != nil {
		u.fail(w, r, p, err)
		return
	}
	if p.User.IsPlatformAdmin {
		if d.State, err = ops.Load(r.Context(), u.db); err != nil {
			u.fail(w, r, p, err)
			return
		}
	}
	d.TermsURL = u.sys.Signup.TermsURL
	p.Nav, p.Data = "home", d
	u.render(w, r, statusFor(p), "home.html", p)
}

func statusFor(p page) int {
	if p.Err != "" {
		return cmp.Or(p.status, http.StatusBadRequest)
	}
	return http.StatusOK
}

func (u *ui) createMerchant(w http.ResponseWriter, r *http.Request, p page) {
	d := homeData{Code: r.PostFormValue("code"), Name: r.PostFormValue("name"), Owner: strings.TrimSpace(r.PostFormValue("owner"))}
	if _, err := u.svc.CreateMerchant(r.Context(), p.User.Actor(), d.Code, d.Name, cmp.Or(d.Owner, p.User.Email)); err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
		u.showHome(w, r, p, d)
		return
	}
	if d.Owner != "" && !strings.EqualFold(d.Owner, p.User.Email) {
		done(w, r, "/admin/", "saved")
		return
	}
	done(w, r, "/admin/m/"+d.Code+"/channels", "saved")
}

func (u *ui) merchantEnabled(w http.ResponseWriter, r *http.Request, p page) {
	id, err := u.svc.MerchantID(r.Context(), r.PathValue("m"))
	if err == nil {
		err = u.svc.SetMerchantEnabled(r.Context(), p.User.Actor(), id, r.PostFormValue("on") == "1")
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, "/admin/", "saved")
}

type usersData struct {
	Users           []account.User
	Email, Password string // Password chỉ hiện một lần ngay sau khi tạo
}

func (u *ui) users(w http.ResponseWriter, r *http.Request, p page) {
	var d usersData
	if r.Method == http.MethodPost {
		d.Email = strings.TrimSpace(r.PostFormValue("email"))
		var err error
		if d.Password, err = u.acc.CreateUser(r.Context(), p.User.Actor(), d.Email, r.PostFormValue("platform") == "1"); err != nil {
			d.Password = ""
			var ok bool
			if p.Err, ok = userError(err); !ok {
				u.fail(w, r, p, err)
				return
			}
		} else if d.Password == "" {
			done(w, r, "/admin/users", "linked")
			return
		}
	}
	u.showUsers(w, r, p, d)
}

func (u *ui) showUsers(w http.ResponseWriter, r *http.Request, p page, d usersData) {
	var err error
	if d.Users, err = u.acc.ListUsers(r.Context()); err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "users", d
	u.render(w, r, statusFor(p), "users.html", p)
}

func (u *ui) userAction(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var err error
	switch r.PathValue("action") {
	case "reset":
		var pw string
		if pw, err = u.acc.ResetPassword(r.Context(), p.User.Actor(), id); err == nil {
			if pw == "" {
				done(w, r, "/admin/users", "linked")
				return
			}
			u.showUsers(w, r, p, usersData{Email: r.PostFormValue("email"), Password: pw})
			return
		}
	case "reset-2fa":
		if id == p.User.ID {
			err = account.Error("Không thể tự gỡ xác thực hai bước của mình. Nhờ quản trị khác hoặc dùng lệnh reset-2fa trên máy chủ.")
		} else {
			err = u.acc.ResetTOTP(r.Context(), p.User.Actor(), id)
		}
	case "enable", "disable":
		err = u.acc.SetUserEnabled(r.Context(), p.User.Actor(), id, r.PathValue("action") == "enable")
	default:
		u.notFound(w, r, p)
		return
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, "/admin/users", "saved")
}

func (u *ui) platformAudit(w http.ResponseWriter, r *http.Request, p page) { u.showAudit(w, r, p, 0) }
func (u *ui) audit(w http.ResponseWriter, r *http.Request, p page) {
	u.showAudit(w, r, p, p.Merchant.ID)
}

func (u *ui) showAudit(w http.ResponseWriter, r *http.Request, p page, merchantID int64) {
	const size = 100
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	es, err := audit.List(r.Context(), u.db, merchantID, before, size+1)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	d := struct {
		Entries []audit.Entry
		Next    int64
	}{Entries: es}
	if len(es) > size {
		d.Entries, d.Next = es[:size], es[size-1].ID
	}
	p.Nav, p.Data = "audit", d
	u.render(w, r, http.StatusOK, "audit.html", p)
}

// ---- Giao dịch ----

type txData struct {
	Items          []payment.Transaction
	Summary        payment.Summary
	DeadHooks      int
	Channels       []payment.Channel
	Q, Status      string
	Channel        string
	From, To       string
	NextURL, First string
	CSVURL         string
}

// filter đọc bộ lọc từ URL; ngày theo giờ Việt Nam, tính cả ngày cuối.
func filter(q url.Values) (payment.Filter, error) {
	f := payment.Filter{Status: q.Get("status"), Channel: q.Get("channel"), After: q.Get("after"), Search: strings.TrimSpace(q.Get("q"))}
	for name, dst := range map[string]**time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			t, err := time.ParseInLocation("2006-01-02", v, vnTime)
			if err != nil {
				return f, account.Error("Ngày không hợp lệ.")
			}
			if name == "to" {
				t = t.AddDate(0, 0, 1)
			}
			*dst = &t
		}
	}
	return f, nil
}

func (u *ui) transactions(w http.ResponseWriter, r *http.Request, p page) {
	const size = 50
	ctx, q := r.Context(), r.URL.Query()
	f, err := filter(q)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	d := txData{Q: f.Search, Status: f.Status, Channel: f.Channel, From: q.Get("from"), To: q.Get("to")}
	f.Limit = size + 1
	if d.Items, err = u.svc.ListTransactions(ctx, p.Merchant.ID, f); err == nil {
		d.Channels, err = u.svc.ListChannels(ctx, p.Merchant.ID, true)
	}
	if err == nil {
		d.Summary, err = u.svc.Today(ctx, p.Merchant.ID)
	}
	if err == nil && p.Can("operator") {
		d.DeadHooks, err = u.hooks.DeadCount(ctx, p.Merchant.ID)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	keep := url.Values{}
	for _, k := range []string{"q", "status", "channel", "from", "to"} {
		if v := q.Get(k); v != "" {
			keep.Set(k, v)
		}
	}
	d.CSVURL = p.base() + "/transactions.csv?" + keep.Encode()
	if f.After != "" {
		d.First = p.base() + "?" + keep.Encode()
	}
	if len(d.Items) > size {
		d.Items = d.Items[:size]
		keep.Set("after", d.Items[size-1].Ref)
		d.NextURL = p.base() + "?" + keep.Encode()
	}
	p.Nav, p.Data = "transactions", d
	u.render(w, r, http.StatusOK, "transactions.html", p)
}

// cell vô hiệu hoá ô mà bảng tính có thể hiểu là công thức.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// sendCSV gửi file theo từng lô; next trả more=false ở lô cuối.
func (u *ui) sendCSV(w http.ResponseWriter, r *http.Request, p page, name string, header []string, next func() (rows [][]string, more bool, err error)) {
	rows, more, err := next()
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`-`+p.Merchant.Code+`.csv"`)
	w.Write([]byte("\ufeff")) // để Excel nhận UTF-8
	c := csv.NewWriter(w)
	c.Write(header)
	for {
		c.WriteAll(rows)
		if !more || c.Error() != nil {
			return
		}
		rc.SetWriteDeadline(time.Now().Add(time.Minute)) // file dài: gia hạn theo từng lô
		if rows, more, err = next(); err != nil {
			u.log.Error("xuất CSV dở dang", "err", err)
			panic(http.ErrAbortHandler) // ngắt kết nối để trình duyệt báo lỗi, không để file thiếu trông như đủ
		}
	}
}

const csvBatch = 1000

func (u *ui) exportCSV(w http.ResponseWriter, r *http.Request, p page) {
	f, err := filter(r.URL.Query())
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	f.Limit, f.After = csvBatch, ""
	u.sendCSV(w, r, p, "giao-dich", []string{"ref", "request_id", "account_ref", "channel", "status", "amount", "paid_amount", "currency",
		"provider_txn_id", "description", "created_at", "paid_at"}, func() (rows [][]string, more bool, err error) {
		items, err := u.svc.ListTransactions(r.Context(), p.Merchant.ID, f)
		for _, t := range items {
			paid, paidAt := "", ""
			if t.PaidAmount != nil {
				paid = strconv.FormatInt(*t.PaidAmount, 10)
			}
			if t.PaidAt != nil {
				paidAt = t.PaidAt.In(vnTime).Format(time.RFC3339)
			}
			rows = append(rows, []string{t.Ref, cell(t.RequestID), cell(t.AccountRef), t.ChannelCode, t.Status, strconv.FormatInt(t.Amount, 10),
				paid, t.Currency, cell(t.ProviderTxnID), cell(t.Description), t.CreatedAt.In(vnTime).Format(time.RFC3339), paidAt})
			f.After = t.Ref
		}
		return rows, len(items) == csvBatch, err
	})
}

type detailData struct {
	Refund payment.Refundable
	T      payment.Transaction
	payment.Detail
	Note  string
	Hooks []notify.Delivery
}

func (u *ui) transaction(w http.ResponseWriter, r *http.Request, p page) { u.showTx(w, r, p, "") }

func (u *ui) showTx(w http.ResponseWriter, r *http.Request, p page, note string) {
	d := detailData{Note: note}
	var err error
	if d.T, err = u.svc.GetTransaction(r.Context(), p.Merchant.ID, r.PathValue("ref")); err == nil {
		d.Detail, err = u.svc.TransactionDetail(r.Context(), d.T)
	}
	if err == nil && d.T.PaymentUID != "" {
		d.Refund, err = u.svc.Refundable(r.Context(), d.T)
	}
	if err == nil {
		d.Hooks, err = u.hooks.List(r.Context(), p.Merchant.ID, d.T.ID, false, 0, 50)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "transactions", d
	u.render(w, r, statusFor(p), "transaction.html", p)
}

func (u *ui) sync(w http.ResponseWriter, r *http.Request, p page) {
	ref := r.PathValue("ref")
	if _, err := u.svc.SyncNow(r.Context(), p.User.Actor(), p.Merchant.ID, ref); err != nil {
		u.txError(w, r, p, err, "")
		return
	}
	msg := "synced"
	if !u.svc.CanCallProviders() {
		msg = "asked"
	}
	done(w, r, p.base()+"/t/"+ref, msg)
}

func (u *ui) review(w http.ResponseWriter, r *http.Request, p page) {
	ref, note, action := r.PathValue("ref"), r.PostFormValue("note"), r.PostFormValue("action")
	if action != "approve" && action != "reject" {
		u.notFound(w, r, p)
		return
	}
	if err := u.svc.ResolveReview(r.Context(), p.User.Actor(), p.Merchant.ID, ref, action == "approve", note); err != nil {
		u.txError(w, r, p, err, note)
		return
	}
	done(w, r, p.base()+"/t/"+ref, map[string]string{"approve": "approved", "reject": "rejected"}[action])
}

func (u *ui) txError(w http.ResponseWriter, r *http.Request, p page, err error, note string) {
	msg, ok := userError(err)
	if !ok || payment.IsCode(err, payment.CodeNotFound) {
		u.fail(w, r, p, err)
		return
	}
	if p.Err = msg; payment.IsCode(err, payment.CodeProvider) {
		p.status = http.StatusBadGateway
	}
	u.showTx(w, r, p, note)
}

// ---- Kênh ----

func (u *ui) channels(w http.ResponseWriter, r *http.Request, p page) {
	chs, err := u.svc.ListChannels(r.Context(), p.Merchant.ID, true)
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "channels", struct {
		Channels  []payment.Channel
		Providers []gateway.Info
	}{chs, u.svc.Providers()}
	u.render(w, r, http.StatusOK, "channels.html", p)
}

type fieldView struct {
	gateway.Field
	Value string // luôn rỗng với trường bí mật
	Saved bool
}

type channelForm struct {
	New                  bool
	Info                 gateway.Info
	Code, Name, Currency string
	Min, Max             string
	Enabled              bool
	Fields               []fieldView
	WebhookURL           string
}

// config lấy các trường riêng của cổng; tên ô có tiền tố để không đụng ô chung.
func config(r *http.Request, info gateway.Info) map[string]string {
	c := map[string]string{}
	for _, f := range info.Fields {
		c[f.Key] = r.PostFormValue("cfg_" + f.Key)
	}
	return c
}

func (f *channelForm) read(r *http.Request) (min, max int64, cfg map[string]string, err error) {
	f.Name, f.Min, f.Max = r.PostFormValue("name"), r.PostFormValue("min"), r.PostFormValue("max")
	f.Enabled = r.PostFormValue("enabled") == "1"
	cfg = config(r, f.Info)
	for i, v := range f.Fields {
		if !v.Secret {
			f.Fields[i].Value = cfg[v.Key]
		}
	}
	min, e1 := strconv.ParseInt(f.Min, 10, 64)
	max, e2 := strconv.ParseInt(f.Max, 10, 64)
	if e1 != nil || e2 != nil {
		err = account.Error("Hạn mức phải là số nguyên, không có dấu phân cách.")
	}
	return min, max, cfg, err
}

func (u *ui) showChannelForm(w http.ResponseWriter, r *http.Request, p page, f channelForm, err error) {
	if err != nil {
		msg, ok := userError(err)
		if !ok {
			u.fail(w, r, p, err)
			return
		}
		p.Err = msg
	}
	p.Nav, p.Data = "channels", f
	u.render(w, r, statusFor(p), "channel.html", p)
}

func (u *ui) newChannel(w http.ResponseWriter, r *http.Request, p page) {
	info, ok := u.svc.Provider(r.FormValue("provider"))
	if !ok {
		u.notFound(w, r, p)
		return
	}
	f := channelForm{New: true, Info: info, Code: info.Code + "-main", Name: info.Name, Currency: info.Currencies[0], Min: "10000", Max: "50000000"}
	for _, x := range info.Fields {
		f.Fields = append(f.Fields, fieldView{Field: x, Value: x.Default})
	}
	if r.Method != http.MethodPost {
		u.showChannelForm(w, r, p, f, nil)
		return
	}
	f.Code, f.Currency = r.PostFormValue("code"), r.PostFormValue("currency")
	min, max, cfg, err := f.read(r)
	if err == nil {
		_, err = u.svc.CreateChannel(r.Context(), p.User.Actor(), p.Merchant.ID, payment.NewChannel{Code: f.Code, Provider: info.Code,
			Name: f.Name, Currency: f.Currency, MinAmount: min, MaxAmount: max, Config: cfg})
	}
	if err != nil {
		u.showChannelForm(w, r, p, f, err)
		return
	}
	done(w, r, p.base()+"/channels/"+f.Code+"/edit", "saved")
}

func (u *ui) editChannel(w http.ResponseWriter, r *http.Request, p page) {
	c, err := u.svc.GetChannel(r.Context(), p.Merchant.ID, r.PathValue("code"))
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	info, ok := u.svc.Provider(c.Provider)
	if !ok {
		u.fail(w, r, p, account.Error("Cổng “"+c.Provider+"” hiện không được bật trên máy chủ."))
		return
	}
	f := channelForm{Info: info, Code: c.Code, Name: c.Name, Currency: c.Currency, Enabled: c.Enabled, WebhookURL: u.svc.WebhookURL(c),
		Min: strconv.FormatInt(c.MinAmount, 10), Max: strconv.FormatInt(c.MaxAmount, 10)}
	for _, x := range info.Fields {
		f.Fields = append(f.Fields, fieldView{Field: x, Value: c.Setting(x.Key), Saved: c.HasSecret(x.Key)})
	}
	if r.Method != http.MethodPost {
		u.showChannelForm(w, r, p, f, nil)
		return
	}
	min, max, cfg, err := f.read(r)
	if err == nil {
		err = u.svc.UpdateChannel(r.Context(), p.User.Actor(), p.Merchant.ID, c.Code,
			payment.ChannelUpdate{Name: f.Name, Enabled: f.Enabled, MinAmount: min, MaxAmount: max, Config: cfg})
	}
	if err != nil {
		u.showChannelForm(w, r, p, f, err)
		return
	}
	done(w, r, p.base()+"/channels/"+c.Code+"/edit", "saved")
}

// ---- API key và thành viên ----

type keyForm struct {
	Name, IPs, LimitVND, LimitUSD, Days string
	Bearer, Charge, Refund              bool
	RefundVND, RefundUSD                string
}

func (f keyForm) request() (n payment.NewAPIKey, err error) {
	n = payment.NewAPIKey{Name: f.Name, Bearer: f.Bearer, Scopes: slices.Clone(payment.PluginScopes), AllowedIPs: strings.Fields(f.IPs)}
	if f.Charge {
		n.Scopes = append(n.Scopes, payment.ScopeCharge)
		if n.DailyLimits, err = dailyLimits(f.LimitVND, f.LimitUSD); err != nil {
			return n, err
		}
	}
	if f.Refund {
		n.Scopes = append(n.Scopes, payment.ScopeRefund)
		if n.RefundLimits, err = dailyLimits(f.RefundVND, f.RefundUSD); err != nil {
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

func dailyLimits(vnd, usd string) (map[string]int64, error) {
	out := map[string]int64{}
	for cur, v := range map[string]string{"VND": vnd, "USD": usd} {
		if v = strings.TrimSpace(v); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, account.Error("Hạn mức phải là số nguyên, viết liền không dấu chấm.")
			}
			out[cur] = n
		}
	}
	return out, nil
}

func (u *ui) keys(w http.ResponseWriter, r *http.Request, p page) {
	d := struct {
		Keys   []payment.APIKey
		NewKey string // chỉ hiện một lần
		Form   keyForm
	}{Form: keyForm{Days: "365"}}
	var err error
	if r.Method == http.MethodPost {
		v := r.PostFormValue
		d.Form = keyForm{v("name"), v("ips"), v("limit_vnd"), v("limit_usd"), v("days"), v("bearer") == "1", v("charge") == "1", v("refund") == "1", v("refund_vnd"), v("refund_usd")}
		n, err := d.Form.request()
		if err == nil {
			d.NewKey, err = u.svc.CreateAPIKey(r.Context(), p.User.Actor(), p.Merchant.ID, n)
		}
		if err != nil {
			d.NewKey = ""
			var ok bool
			if p.Err, ok = userError(err); !ok {
				u.fail(w, r, p, err)
				return
			}
		} else {
			d.Form = keyForm{Days: "365"}
		}
	}
	if d.Keys, err = u.svc.ListAPIKeys(r.Context(), p.Merchant.ID); err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "keys", d
	u.render(w, r, statusFor(p), "keys.html", p)
}

func (u *ui) revokeKey(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := u.svc.RevokeAPIKey(r.Context(), p.User.Actor(), p.Merchant.ID, id); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/keys", "revoked")
}

func (u *ui) members(w http.ResponseWriter, r *http.Request, p page) {
	d := struct {
		Members []account.Member
		Email   string
		Support *account.Support
		Hours   []int
	}{Hours: account.SupportHours}
	var err error
	if r.Method == http.MethodPost {
		d.Email = r.PostFormValue("email")
		if err = u.acc.SetMember(r.Context(), p.User.Actor(), p.Merchant.ID, d.Email, account.Role(r.PostFormValue("role"))); err == nil {
			done(w, r, p.base()+"/members", "saved")
			return
		}
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
	}
	if d.Members, err = u.acc.Members(r.Context(), p.Merchant.ID); err != nil {
		u.fail(w, r, p, err)
		return
	}
	if d.Support, err = u.acc.ActiveSupport(r.Context(), p.Merchant.ID); err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "members", d
	u.render(w, r, statusFor(p), "members.html", p)
}

func (u *ui) support(w http.ResponseWriter, r *http.Request, p page) {
	var err error
	switch r.PathValue("action") {
	case "grant":
		hours, _ := strconv.Atoi(r.PostFormValue("hours"))
		err = u.acc.GrantSupport(r.Context(), p.User.Actor(), p.Merchant.ID, account.Role(r.PostFormValue("role")), hours)
	case "revoke":
		err = u.acc.RevokeSupport(r.Context(), p.User.Actor(), p.Merchant.ID)
	default:
		u.notFound(w, r, p)
		return
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, p.base()+"/members", "saved")
}

// setPassword mở bằng link gửi qua email, không cần đăng nhập.
func (u *ui) setPassword(w http.ResponseWriter, r *http.Request) {
	d := struct{ Token, Email string }{Token: r.FormValue("token")}
	var err error
	if d.Email, err = u.acc.LinkEmail(r.Context(), d.Token); err == nil && r.Method == http.MethodPost {
		if r.PostFormValue("new") != r.PostFormValue("again") {
			err = account.Error("Hai lần nhập mật khẩu không khớp.")
		} else if err = u.acc.SetPassword(r.Context(), d.Token, r.PostFormValue("new")); err == nil {
			http.Redirect(w, r, "/admin/login?msg=password", http.StatusSeeOther)
			return
		}
	}
	p := page{Data: d}
	if err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, page{}, err)
			return
		}
	}
	u.render(w, r, statusFor(p), "set_password.html", p)
}

func (u *ui) removeMember(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := u.acc.RemoveMember(r.Context(), p.User.Actor(), p.Merchant.ID, id); err != nil {
		u.fail(w, r, p, err)
		return
	}
	if id == p.User.ID { // vừa tự gỡ mình
		done(w, r, "/admin/", "removed")
		return
	}
	done(w, r, p.base()+"/members", "removed")
}
