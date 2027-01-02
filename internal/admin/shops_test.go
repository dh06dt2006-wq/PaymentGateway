package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

const terms = "https://gw.example/dieu-khoan-2027"

// central mở trang quản trị cho người lạ tự đăng ký, gửi được email.
func central(t *testing.T, max int) *env {
	e := setup(t)
	e.acc.UseLinks("https://admin.example")
	e.serve(System{Check: func(context.Context) []ops.Result { return nil }, Signup: account.SignupPolicy{TermsURL: terms, DailyMax: max}})
	return e
}

func (e *env) stranger() *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{env: e, c: &http.Client{Jar: jar}}
}

var linkIn = regexp.MustCompile(`https://admin\.example(/admin/\S+)`)

// mailed trả thư gần nhất gửi cho email và link trong đó.
func (e *env) mailed(email string) (subject, link string) {
	e.Helper()
	var body string
	e.must(e.db.QueryRow(e.ctx, `SELECT subject, body FROM mails WHERE recipient=$1 ORDER BY id DESC LIMIT 1`, email).Scan(&subject, &body))
	if m := linkIn.FindStringSubmatch(body); m != nil {
		link = m[1]
	}
	return subject, link
}

const newPw = "mat khau du dai 1"

// openShop đi trọn đường đăng ký của một người lạ.
func (e *env) openShop(email, shop string) *browser {
	e.Helper()
	b := e.stranger()
	if code, body := b.post("/admin/signup", "email", email, "shop", shop, "website", "https://hoa.example", "terms", "1"); code != 200 || !strings.Contains(body, "Đã gửi thư") {
		e.Fatal(code, body)
	}
	_, link := e.mailed(strings.ToLower(email))
	token := link[strings.Index(link, "=")+1:]
	code, body := b.post("/admin/signup/confirm", "token", token, "new", newPw, "again", newPw)
	b.email, b.pw, b.totp = email, newPw, totpKey.FindString(body)
	if code != 200 || b.totp == "" {
		e.Fatal("mở cửa hàng xong phải thiết lập hai bước", code, body)
	}
	b.used = b.code(0)
	if code, body := b.post("/admin/2fa", "code", b.used); code != 200 {
		e.Fatal(code, body)
	}
	return b
}

