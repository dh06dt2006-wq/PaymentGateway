package admin

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

// Khớp với verifier "bi-mat-cua-website".
func connectQuery(change ...string) url.Values {
	q := url.Values{"site": {"https://shop.example"}, "platform": {"WooCommerce"}, "webhook_url": {"https://shop.example/?wc-api=x"}, "return_url": {"https://shop.example/back?a=1"},
		"state": {"0123456789abcdef"}, "challenge": {"8P6Z5kU2bpaDjtNPf0Yqn1GrYLqwDn2PqO1KRykeQZE"}, "scope": {"checkout:create payment:read payment:refund"}}
	for i := 0; i < len(change); i += 2 {
		q.Set(change[i], change[i+1])
	}
	return q
}

func (b *browser) consent(q url.Values, extra ...string) (*http.Response, string) {
	b.Helper()
	for i := 0; i < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	c := *b.c
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := c.PostForm(b.url+"/admin/connect", q)
	_, body := b.read(res, err)
	return res, body
}

func TestConnectPage(t *testing.T) {
	e := setup(t)
	path := "/admin/connect?" + connectQuery().Encode()

	// Chưa đăng nhập: qua mật khẩu và hai bước rồi quay lại đúng trang này.
	owner := e.login(account.Admin)
	e.sql(`UPDATE admin_users SET totp_last_step=0`)
	jar, _ := cookiejar.New(nil)
	b := &browser{env: e, c: &http.Client{Jar: jar}, pw: owner.pw, email: owner.email, totp: owner.totp}
	next := func(body string) string {
		_, v, _ := strings.Cut(body, `name="next" value="`)
		v, _, _ = strings.Cut(v, `"`)
		return strings.NewReplacer("&amp;", "&", "&#43;", "+").Replace(v)
	}
	_, body := b.get(path)
	if next(body) != path {
		t.Fatal("trang đăng nhập quên nơi cần quay lại", next(body))
	}
	_, body = b.post("/admin/login", "email", b.email, "password", b.pw, "next", next(body))
	if next(body) != path {
		t.Fatal("bước hai quên nơi cần quay lại", next(body))
	}
	res, err := b.c.PostForm(b.url+"/admin/2fa", url.Values{"code": {b.code(0)}, "next": {path}})
	_, body = b.read(res, err)
	if !strings.Contains(body, "Kết nối shop.example") || !strings.Contains(res.Header.Get("Content-Security-Policy"), "form-action 'self' https://shop.example;") {
		t.Fatal(res.Status, res.Header, body)
	}
	for _, evil := range []string{"https://ke-gian.example/admin/", "//ke-gian.example/admin/", "/admin/../x", "javascript:alert(1)"} {
		if _, body := b.get("/admin/login?next=" + url.QueryEscape(evil)); next(body) != "/admin/" {
			t.Error("đăng nhập xong bị đưa ra ngoài", evil, next(body))
		}
	}

	// Yêu cầu sai thì báo lỗi tại chỗ, không chuyển hướng và không có nút nào dẫn về địa chỉ lạ.
	for _, c := range [][2]string{{"return_url", "https://ke-gian.example/"}, {"webhook_url", "https://ke-gian.example/"}, {"site", "http://shop.example"}, {"challenge", "x"}, {"scope", "card:charge"}} {
		if code, body := b.get("/admin/connect?" + connectQuery(c[0], c[1]).Encode()); code != 400 || strings.Contains(body, `href="https://ke-gian`) {
			t.Error(c, code)
		}
		if res, _ := b.consent(connectQuery(c[0], c[1]), "merchant", "a", "mine", "1"); res.StatusCode != 400 {
			t.Error(c, res.StatusCode)
		}
	}

	refuse := func(why string, extra ...string) {
		t.Helper()
		if res, _ := b.consent(connectQuery(), extra...); res.StatusCode != 400 || res.Header.Get("Location") != "" {
			t.Error(why, res.StatusCode)
		}
	}
	refuse("chưa xác nhận là website của mình", "merchant", "a")
	refuse("chọn merchant không thuộc quyền", "merchant", "b", "mine", "1")
	refuse("hoàn tiền không có hạn mức", "merchant", "a", "mine", "1", "refund", "1")
	req, _ := http.NewRequest("POST", b.url+"/admin/connect", strings.NewReader(connectQuery("merchant", "a", "mine", "1").Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := b.read(b.c.Do(req)); code != 403 {
		t.Error("trang khác tự gửi được form đồng ý", code)
	}

	res, _ = b.consent(connectQuery(), "merchant", "a", "mine", "1")
	to, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != 303 || to.Host != "shop.example" || to.Query().Get("state") != "0123456789abcdef" || to.Query().Get("a") != "1" {
		t.Fatal(res.StatusCode, to)
	}
	out, err := e.svc.Connect(t.Context(), to.Query().Get("code"), "bi-mat-cua-website")
	if err != nil || strings.Join(out.Scopes, " ") != "checkout:create payment:read" || out.Merchant != "Shop a" {
		t.Fatal(err, out.Scopes, "không đánh dấu thì không có quyền hoàn tiền")
	}
	if _, body := b.get("/admin/m/a/integration"); !strings.Contains(body, "https://shop.example") || strings.Contains(body, out.APIKey) {
		t.Error("trang Tích hợp phải hiện website", body)
	}
	if _, body := b.get("/admin/m/a/keys"); strings.Contains(body, "<td>shop.example") {
		t.Error("key của website không thuộc trang API key")
	}
	if code, body := b.post("/admin/m/a/connections/1/remove"); code != 200 || !strings.Contains(body, "Đã ngắt kết nối") || !strings.Contains(body, "Chưa có website nào") {
		t.Error(code, body)
	}
	if _, err := e.svc.Authenticate(e.ctx, payment.Credentials{KeyID: strings.Split(out.APIKey, "_")[1]}); !payment.IsCode(err, payment.CodeUnauthorized) {
		t.Error("ngắt rồi mà key còn sống", err)
	}

	// Người chỉ có quyền xem không kết nối được.
	e.sql(`UPDATE merchant_users SET role='operator' WHERE merchant_id=1`)
	if _, body := b.get(path); !strings.Contains(body, "không có quyền Quản trị ở cửa hàng nào") || strings.Contains(body, "Đồng ý kết nối") {
		t.Error(body)
	}
	refuse("không có quyền Quản trị", "merchant", "a", "mine", "1")
}
