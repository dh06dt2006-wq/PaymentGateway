package admin

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

// Người lạ tự mở cửa hàng, và phần người vận hành xem các cửa hàng đó.

type signupData struct {
	account.Signup
	Token string
	Sent  bool
}

func (u *ui) signup(w http.ResponseWriter, r *http.Request) {
	d := signupData{Signup: account.Signup{Email: r.PostFormValue("email"), Shop: r.PostFormValue("shop"), Website: r.PostFormValue("website"), TermsURL: u.sys.Signup.TermsURL}}
	var err error
	if r.Method == http.MethodPost {
		if r.PostFormValue("terms") != "1" {
			err = account.Error("Bạn cần đồng ý với điều khoản thì mới mở được cửa hàng.")
		} else if _, err = payment.CheckShop(d.Shop, d.Website); err == nil {
			err = u.acc.RequestSignup(r.Context(), u.sys.Signup, d.Signup, remoteIP(r))
		}
		d.Sent = err == nil
	}
	u.open(w, r, "signup.html", d, err)
}

// open hiện một trang cho người chưa đăng nhập, kèm lỗi nếu có.
func (u *ui) open(w http.ResponseWriter, r *http.Request, name string, data any, err error) {
	p := page{Data: data}
	if err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, page{}, err)
			return
		}
	}
	u.render(w, r, statusFor(p), name, p)
}

func (u *ui) confirmSignup(w http.ResponseWriter, r *http.Request) {
	ctx, d := r.Context(), signupData{Token: r.FormValue("token")}
	var err error
	if d.Signup, err = u.acc.PendingSignup(ctx, d.Token); err == nil && r.Method == http.MethodPost {
		if r.PostFormValue("new") != r.PostFormValue("again") {
			err = account.Error("Hai lần nhập mật khẩu không khớp.")
		} else {
			var code, email, session string
			email, err = u.acc.FinishSignup(ctx, u.sys.Signup, d.Token, r.PostFormValue("new"), func(ctx context.Context, tx pgx.Tx, by audit.Actor, n account.Signup) (id int64, err error) {
				id, code, err = payment.OpenShop(ctx, tx, by, payment.NewShop{Name: n.Shop, Website: n.Website, TermsURL: n.TermsURL})
				return id, err
			})
			if err == nil {
				session, err = u.acc.Login(ctx, email, r.PostFormValue("new"), remoteIP(r))
			}
			if err == nil {
				u.cookie(w, session, int(account.SessionTTL.Seconds()))
				http.Redirect(w, r, "/admin/2fa?next="+url.QueryEscape("/admin/m/"+code+"/payments"), http.StatusSeeOther)
				return
			}
		}
	}
	u.open(w, r, "signup_confirm.html", d, err)
}

// addShop: người đã có tài khoản mở thêm cửa hàng.
func (u *ui) addShop(w http.ResponseWriter, r *http.Request, p page) {
	d := homeData{Name: r.PostFormValue("name"), Website: r.PostFormValue("website")}
	var code string
	var err error = account.Error("Bạn cần đồng ý với điều khoản thì mới mở được cửa hàng.")
	if r.PostFormValue("terms") == "1" {
		err = u.acc.AddShop(r.Context(), u.sys.Signup, p.User, func(ctx context.Context, tx pgx.Tx, by audit.Actor) (id int64, err error) {
			id, code, err = payment.OpenShop(ctx, tx, by, payment.NewShop{Name: d.Name, Website: d.Website, TermsURL: u.sys.Signup.TermsURL})
			return id, err
		})
	}
	if err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
		u.showHome(w, r, p, d)
		return
	}
	done(w, r, "/admin/m/"+code+"/channels", "shop_opened")
}

func (u *ui) forgot(w http.ResponseWriter, r *http.Request) {
	d := struct {
		Email string
		Sent  bool
	}{Email: r.PostFormValue("email")}
	var err error
	if r.Method == http.MethodPost {
		err = u.acc.Forgot(r.Context(), d.Email, remoteIP(r))
		d.Sent = err == nil
	}
	u.open(w, r, "forgot.html", d, err)
}

// plan là trang hạn mức và gói của merchant.
func (u *ui) plan(w http.ResponseWriter, r *http.Request, p page) {
	u.showPlan(w, r, p, r.URL.Query().Get("note"))
}

type planData struct {
	payment.Shop
	Note string
}

func (u *ui) showPlan(w http.ResponseWriter, r *http.Request, p page, note string) {
	d := planData{Note: note}
	var err error
	if d.Shop, err = u.svc.Shop(r.Context(), p.Merchant.ID); err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "plan", d
	u.render(w, r, statusFor(p), "plan.html", p)
}

func (u *ui) askReview(w http.ResponseWriter, r *http.Request, p page) {
	note := r.PostFormValue("note")
	if err := u.svc.RequestReview(r.Context(), p.User.Actor(), p.Merchant.ID, note); err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
		u.showPlan(w, r, p, note)
		return
	}
	done(w, r, p.base()+"/plan", "review_asked")
}

// shopID tìm merchant cho trang của người vận hành. Không đi qua u.merchant vì người vận hành không có quyền bên trong.
func (u *ui) shopID(r *http.Request) (int64, error) {
	return u.svc.MerchantID(r.Context(), r.PathValue("m"))
}

type shopData struct {
	payment.Shop
	Owners  []account.Member
	Reports []payment.AbuseReport
}

func (u *ui) shop(w http.ResponseWriter, r *http.Request, p page) {
	var d shopData
	id, err := u.shopID(r)
	if err == nil {
		d.Shop, err = u.svc.Shop(r.Context(), id)
	}
	if err == nil {
		d.Owners, err = u.acc.Members(r.Context(), id)
	}
	if err == nil {
		d.Reports, err = u.svc.AbuseReports(r.Context(), id)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "home", d
	u.render(w, r, http.StatusOK, "shop.html", p)
}

func (u *ui) approveShop(w http.ResponseWriter, r *http.Request, p page) {
	id, err := u.shopID(r)
	if err == nil {
		err = u.svc.Approve(r.Context(), p.User.Actor(), id)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, "/admin/shops/"+r.PathValue("m"), "shop_approved")
}

// amounts viết hạn mức theo từng loại tiền trên một dòng.
func amounts(m map[string]int64) string {
	var out []string
	for _, cur := range slices.Sorted(maps.Keys(m)) {
		out = append(out, payment.FormatMoney(m[cur], cur))
	}
	return cmp.Or(strings.Join(out, ", "), "Không giới hạn")
}