// Người lạ tự đăng ký rồi cấu hình cổng mà không ai giúp, nhưng hạn mức thấp cho tới khi được duyệt. Đường đi tới khoản
// đầu tiên: TestStrangerFirstPayment.
func TestStrangerOpensShop(t *testing.T) {
	e := central(t, 5)
	if _, body := e.stranger().get("/admin/login"); !strings.Contains(body, "/admin/signup") || !strings.Contains(body, "/admin/forgot") {
		t.Error("trang đăng nhập phải chỉ đường")
	}
	b := e.openShop("Hoa@example.com", "Đồ Hoạ & Hoa Tươi")
	_, body := b.get("/admin/")
	code := regexp.MustCompile(`/admin/m/(do-hoa-hoa-tuoi-[a-z0-9]{6})/`).FindStringSubmatch(body)
	if code == nil || !strings.Contains(body, "Chưa duyệt") {
		t.Fatal(body)
	}
	p := "/admin/m/" + code[1]
	if _, body := b.get(p + "/payments"); !strings.Contains(body, "chưa được duyệt") {
		t.Error("phải nói rõ vì sao hạn mức thấp")
	} else if !strings.Contains(body, "Ba bước") || strings.Contains(body, "Xong</span>") {
		t.Error("phải chỉ các bước bắt đầu", body)
	}
	if status, body := b.post(p+"/channels/new?provider=mock", "code", "k", "name", "Kênh", "currency", "VND", "min", "1", "max", "99000000", "cfg_secret", "s"); status != 200 {
		t.Fatal(status, body)
	}
	if _, body := b.get(p + "/payments"); strings.Count(body, "Xong</span>") != 1 {
		t.Error("đã thêm kênh thì bước một xong", body)
	}
	id, err := e.svc.MerchantID(e.ctx, code[1])
	e.must(err)
	shop, err := e.svc.Shop(e.ctx, id)
	if err != nil || shop.ApprovedAt != nil || shop.Website != "https://hoa.example" || shop.TermsURL != terms || shop.TermsAcceptedAt == nil || shop.Plan.Code != payment.PlanTrial {
		t.Fatal(shop, err)
	}
	caller := payment.Caller{MerchantID: id, Scopes: payment.Scopes}
	n := 0
	pay := func(amount int64) error {
		n++
		_, _, err := e.svc.CreatePayment(e.ctx, caller, payment.PaymentRequest{RequestID: fmt.Sprint("r", n), Amount: amount, Currency: "VND", ReturnURL: "https://hoa.example/xong"})
		return err
	}
	if err := pay(2_000_000); err != nil {
		t.Fatal(err)
	}
	if _, body := b.get(p + "/payments"); strings.Contains(body, "Ba bước") {
		t.Error("có khoản đầu tiên rồi thì thôi chỉ bước")
	}
	if err := pay(2_000_001); !payment.IsCode(err, payment.CodePlan) || !strings.Contains(err.Error(), "2.000.000") {
		t.Error("vượt hạn mức mỗi khoản", err)
	}

	// Xin duyệt, người vận hành xem và duyệt.
	if status, body := b.post(p+"/plan/review", "note", "ngắn"); status != 400 || !strings.Contains(body, "từ 20 đến 1000") {
		t.Error(status, body)
	}
	op := e.login("")
	if status, body := b.post(p+"/plan/review", "note", "Bán hoa tươi <b>giao</b> trong ngày ở Huế"); status != 200 || !strings.Contains(body, "đang chờ người vận hành") || !strings.Contains(body, "2.000.000") {
		t.Error(status, body)
	}
	if subject, _ := e.mailed(op.email); subject != "Cửa hàng xin duyệt: Đồ Hoạ & Hoa Tươi" {
		t.Error(subject)
	}
	if _, body := op.get("/admin/"); !strings.Contains(body, "Xin duyệt") {
		t.Error("người vận hành phải thấy ai đang chờ")
	}
	if status, body := op.get("/admin/shops/" + code[1]); status != 200 || !strings.Contains(body, "&lt;b&gt;giao") || !strings.Contains(body, "hoa@example.com") || !strings.Contains(body, terms) {
		t.Error(status, body)
	}
	if status, _ := op.get(p + "/channels"); status != 404 {
		t.Error("người vận hành không được vào trong cửa hàng", status)
	}
	if status, _ := b.post("/admin/shops/" + code[1] + "/approve"); status != 404 {
		t.Error("không được tự duyệt cho mình", status)
	}
	if status, body := op.post("/admin/shops/" + code[1] + "/approve"); status != 200 || !strings.Contains(body, "Đã duyệt") || !strings.Contains(body, "Miễn phí") {
		t.Error(status, body)
	}
	if status, _ := op.post("/admin/shops/" + code[1] + "/approve"); status != 400 {
		t.Error("duyệt lần hai", status)
	}
	if status, body := b.post(p+"/plan/review", "note", "Bán hoa tươi giao trong ngày ở Huế"); status != 400 || !strings.Contains(body, "đã được duyệt") {
		t.Error(status, body)
	}
	if err := pay(10_000_000); err != nil {
		t.Error("duyệt rồi thì hạn mức theo gói miễn phí", err)
	}
	if subject, _ := e.mailed("hoa@example.com"); !strings.HasPrefix(subject, "Cửa hàng đã được duyệt") {
		t.Error(subject)
	}
	for _, path := range []string{"/admin/shops/khong-co", "/admin/shops/khong-co/approve"} {
		status, _ := op.get(path)
		if strings.HasSuffix(path, "approve") {
			status, _ = op.post(path)
		}
		if status != 404 {
			t.Error(path, status)
		}
	}
}

