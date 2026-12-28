package admin

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
)

func (e *env) sql(q string, args ...any) {
	e.Helper()
	_, err := e.db.Exec(e.ctx, q, args...)
	e.must(err)
}

func TestTwoFactorLogin(t *testing.T) {
	e := setup(t)
	a := e.login(account.Admin)
	fresh := func() *browser {
		jar, _ := cookiejar.New(nil)
		b := &browser{env: e, c: &http.Client{Jar: jar}, totp: a.totp}
		if _, body := b.post("/admin/login", "email", a.email, "password", a.pw); !strings.Contains(body, "Nhập mã hai bước") || strings.Contains(body, a.totp) {
			t.Fatal("chỉ có mật khẩu thì không được thấy khoá hay vào trong", body)
		}
		return b
	}
	b := fresh()
	for _, path := range []string{"/admin/", "/admin/m/a", "/admin/m/a/keys", "/admin/password"} {
		if _, body := b.get(path); !strings.Contains(body, "Nhập mã hai bước") {
			t.Error("mới qua mật khẩu đã vào được", path)
		}
	}
	if code, body := b.post("/admin/2fa", "code", a.code(0)); code != 401 || !strings.Contains(body, "đã dùng") {
		t.Error("mã đã dùng lúc thiết lập phải bị từ chối", code)
	}
	u, _ := url.Parse(e.url + "/admin")
	before := b.c.Jar.Cookies(u)[0].Value
	if code, body := b.post("/admin/2fa", "code", b.code(1)); code != 200 || !strings.Contains(body, "Shop a") {
		t.Error(code, body)
	}
	if b.c.Jar.Cookies(u)[0].Value == before {
		t.Error("qua hai bước phải đổi token phiên")
	}

	// Mã dự phòng: dùng được một lần, viết thường và thiếu gạch cũng được.
	if len(a.recovery) != 8 {
		t.Fatal(a.recovery)
	}
	rc := strings.ToLower(strings.ReplaceAll(a.recovery[3], "-", ""))
	if _, body := fresh().post("/admin/2fa", "code", rc); !strings.Contains(body, "Shop a") {
		t.Error(body)
	}
	c := fresh()
	if code, _ := c.post("/admin/2fa", "code", rc); code != 401 {
		t.Error("mã dự phòng dùng lại", code)
	}
	for range 12 {
		c.post("/admin/2fa", "code", "000000")
	}
	e.sql(`UPDATE admin_users SET totp_last_step=0`)
	if code, body := c.post("/admin/2fa", "code", c.code(0)); code != 401 || !strings.Contains(body, "quá nhiều lần") {
		t.Error("phải chặn dò mã", code)
	}
}

func TestSensitiveActionsNeedFreshCode(t *testing.T) {
	e := setup(t)
	b := e.login("")
	const p = "/admin/m/a/keys"
	age := func(d string) { e.sql(`UPDATE admin_sessions SET confirmed_at = now() - $1::interval`, d) }
	age("20 minutes")
	if _, body := b.get("/admin/m/a/payments"); !strings.Contains(body, "<h1>Thanh toán</h1>") {
		t.Error("trang thường không hỏi lại mã")
	}
	if _, body := b.get(p); !strings.Contains(body, "Xác nhận lại") || !strings.Contains(body, `value="`+p+`"`) {
		t.Error("mở form nhạy cảm phải hỏi mã", body)
	}
	if _, body := b.post(p, "name", "đang điền dở", "days", "90"); !strings.Contains(body, "pgs_") {
		t.Error("đang điền dở thì vẫn gửi được", body)
	}
	age("31 minutes")
	if _, body := b.post(p, "name", "quá lâu", "days", "90"); !strings.Contains(body, "Xác nhận lại") {
		t.Error("để quá lâu phải hỏi mã")
	}
	var n int
	e.must(e.db.QueryRow(e.ctx, `SELECT count(*) FROM api_keys WHERE name='quá lâu'`).Scan(&n))
	if n != 0 {
		t.Error("đã tạo key khi chưa xác nhận")
	}
	if _, body := b.post("/admin/2fa", "code", b.code(1), "next", p); !strings.Contains(body, "<h1>API key</h1>") || !strings.Contains(body, "Đã xác nhận") {
		t.Error(body)
	}
	for in, want := range map[string]string{"/admin/m/a": "/admin/m/a", "https://evil.example/admin/": "/admin/", "//evil.example/admin/": "/admin/",
		"/admin/../x": "/admin/", "": "/admin/", "/admin/2fa": "/admin/", "javascript:alert(1)": "/admin/", `/\evil.example`: "/admin/"} {
		if got := localPath(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestResetTwoFactorAndNotices(t *testing.T) {
	e := setup(t)
	root, a := e.login(""), e.login(account.Admin)
	id, err := e.acc.UserID(e.ctx, a.email)
	e.must(err)
	if _, body := root.post("/admin/users/" + itoa(id) + "/reset-2fa"); !strings.Contains(body, "chưa thiết lập hai bước") {
		t.Error(body)
	}
	if _, body := a.get("/admin/"); !strings.Contains(body, "Đăng nhập quản trị") {
		t.Error("gỡ hai bước phải đóng mọi phiên")
	}
	if _, body := a.post("/admin/login", "email", a.email, "password", a.pw); totpKey.FindString(body) == "" || strings.Contains(body, a.totp) {
		t.Error("phải thiết lập lại bằng khoá mới")
	}
	me, err := e.acc.UserID(e.ctx, root.email)
	e.must(err)
	if code, _ := root.post("/admin/users/" + itoa(me) + "/reset-2fa"); code != 400 {
		t.Error("tự gỡ của mình", code)
	}

	// Đổi tên miền ở merchant a: người chỉ quản trị a không nhận email của b.
	e.sql(`DELETE FROM mails`)
	e.must(e.svc.SetReturnOrigins(e.ctx, audit.CLI, e.ids["b"], []string{"https://b.example"}))
	e.must(e.svc.SetReturnOrigins(e.ctx, audit.CLI, e.ids["a"], []string{"https://a.example"}))
	var to, subject string
	e.must(e.db.QueryRow(e.ctx, `SELECT string_agg(recipient, ','), string_agg(subject, ',') FROM mails`).Scan(&to, &subject))
	if to != root.email+","+root.email+","+a.email || strings.Count(subject, "Shop a") != 2 {
		t.Error(to, subject)
	}
}

// Nhiều bản cùng chạy, dò mã dồn dập cùng lúc: tổng số lần được thử vẫn không quá giới hạn.
func TestGuessLimitAcrossInstances(t *testing.T) {
	e := setup(t)
	a := e.login(account.Admin)
	other := account.New(e.db, e.kr)
	e.sql(`DELETE FROM login_failures`)
	var tried atomic.Int32
	var wg sync.WaitGroup
	for i := range 40 {
		s := []*account.Service{e.acc, other}[i%2]
		wg.Go(func() {
			if _, err := s.Login(e.ctx, a.email, "sai mật khẩu", "203.0.113.5"); err == account.ErrBadLogin {
				tried.Add(1)
			}
		})
	}
	wg.Wait()
	if n := tried.Load(); n != 10 {
		t.Error("số lần được thử", n)
	}
	if _, err := other.Login(e.ctx, a.email, a.pw, "203.0.113.5"); err != account.ErrTooMany {
		t.Error("bản kia cũng phải chặn", err)
	}
	if _, err := other.Login(e.ctx, a.email, a.pw, "203.0.113.6"); err != nil {
		t.Error("IP khác vẫn vào được", err)
	}
}
