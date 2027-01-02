package admin

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn/softkey"
)

var challengeOf = regexp.MustCompile(`data-challenge="([\w-]+)"`)

// challenge đọc câu đố trong trang vừa mở.
func (b *browser) challenge(body string) []byte {
	b.Helper()
	m := challengeOf.FindStringSubmatch(body)
	if m == nil {
		b.Fatal("trang không có câu đố", body)
	}
	return webauthn.Decode(m[1])
}

func passkeyFields(r webauthn.Response) []string {
	e := webauthn.Encode
	return []string{"passkey", "1", "id", e(r.ID), "client", e(r.ClientData), "auth", e(r.AuthData), "public", e(r.Public), "signature", e(r.Signature)}
}

// again đăng nhập lại bằng mật khẩu ở một trình duyệt mới và trả trang hỏi bước hai.
func (b *browser) again() (*browser, string) {
	b.Helper()
	jar, _ := cookiejar.New(nil)
	n := &browser{env: b.env, c: &http.Client{Jar: jar}, pw: b.pw, email: b.email, totp: b.totp, recovery: b.recovery}
	code, body := n.post("/admin/login", "email", b.email, "password", b.pw)
	if code != 200 {
		b.Fatal(code, body)
	}
	return n, body
}

func TestPasskey(t *testing.T) {
	e := setup(t)
	a := e.login(account.Admin)
	if code, body := a.get("/admin/password"); code != 200 || !strings.Contains(body, "https với tên miền riêng") || strings.Contains(body, "<script") {
		t.Error("địa chỉ là IP thì không mời thêm passkey", code)
	}
	e.acc.UsePasskeys("https://admin.example")
	site, key := e.acc.Site(), softkey.New()

	res, err := a.c.Get(e.url + "/admin/password")
	e.must(err)
	if got := res.Header.Get("Content-Security-Policy"); !strings.HasSuffix(got, "; script-src 'self'") || !strings.HasPrefix(got, "default-src 'none'") {
		t.Error(got)
	}
	_, body := a.read(res, nil)
	c := a.challenge(body)
	if _, body := a.get("/admin/password"); string(a.challenge(body)) != string(c) {
		t.Error("mở thêm tab không được làm hỏng tab đang mở")
	}
	add := func(name string, r webauthn.Response) (int, string) {
		return a.post("/admin/passkeys", append(passkeyFields(r), "name", name)...)
	}
	if code, body := add(" ", key.Create(site, c)); code != 400 || !strings.Contains(body, "Đặt tên cho passkey") {
		t.Error(code, body)
	}
	code, body := add("Điện thoại", key.Create(webauthn.NewSite("https://admin.example.evil"), c))
	if code != 400 || !strings.Contains(body, "ở https://admin.example.") {
		t.Error("tạo ở trang giả", code, body)
	}
	if code, _ := add("Điện thoại", key.Create(site, c)); code != 400 {
		t.Error("câu đố đã thử thì không dùng lại được", code)
	}
	_, body = a.get("/admin/password")
	if code, body := add("Điện thoại", key.Create(site, a.challenge(body))); code != 200 || !strings.Contains(body, "Đã thêm passkey") || !strings.Contains(body, "Điện thoại") || !strings.Contains(body, "Chưa dùng") {
		t.Fatal(code, body)
	}
	_, body = a.get("/admin/password")
	if !strings.Contains(body, `data-keys="`+webauthn.Encode(key.ID)+`"`) {
		t.Error("trình duyệt phải biết khoá nào đã thêm")
	}
	if code, body := add("Lại", key.Create(site, a.challenge(body))); code != 400 || !strings.Contains(body, "đã được thêm") {
		t.Error(code, body)
	}
	if n := e.count(`SELECT count(*) FROM mails WHERE recipient=$1 AND subject LIKE 'Passkey mới%'`, a.email); n != 1 {
		t.Error("chủ tài khoản phải được báo", n)
	}

	// Trang giả có mật khẩu và mã 6 số cũng không vào được.
	b, body := a.again()
	if !strings.Contains(body, "Đăng nhập bằng passkey") || !strings.Contains(body, "đúng là <strong>admin.example</strong>") {
		t.Fatal(body)
	}
	if code, body := b.post("/admin/2fa", "code", b.code(1)); code != 401 || !strings.Contains(body, "không nhận mã 6 số") {
		t.Error(code, body)
	}
	_, body = b.get("/admin/2fa")
	c = b.challenge(body)
	if code, body := b.post("/admin/2fa", passkeyFields(key.Get(webauthn.NewSite("https://admin-example.evil"), c))...); code != 401 || !strings.Contains(body, "chỉ dùng được khi mở") {
		t.Error(code, body)
	}
	if code, _ := b.post("/admin/2fa", passkeyFields(key.Get(site, c))...); code != 401 {
		t.Error("dùng lại câu đố", code)
	}
	_, body = b.get("/admin/2fa")
	if code, body := b.post("/admin/2fa", passkeyFields(softkey.New().Get(site, b.challenge(body)))...); code != 401 || !strings.Contains(body, "không thuộc tài khoản") {
		t.Error(code, body)
	}
	if _, body := b.get("/admin/"); !strings.Contains(body, "Đăng nhập bằng passkey") {
		t.Error("chưa qua bước hai đã vào được")
	}
	_, body = b.get("/admin/2fa?next=/admin/m/a/keys")
	key.Count = 5
	if code, body := b.post("/admin/2fa", append(passkeyFields(key.Get(site, b.challenge(body))), "next", "/admin/m/a/keys")...); code != 200 || !strings.Contains(body, "API key") {
		t.Fatal(code, body)
	}
	if n := e.count(`SELECT count(*) FROM passkeys WHERE sign_count=5 AND last_used_at IS NOT NULL`); n != 1 {
		t.Error("phải lưu số đếm mới")
	}

	// Xác nhận lại trước thao tác nhạy cảm cũng bằng passkey, và khoá bị sao chép thì bị từ chối.
	e.sql(`UPDATE admin_sessions SET confirmed_at = now() - interval '1 hour'`)
	_, body = b.get("/admin/m/a/keys")
	if !strings.Contains(body, "dùng lại passkey") {
		t.Fatal(body)
	}
	if code, body := b.post("/admin/2fa", passkeyFields(key.Get(site, b.challenge(body)))...); code != 401 || !strings.Contains(body, "bị sao chép") {
		t.Error(code, body)
	}
	if code, body := b.post("/admin/2fa", "code", a.recovery[0]); code != 200 || !strings.Contains(body, "Đã xác nhận") {
		t.Error("mã dự phòng vẫn phải dùng được", code)
	}

	// Gỡ hết passkey thì quay về mã 6 số.
	id := e.count(`SELECT max(id) FROM passkeys`)
	pw, err := e.acc.CreateUser(e.ctx, audit.CLI, "khac@example.com", false)
	e.must(err)
	other := e.browser("khac@example.com", pw)
	if code, body := other.post("/admin/passkeys/" + fmt.Sprint(id) + "/remove"); code != 400 || !strings.Contains(body, "đã được gỡ") || e.count(`SELECT count(*) FROM passkeys`) != 1 {
		t.Error("gỡ được passkey của người khác", code)
	}
	if code, body := b.post("/admin/passkeys/" + fmt.Sprint(id) + "/remove"); code != 200 || !strings.Contains(body, "Đã gỡ passkey") {
		t.Error(code, body)
	}
	n, body := a.again()
	if !strings.Contains(body, "Nhập mã hai bước") {
		t.Fatal(body)
	}
	if code, _ := n.post("/admin/2fa", "code", n.code(1)); code != 200 {
		t.Error(code)
	}
}

