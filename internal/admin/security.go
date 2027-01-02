package admin

import (
	"net/http"
	"strconv"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn"
)

// securityData là trang Bảo mật: passkey và mật khẩu của chính người đang đăng nhập.
type securityData struct {
	Passkeys []account.Passkey
	Key      *account.Ceremony // nil: địa chỉ trang quản trị không dùng passkey được
}

func (u *ui) password(w http.ResponseWriter, r *http.Request, p page) {
	if r.Method == http.MethodPost {
		var err error = account.Error("Hai lần nhập mật khẩu mới không khớp.")
		if r.PostFormValue("new") == r.PostFormValue("again") {
			err = u.acc.ChangePassword(r.Context(), p.User, r.PostFormValue("old"), r.PostFormValue("new"))
		}
		if err == nil {
			u.cookie(w, "", -1)
			done(w, r, "/admin/login", "password")
			return
		}
		u.security(w, r, p, err)
		return
	}
	u.security(w, r, p, nil)
}

func (u *ui) security(w http.ResponseWriter, r *http.Request, p page, err error) {
	if err != nil {
		var ok bool
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, p, err)
			return
		}
	}
	var d securityData
	if u.acc.Site().ID != "" {
		k, err := u.acc.StartPasskey(r.Context(), p.token, p.User)
		if err == nil {
			d.Key = &k
			d.Passkeys, err = u.acc.Passkeys(r.Context(), p.User.ID)
		}
		if err != nil {
			u.fail(w, r, p, err)
			return
		}
	}
	scripts(w)
	p.Nav, p.Data = "password", d
	u.render(w, r, statusFor(p), "password.html", p)
}

// passkeyForm đọc phần trình duyệt trả về, do passkey.js điền vào form.
func passkeyForm(r *http.Request) webauthn.Response {
	f := func(name string) []byte { return webauthn.Decode(r.PostFormValue(name)) }
	return webauthn.Response{ID: f("id"), ClientData: f("client"), AuthData: f("auth"), Public: f("public"), Signature: f("signature")}
}

func (u *ui) addPasskey(w http.ResponseWriter, r *http.Request, p page) {
	if err := u.acc.AddPasskey(r.Context(), p.token, p.User, r.PostFormValue("name"), passkeyForm(r)); err != nil {
		u.security(w, r, p, err)
		return
	}
	done(w, r, "/admin/password", "passkey_added")
}

func (u *ui) removePasskey(w http.ResponseWriter, r *http.Request, p page) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := u.acc.RemovePasskey(r.Context(), p.User, id); err != nil {
		u.security(w, r, p, err)
		return
	}
	done(w, r, "/admin/password", "passkey_removed")
}
