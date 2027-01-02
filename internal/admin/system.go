package admin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// System là phần của trang quản trị nói về chính bản cài này.
type System struct {
	Version, PublicURL string
	AdminURL           string
	Check              func(context.Context) []ops.Result
	Signup             account.SignupPolicy // TermsURL rỗng: không cho tự mở cửa hàng
}

type setupForm struct{ Token, Email, Name, Code, Tail string }

// setup là trang thiết lập lần đầu. Chỉ mở được bằng link lấy từ máy chủ, và chỉ khi chưa có tài khoản nào.
func (u *ui) setup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	v := r.FormValue
	f := setupForm{Token: v("token"), Email: v("email"), Name: v("name"), Code: v("code"), Tail: v("key_tail")}
	err := u.acc.CheckSetup(ctx, f.Token)
	if err == nil && r.Method == http.MethodPost {
		switch {
		case v("password") != v("again"):
			err = account.Error("Hai lần nhập mật khẩu không khớp.")
		case !u.acc.HasKeyTail(f.Tail):
			err = account.Error("8 ký tự cuối của khoá chính không đúng. Mở bản sao bạn vừa cất, không mở file trên máy chủ, để chắc bản sao dùng được.")
		default:
			err = u.acc.FinishSetup(store.System(ctx), f.Token, f.Email, v("password"), func(tx pgx.Tx, by audit.Actor) error {
				id, err := payment.CreateMerchantTx(ctx, tx, by, f.Code, f.Name)
				if err != nil {
					return err
				}
				return account.AddOwner(ctx, tx, by, id, by.Name)
			})
		}
		if err == nil {
			token, err := u.acc.Login(ctx, f.Email, v("password"), remoteIP(r))
			if err != nil {
				u.fail(w, r, page{}, err)
				return
			}
			u.cookie(w, token, int(account.SessionTTL.Seconds()))
			http.Redirect(w, r, "/admin/2fa?next=/admin/m/"+f.Code+"/channels", http.StatusSeeOther)
			return
		}
	}
	p := page{Data: f}
	if err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, page{}, err)
			return
		}
		if errors.Is(err, account.ErrSetupLink) {
			p.Data = setupForm{}
			u.render(w, r, http.StatusNotFound, "setup.html", p)
			return
		}
	}
	u.render(w, r, statusFor(p), "setup.html", p)
}

func (u *ui) system(w http.ResponseWriter, r *http.Request, p page) {
	d := struct {
		Version   string
		Results   []ops.Result
		State     ops.State
		Status    string // địa chỉ trang trạng thái
		Notice    string
		Incidents []ops.Incident
	}{Version: u.sys.Version, Results: u.sys.Check(r.Context()), Status: u.sys.PublicURL + "/status"}
	var err error
	if d.State, err = ops.Load(r.Context(), u.db); err == nil {
		d.Notice, err = ops.Notice(r.Context(), u.db)
	}
	if err == nil {
		d.Incidents, err = ops.Incidents(store.System(r.Context()), u.db, 0, 30*24*time.Hour)
	}
	if err != nil {
		u.fail(w, r, p, err)
		return
	}
	p.Nav, p.Data = "system", d
	u.render(w, r, http.StatusOK, "system.html", p)
}

func (u *ui) setNotice(w http.ResponseWriter, r *http.Request, p page) {
	text := strings.TrimSpace(r.PostFormValue("notice"))
	if utf8.RuneCountInString(text) > 500 || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		u.fail(w, r, p, account.Error("Thông báo dài tối đa 500 ký tự."))
		return
	}
	if err := ops.SetNotice(r.Context(), u.db, p.User.Actor(), text); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, "/admin/system", "noticed")
}

func (u *ui) ackRestore(w http.ResponseWriter, r *http.Request, p page) {
	if err := ops.AckRestore(r.Context(), u.db, p.User.Actor()); err != nil {
		u.fail(w, r, p, err)
		return
	}
	done(w, r, "/admin/system", "resolved")
}