func TestSignupRefusals(t *testing.T) {
	e := central(t, 2)
	b := e.stranger()
	good := map[string]string{"email": "a@example.com", "shop": "Shop", "website": "https://a.example", "terms": "1"}
	for _, c := range []struct{ field, value, want string }{
		{"terms", "", "đồng ý với điều khoản"},
		{"shop", " ", "thiếu tên cửa hàng"},
		{"website", "http://a.example", "https://tenmien.vn"},
		{"website", "https://localhost", "https://tenmien.vn"},
		{"email", "khong-phai", "Email không hợp lệ"},
	} {
		var kv []string
		for k, v := range good {
			if k == c.field {
				v = c.value
			}
			kv = append(kv, k, v)
		}
		if code, body := b.post("/admin/signup", kv...); code != 400 || !strings.Contains(body, c.want) {
			t.Error(c.field, code, body)
		}
	}

	b = e.openShop("a.b+x@gmail.com", "Shop")
	// Cùng hộp thư viết kiểu khác thì không mở thêm được, và người hỏi không biết được điều đó.
	code, body := e.stranger().post("/admin/signup", "email", "ab@gmail.com", "shop", "Hai", "website", "https://b.example", "terms", "1")
	if code != 200 || !strings.Contains(body, "Đã gửi thư") {
		t.Error(code, body)
	}
	if subject, _ := e.mailed("ab@gmail.com"); subject != "Email này đã có tài khoản" {
		t.Error(subject)
	}
	// Link xác minh gửi trước khi hộp thư mở cửa hàng cũng hết tác dụng.
	e.sql(`INSERT INTO signups (mailbox, email, shop, website, terms_url, token_hash) SELECT mailbox, 'ab@gmail.com', 'Hai', 'https://b.example', 'x', sha256('tk') FROM signups WHERE used_at IS NOT NULL`)
	if code, body := e.stranger().post("/admin/signup/confirm", "token", "tk", "new", newPw, "again", newPw); code != 400 || !strings.Contains(body, "đã có tài khoản") {
		t.Error(code, body)
	}

	// Trang hoàn tất.
	c := e.stranger()
	c.post("/admin/signup", "email", "c@example.com", "shop", "C", "website", "https://c.example", "terms", "1")
	_, link := e.mailed("c@example.com")
	token := link[strings.Index(link, "=")+1:]
	if code, body := c.get(link); code != 200 || !strings.Contains(body, "https://c.example") {
		t.Error(code, body)
	}
	if code, body := c.post("/admin/signup/confirm", "token", token, "new", newPw, "again", "khac"); code != 400 || !strings.Contains(body, "không khớp") {
		t.Error(code, body)
	}
	if code, body := c.post("/admin/signup/confirm", "token", token, "new", "ngan", "again", "ngan"); code != 400 || !strings.Contains(body, "12 đến 72") {
		t.Error(code, body)
	}
	if code, body := c.get("/admin/signup/confirm?token=sai"); code != 400 || !strings.Contains(body, "Link không đúng") {
		t.Error(code, body)
	}
	e.openShop("d@example.com", "D")
	if code, body := c.post("/admin/signup/confirm", "token", token, "new", newPw, "again", newPw); code != 400 || !strings.Contains(body, "đã nhận đủ") {
		t.Error("mỗi ngày chỉ nhận 2 cửa hàng", code, body)
	}

	// Mở thêm cửa hàng khi đã có tài khoản.
	e.sql(`UPDATE merchants SET terms_accepted_at=now() - interval '2 days' WHERE terms_accepted_at IS NOT NULL`)
	add := func(terms string) (int, string) {
		return b.post("/admin/shops", "name", "Thứ hai", "website", "https://hai.example", "terms", terms)
	}
	if code, body := add(""); code != 400 || !strings.Contains(body, "đồng ý") || !strings.Contains(body, `value="Thứ hai"`) {
		t.Error(code, body)
	}
	if code, body := add("1"); code != 400 || !strings.Contains(body, "chờ duyệt xong") {
		t.Error(code, body)
	}
	e.sql(`UPDATE merchants SET approved_at=now()`)
	if code, body := add("1"); code != 200 || !strings.Contains(body, "Đã mở cửa hàng") {
		t.Error(code, body)
	}
}

