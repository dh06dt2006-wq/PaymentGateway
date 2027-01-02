package admin

import (
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
)

// Thao tác nhạy cảm cần nhập lại mã nếu lần nhập trước đã lâu. Mở form thì hạn ngắn hơn
// lúc gửi, để người dùng không điền xong mới bị hỏi mã và mất chữ đã nhập.
const (
	openWithin   = 10 * time.Minute
	submitWithin = 30 * time.Minute
)

func remoteIP(r *http.Request) string {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	return ip
}

func (u *ui) sensitive(next pageFunc) pageFunc {
	return func(w http.ResponseWriter, r *http.Request, p page) {
		within, back := openWithin, r.URL.RequestURI()
		if r.Method == http.MethodPost {
			within, back = submitWithin, "/admin/"
			if ref, err := url.Parse(r.Referer()); err == nil {
				back = ref.RequestURI()
			}
		}
		if time.Since(*p.User.ConfirmedAt) > within {
			http.Redirect(w, r, "/admin/2fa?next="+url.QueryEscape(back), http.StatusSeeOther)
			return
		}
		next(w, r, p)
	}
}

// localPath chỉ nhận đường dẫn trong trang quản trị, để không bị dùng để chuyển hướng ra ngoài.
func localPath(v string) string {
	u, err := url.Parse(v)
	if err != nil || u.Host != "" || u.Scheme != "" || !strings.HasPrefix(u.Path, "/admin/") || strings.Contains(u.Path, "..") || strings.HasPrefix(u.Path, "/admin/2fa") {
		return "/admin/"
	}
	return u.RequestURI()
}

type twoFactorData struct {
	Setup    bool
	Secret   string
	QR       template.HTML
	Recovery []string
	Next     string
	Key      *account.Ceremony // khác nil: tài khoản có passkey
}

func (u *ui) twoFactor(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := r.Cookie(cookieName)
	if err != nil {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	usr, ok, err := u.acc.Session(ctx, c.Value)
	p := page{User: usr}
	if err != nil {
		u.fail(w, r, page{}, err)
		return
	}
	if !ok {
		http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
		return
	}
	d := twoFactorData{Setup: !usr.HasTOTP, Next: localPath(r.FormValue("next"))}
	if r.Method == http.MethodPost {
		var token string
		if d.Setup {
			token, d.Recovery, err = u.acc.EnableTOTP(ctx, c.Value, usr, r.PostFormValue("code"), remoteIP(r))
		} else if r.PostForm.Has("passkey") {
			token, err = u.acc.ConfirmPasskey(ctx, c.Value, usr, passkeyForm(r), remoteIP(r))
		} else {
			token, err = u.acc.Confirm(ctx, c.Value, usr, r.PostFormValue("code"), remoteIP(r))
		}
		if err == nil {
			u.cookie(w, token, int(account.SessionTTL.Seconds()))
			if d.Setup {
				p.Data = d
				u.render(w, r, http.StatusOK, "twofactor.html", p)
				return
			}
			to := d.Next
			if usr.ConfirmedAt != nil && !strings.Contains(to, "?") {
				to += "?msg=confirmed"
			}
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		if p.Err, ok = userError(err); !ok {
			u.fail(w, r, page{}, err)
			return
		}
	}
	if d.Setup {
		if d.Secret, err = u.acc.StartTOTP(ctx, usr); err != nil {
			u.fail(w, r, page{}, err)
			return
		}
		d.QR = qrSVG(account.SetupURI(usr.Email, d.Secret), "Mã QR thiết lập")
	}
	if usr.Passkeys > 0 {
		k, err := u.acc.StartPasskey(ctx, c.Value, usr)
		if err != nil {
			u.fail(w, r, page{}, err)
			return
		}
		d.Key = &k
		scripts(w)
	}
	p.Data = d
	status := http.StatusOK
	if p.Err != "" {
		status = http.StatusUnauthorized
	}
	u.render(w, r, status, "twofactor.html", p)
}

// qrSVG vẽ mã QR bằng SVG nhúng thẳng trong trang, khoá không đi qua URL hay dịch vụ nào khác. text dài quá 2 KB thì
// không vẽ được; link và email dùng ở đây luôn ngắn hơn nhiều.
func qrSVG(text, label string) template.HTML {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return ""
	}
	var b strings.Builder
	n := c.Size + 8
	fmt.Fprintf(&b, `<svg class="qr" viewBox="0 0 %d %d" role="img" aria-label="%s"><path fill="#fff" d="M0 0h%dv%dH0z"/><path fill="#000" d="`, n, n, template.HTMLEscapeString(label), n, n)
	for y := range c.Size {
		for x := range c.Size {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return template.HTML(b.String())
}