// Đổi tên miền trang quản trị thì passkey cũ vô dụng, không được khoá người dùng ở ngoài.
func TestPasskeyMovedSite(t *testing.T) {
	e := setup(t)
	a := e.login("")
	e.acc.UsePasskeys("https://cu.example")
	_, body := a.get("/admin/password")
	if code, _ := a.post("/admin/passkeys", append(passkeyFields(softkey.New().Create(e.acc.Site(), a.challenge(body))), "name", "x")...); code != 200 {
		t.Fatal(code)
	}
	if _, body := a.get("/admin/users"); !strings.Contains(body, "dùng passkey") {
		t.Error("danh sách tài khoản phải cho biết ai dùng passkey")
	}
	e.acc.UsePasskeys("https://moi.example")
	b, body := a.again()
	if !strings.Contains(body, "Nhập mã hai bước") {
		t.Fatal(body)
	}
	if code, _ := b.post("/admin/2fa", "code", b.code(1)); code != 200 {
		t.Error(code)
	}

	// Gỡ hai bước là gỡ cả passkey.
	id, err := e.acc.UserID(e.ctx, a.email)
	e.must(err)
	e.must(e.acc.ResetTOTP(e.ctx, account.User{ID: id, Email: a.email}.Actor(), id))
	if n := e.count(`SELECT count(*) FROM passkeys`); n != 0 {
		t.Error(n)
	}
}

func TestPasskeyLimit(t *testing.T) {
	e := setup(t)
	a := e.login("")
	e.acc.UsePasskeys("https://a.example")
	e.sql(`INSERT INTO passkeys (user_id, rp_id, credential_id, public_key, name) SELECT u.id, 'a.example', ('k' || i)::bytea, '', 'k' FROM admin_users u, generate_series(1,10) i`)
	_, body := a.get("/admin/password")
	if code, body := a.post("/admin/passkeys", append(passkeyFields(softkey.New().Create(e.acc.Site(), a.challenge(body))), "name", "x")...); code != 400 || !strings.Contains(body, "tối đa 10") {
		t.Error(code, body)
	}
}

// Trình duyệt thật với khoá ảo của Chromium, chạy bằng scripts/test-browser.sh.
func TestPasskeyBrowser(t *testing.T) {
	script := os.Getenv("PASSKEY_TEST")
	if script == "" {
		t.Skip("chưa đặt PASSKEY_TEST")
	}
	e := setup(t)
	a := e.login(account.Admin)
	u, _ := url.Parse(e.url)
	base := "http://localhost:" + u.Port() // IP thì trình duyệt không cho dùng passkey
	e.acc.UsePasskeys(base)
	out, err := exec.Command("node", script, base, a.email, a.pw, a.recovery[0], a.recovery[1]).CombinedOutput()
	t.Logf("%s", out)
	e.must(err)
}