func TestSignupFlood(t *testing.T) {
	e := central(t, 1)
	b := e.stranger()
	post := func(email string) (int, string) {
		return b.post("/admin/signup", "email", email, "shop", "S", "website", "https://s.example", "terms", "1")
	}
	for range 5 {
		if code, _ := post("nan@example.com"); code != 200 {
			t.Fatal(code)
		}
	}
	if n := e.count(`SELECT count(*) FROM mails`); n != 3 {
		t.Error("một hộp thư nhận tối đa 3 thư mỗi ngày", n)
	}
	for i := range 5 {
		post(fmt.Sprintf("x%d@example.com", i))
	}
	if code, body := post("y@example.com"); code != 400 || !strings.Contains(body, "quá nhiều lần") {
		t.Error("một mạng gửi quá nhiều", code, body)
	}
	e.sql(`DELETE FROM login_failures`)
	for i := range 2 {
		post(fmt.Sprintf("z%d@example.com", i))
	}
	if code, body := post("t@example.com"); code != 400 || !strings.Contains(body, "đã nhận đủ") {
		t.Error("cả hệ thống có giới hạn số thư", code, body)
	}
}

func TestSignupOff(t *testing.T) {
	b := setup(t).stranger()
	if code, _ := b.get("/admin/signup"); code != 404 {
		t.Error(code)
	}
	if _, body := b.get("/admin/login"); strings.Contains(body, "/admin/signup") || strings.Contains(body, "/admin/forgot") {
		t.Error("tắt thì trang đăng nhập không được mời", body)
	}
}

func TestForgotPassword(t *testing.T) {
	e := central(t, 1)
	b := e.login(account.Viewer)
	ask := func(email string) {
		t.Helper()
		if code, body := e.stranger().post("/admin/forgot", "email", email); code != 200 || !strings.Contains(body, "Nếu <strong>") {
			t.Error(code, body)
		}
	}
	e.sql(`DELETE FROM mails`)
	ask("khong-co@example.com")
	if n := e.count(`SELECT count(*) FROM mails`); n != 0 {
		t.Error("không có tài khoản thì không gửi gì", n)
	}
	ask(" " + strings.ToUpper(b.email))
	ask(b.email)
	if n := e.count(`SELECT count(*) FROM mails`); n != 1 {
		t.Error("gửi lại trong 10 phút thì bỏ qua", n)
	}
	_, link := e.mailed(b.email)
	token := link[strings.Index(link, "=")+1:]
	n := e.stranger()
	if code, body := n.post("/admin/set-password", "token", token, "new", newPw, "again", newPw); code != 200 || !strings.Contains(body, "Đã đổi mật khẩu") {
		t.Error(code, body)
	}
	if code, body := n.post("/admin/login", "email", b.email, "password", newPw); code != 200 || !strings.Contains(body, "Nhập mã hai bước") {
		t.Error("vẫn phải qua bước hai", code, body)
	}
	for range 7 {
		n.post("/admin/forgot", "email", "x")
	}
	if code, body := n.post("/admin/forgot", "email", b.email); code != 400 || !strings.Contains(body, "quá nhiều lần") {
		t.Error(code, body)
	}
	e.acc.UseLinks("")
	if code, body := n.post("/admin/forgot", "email", "a@example.com"); code != 400 || !strings.Contains(body, "chưa gửi được email") {
		t.Error(code, body)
	}
}
