package admin

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	appconfig "github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/vnpay"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

const hookSecret = "bi-mat-cua-kenh"

type env struct {
	*testing.T
	ctx  context.Context
	db   *pgxpool.Pool
	svc  *payment.Service
	acc  *account.Service
	rec  *recon.Service
	hook *notify.Service
	kr   *secret.Keyring
	mock *mock.Provider
	url  string
	ids  map[string]int64
	keys map[string]payment.Caller
	// faults bật thì mỗi yêu cầu đi qua testdb.Faulty.
	faults atomic.Bool
}

// serve mở trang quản trị với sys.
func (e *env) serve(sys System) {
	h := Handler(e.db, e.svc, e.acc, e.rec, e.hook, sys, false, slog.New(slog.DiscardHandler))
	faulty := testdb.Faulty(e, e.db, h)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.faults.Load() {
			faulty.ServeHTTP(w, r)
		} else {
			h.ServeHTTP(w, r)
		}
	}))
	e.Cleanup(srv.Close)
	e.url = srv.URL
}

type browser struct {
	*env
	c               *http.Client
	pw, email, totp string
	recovery        []string
	used            string // mã đã dùng lúc thiết lập
}

func setup(t *testing.T) *env {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	e := &env{T: t, ctx: store.System(context.Background()), db: testdb.New(t), ids: map[string]int64{}, keys: map[string]payment.Caller{}}
	k, err := secret.ParseKeyring("k1:" + base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.mock = mock.New("http://x")
	e.svc = payment.New(e.db, gateway.NewRegistry(e.mock, vnpay.New(false)), secret.LocalBox(k), "http://x", log)
	e.acc = account.New(e.db, k)
	e.kr = k
	e.hook = notify.New(e.db, secret.LocalBox(k), true, log)
	ctx, cancel := context.WithCancel(e.ctx)
	e.rec = recon.New(ctx, e.db, e.svc, log)
	t.Cleanup(func() { cancel(); e.rec.Wait() })
	e.serve(System{Version: "v-test", Check: ops.Checker{DB: e.db, Svc: e.svc, Cfg: appconfig.Config{Box: secret.LocalBox(k), PublicURL: "http://127.0.0.1:1"}}.Run})
	for _, code := range []string{"a", "b"} {
		id, err := e.svc.CreateMerchant(e.ctx, audit.CLI, code, "Shop "+code, "")
		e.must(err)
		_, err = e.svc.CreateChannel(e.ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "mock", Currency: "VND",
			MinAmount: 1, MaxAmount: 1e9, Config: map[string]string{"secret": hookSecret}})
		e.must(err)
		key, err := e.svc.CreateAPIKey(e.ctx, audit.CLI, id, payment.NewAPIKey{Name: "test", Bearer: true, Scopes: payment.Scopes, DailyLimits: map[string]int64{"VND": 1e12, "USD": 1e9}, RefundLimits: map[string]int64{"VND": 1e12, "USD": 1e9}})
		e.must(err)
		c, err := e.svc.Authenticate(e.ctx, payment.Credentials{Bearer: key})
		e.must(err)
		e.ids[code], e.keys[code] = id, c
	}
	return e
}

func (e *env) must(err error) {
	e.Helper()
	if err != nil {
		e.Fatal(err)
	}
}

// login tạo tài khoản với vai trò ở merchant a (rỗng: quản trị nền tảng) rồi đăng nhập.
func (e *env) login(role account.Role) *browser {
	e.Helper()
	email := string(role) + "x@example.com"
	pw, err := e.acc.CreateUser(e.ctx, audit.CLI, email, role == "")
	e.must(err)
	if role == "" { // chủ của cả hai merchant
		e.must(e.acc.SetMember(e.ctx, audit.CLI, e.ids["a"], email, account.Admin))
		e.must(e.acc.SetMember(e.ctx, audit.CLI, e.ids["b"], email, account.Admin))
	} else {
		e.must(e.acc.SetMember(e.ctx, audit.CLI, e.ids["a"], email, role))
	}
	return e.browser(email, pw)
}

// browser đăng nhập lần đầu và thiết lập hai bước.
func (e *env) browser(email, pw string) *browser {
	e.Helper()
	jar, _ := cookiejar.New(nil)
	b := &browser{env: e, c: &http.Client{Jar: jar}}
	code, body := b.post("/admin/login", "email", email, "password", pw)
	b.pw, b.email, b.totp = pw, email, totpKey.FindString(body)
	b.used = b.code(0)
	if code != 200 || b.totp == "" {
		e.Fatal("lần đầu đăng nhập phải thiết lập hai bước", code, body)
	}
	if code, body = b.post("/admin/2fa", "code", b.used); code != 200 || !strings.Contains(body, "Mã dự phòng") {
		e.Fatal(code, body)
	}
	b.recovery = recoveryCode.FindAllString(body, -1)
	return b
}

var (
	totpKey      = regexp.MustCompile(`\b[A-Z2-7]{32}\b`)
	recoveryCode = regexp.MustCompile(`(?m)\b[A-Z2-7]{4}(-[A-Z2-7]{4}){3}\b`)
)

func (b *browser) code(shift int64) string {
	return account.TOTP(b.totp, account.Step(time.Now())+shift)
}

func (b *browser) read(res *http.Response, err error) (int, string) {
	b.Helper()
	b.must(err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func (b *browser) get(path string) (int, string) { b.Helper(); return b.read(b.c.Get(b.url + path)) }

func (b *browser) post(path string, kv ...string) (int, string) {
	b.Helper()
	f := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		f.Set(kv[i], kv[i+1])
	}
	return b.read(b.c.PostForm(b.url+path, f))
}

// buy tạo một thanh toán trả thẳng qua kênh main và trả mã giao dịch ở cổng.
func (e *env) buy(merchant, reqID string, amount int64) (ref string) {
	e.Helper()
	p, _, err := e.svc.CreatePayment(e.ctx, e.keys[merchant], payment.PaymentRequest{RequestID: reqID, AccountRef: "=cmd()", Channel: "main", Flow: payment.FlowDirect, Amount: amount, Currency: "VND"})
	e.must(err)
	e.must(e.db.QueryRow(e.ctx, `SELECT ref FROM transactions WHERE payment_id=(SELECT id FROM payments WHERE uid=$1)`, p.UID).Scan(&ref))
	return ref
}

func (e *env) pay(merchant, ref string, amount int64, cur string) {
	e.Helper()
	ch, err := e.svc.GetChannel(e.ctx, e.ids[merchant], "main")
	e.must(err)
	uid := e.svc.WebhookURL(ch)[len("http://x/webhooks/"):]
	b, h := mock.Sign(hookSecret, ref, gateway.StatusPaid, amount, cur)
	e.svc.HandleWebhook(context.Background(), uid, gateway.WebhookRequest{Header: h, Body: b})
}

// check so trạng thái giao dịch và tổng tiền merchant đã thu.
func (e *env) check(merchant, ref, status string, collected int64) {
	e.Helper()
	t, err := e.svc.GetTransaction(e.ctx, e.ids[merchant], ref)
	e.must(err)
	var got int64
	e.must(e.db.QueryRow(e.ctx, `SELECT coalesce(sum(paid_amount),0)::bigint FROM transactions WHERE merchant_id=$1 AND status='paid'`, e.ids[merchant]).Scan(&got))
	if t.Status != status || got != collected {
		e.Errorf("trạng thái %s đã thu %d, muốn %s %d", t.Status, got, status, collected)
	}
}

func TestRolesAndIsolation(t *testing.T) {
	e := setup(t)
	ra, rb := e.buy("a", "r1", 1000), e.buy("b", "r1", 1000)
	users := []*browser{e.login(account.Viewer), e.login(account.Operator), e.login(account.Admin)}
	for _, c := range []struct {
		method, path string
		want         [3]int // viewer, operator, admin
	}{
		{"GET", "/admin/m/a", [3]int{200, 200, 200}},
		{"GET", "/admin/m/a/t/" + ra, [3]int{200, 200, 200}},
		{"GET", "/admin/m/a/transactions.csv", [3]int{200, 200, 200}},
		{"POST", "/admin/m/a/t/" + ra + "/sync", [3]int{403, 200, 200}},
		{"POST", "/admin/m/a/t/" + ra + "/review", [3]int{403, 403, 404}}, // thiếu action
		{"GET", "/admin/m/a/channels", [3]int{403, 403, 200}},
		{"GET", "/admin/m/a/channels/main/edit", [3]int{403, 403, 200}},
		{"GET", "/admin/m/a/keys", [3]int{403, 403, 200}},
		{"GET", "/admin/m/a/webhook", [3]int{403, 200, 200}},
		{"POST", "/admin/m/a/webhook/url", [3]int{403, 403, 200}},
		{"POST", "/admin/m/a/webhook/ping", [3]int{403, 400, 400}}, // chưa đặt URL
		{"POST", "/admin/m/a/webhook/secret", [3]int{403, 403, 200}},
		{"POST", "/admin/m/b/webhook/url", [3]int{404, 404, 404}},
		{"GET", "/admin/m/a/payments", [3]int{200, 200, 200}},
		{"POST", "/admin/m/a/payments/x/ack", [3]int{403, 404, 404}},
		{"GET", "/admin/m/b/payments", [3]int{404, 404, 404}},
		{"GET", "/admin/m/a/integration", [3]int{403, 403, 200}},
		{"POST", "/admin/m/a/integration/origins", [3]int{403, 403, 200}},
		{"POST", "/admin/m/a/integration/khong-co", [3]int{403, 403, 404}},
		{"POST", "/admin/m/a/integration/embed", [3]int{403, 403, 200}},
		{"GET", "/admin/m/a/links", [3]int{200, 200, 200}},
		{"POST", "/admin/m/a/links", [3]int{403, 400, 400}}, // thiếu nội dung
		{"GET", "/admin/m/b/links", [3]int{404, 404, 404}},
		{"GET", "/admin/m/a/members", [3]int{403, 403, 200}},
		{"GET", "/admin/m/a/audit", [3]int{403, 403, 200}},
		// Merchant khác, và trang nền tảng: coi như không tồn tại.
		{"GET", "/admin/m/b", [3]int{404, 404, 404}},
		{"GET", "/admin/m/b/t/" + rb, [3]int{404, 404, 404}},
		{"GET", "/admin/m/a/t/" + rb, [3]int{404, 404, 404}},
		{"POST", "/admin/m/a/t/" + rb + "/sync", [3]int{403, 404, 404}},
		{"POST", "/admin/m/b/keys", [3]int{404, 404, 404}},
		{"GET", "/admin/users", [3]int{404, 404, 404}},
		{"GET", "/admin/system", [3]int{404, 404, 404}},
		{"POST", "/admin/system/restored", [3]int{404, 404, 404}},
		{"POST", "/admin/merchants", [3]int{404, 404, 404}},
		{"POST", "/admin/m/a/enabled", [3]int{404, 404, 404}},
	} {
		for i, u := range users {
			var code int
			if c.method == "GET" {
				code, _ = u.get(c.path)
			} else {
				code, _ = u.post(c.path)
			}
			if code != c.want[i] {
				t.Errorf("%s %s vai trò %d: %d, muốn %d", c.method, c.path, i, code, c.want[i])
			}
		}
	}
	// Admin của a không thu hồi được API key của b.
	users[2].post("/admin/m/a/keys/" + itoa(e.keys["b"].APIKeyID) + "/revoke")
	if ks, _ := e.svc.ListAPIKeys(e.ctx, e.ids["b"]); ks[0].RevokedAt != nil {
		t.Error("thu hồi được key của merchant khác")
	}
	if code, body := e.login("").get("/admin/m/b"); code != 200 || !strings.Contains(body, rb) {
		t.Error("quản trị nền tảng phải xem được mọi merchant", code)
	}
	// Chưa đăng nhập thì về trang đăng nhập.
	anon := &browser{env: e, c: &http.Client{}}
	if _, body := anon.get("/admin/m/a"); !strings.Contains(body, "Đăng nhập quản trị") {
		t.Error("khách xem được trang merchant")
	}
}

func itoa(n int64) string { return strings.TrimSuffix(payment.FormatMoney(n, ""), " ") }

func TestChannelSecrets(t *testing.T) {
	e := setup(t)
	b := e.login(account.Admin)
	p := "/admin/m/a/channels/main/edit"
	code, body := b.post(p, "name", "Tên mới", "min", "5", "max", "900", "enabled", "1", "cfg_secret", "")
	if code != 200 || !strings.Contains(body, "Đã lưu.") || strings.Contains(body, hookSecret) || !strings.Contains(body, "Đã thiết lập") {
		t.Fatal(code, body)
	}
	ref := e.buy("a", "r1", 500)
	e.pay("a", ref, 500, "VND") // để trống: bí mật cũ còn nguyên
	e.check("a", ref, "paid", 500)

	b.post(p, "name", "Tên mới", "min", "5", "max", "900", "enabled", "1", "cfg_secret", "khoa-moi-toanh")
	ref2 := e.buy("a", "r2", 500)
	e.pay("a", ref2, 500, "VND")
	e.check("a", ref2, "pending", 500) // chữ ký bằng khoá cũ bị từ chối

	_, log := b.get("/admin/m/a/audit")
	if !strings.Contains(log, "secret: đã thay bí mật") || !strings.Contains(log, "tối đa: 1000000000 → 900") {
		t.Error(log)
	}
	_, form := b.post(p, "name", "x", "min", "abc", "max", "1", "cfg_secret", "gia-tri-vua-go")
	if strings.Contains(log+form, "khoa-moi-toanh") || strings.Contains(form, "gia-tri-vua-go") || !strings.Contains(form, "số nguyên") {
		t.Error("lộ bí mật hoặc thiếu báo lỗi", form)
	}
	if code, body := b.post("/admin/m/a/channels/new", "provider", "mock", "code", "moi", "currency", "VND", "name", "N", "min", "1", "max", "2"); code != 400 || !strings.Contains(body, "Khoá ký webhook") {
		t.Error("thiếu bí mật bắt buộc mà vẫn tạo", code)
	}
	if code, body := b.post("/admin/m/a/channels/new", "provider", "mock", "code", "moi", "currency", "USD", "name", "N", "min", "1", "max", "2", "cfg_secret", "s"); code != 200 || !strings.Contains(body, "/webhooks/") {
		t.Error(code, body)
	}
}

func TestReview(t *testing.T) {
	e := setup(t)
	b := e.login(account.Admin)
	path := func(ref string) string { return "/admin/m/a/t/" + ref + "/review" }

	r1 := e.buy("a", "r1", 1000)
	e.pay("a", r1, 700, "VND")
	if code, _ := b.post(path(r1), "action", "approve", "note", " "); code != 400 {
		t.Error("duyệt không cần lý do", code)
	}
	e.check("a", r1, "review", 0)
	if code, body := b.post(path(r1), "action", "approve", "note", "khách chuyển thiếu"); code != 200 || !strings.Contains(body, "Đã duyệt") {
		t.Error(code, body)
	}
	e.check("a", r1, "paid", 700) // cộng số thực nhận
	if _, body := b.get("/admin/m/a/t/" + r1); !strings.Contains(body, "khác số yêu cầu") {
		t.Error("trang chi tiết phải nêu số thực nhận")
	}
	b.post(path(r1), "action", "approve", "note", "bấm lại")
	e.check("a", r1, "paid", 700)

	r2 := e.buy("a", "r2", 1000)
	e.pay("a", r2, 700, "VND")
	b.post(path(r2), "action", "reject", "note", "đã trả lại khách")
	e.pay("a", r2, 1000, "VND") // đã có người từ chối: webhook không mở lại
	e.check("a", r2, "failed", 700)

	r3 := e.buy("a", "r3", 1000)
	e.pay("a", r3, 1000, "USD")
	if code, _ := b.post(path(r3), "action", "approve", "note", "x"); code != 400 {
		t.Error("duyệt được giao dịch sai tiền tệ", code)
	}
	e.check("a", r3, "review", 700)
}

func TestSyncAndCSV(t *testing.T) {
	e := setup(t)
	b := e.login(account.Operator)
	ref := e.buy("a", "r1", 1000)
	e.mock.SetStatus(ref, gateway.StatusPaid, 1000)
	if _, body := b.post("/admin/m/a/t/" + ref + "/sync"); !strings.Contains(body, "Đã hỏi lại cổng") {
		t.Error(body)
	}
	e.check("a", ref, "paid", 1000)
	_, csv := b.get("/admin/m/a/transactions.csv?status=paid")
	if !strings.Contains(csv, ref) || !strings.Contains(csv, ",'=cmd(),") {
		t.Error(csv)
	}
	if _, body := b.get("/admin/m/a?q=" + ref); !strings.Contains(body, "/t/"+ref) {
		t.Error("tìm theo mã không ra")
	}
	if _, body := b.get("/admin/m/a?from=2000-01-01&to=2000-01-02"); strings.Contains(body, "/t/"+ref) {
		t.Error("lọc ngày không có tác dụng")
	}
}

func TestSessionsAndCSRF(t *testing.T) {
	e := setup(t)
	root, b := e.login(""), e.login(account.Admin)
	req, _ := http.NewRequest("POST", e.url+"/admin/m/a/keys", strings.NewReader("name=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := b.read(b.c.Do(req)); code != 403 {
		t.Error("nhận POST từ trang khác", code)
	}
	us, err := e.acc.ListUsers(e.ctx)
	e.must(err)
	for _, u := range us {
		root.post("/admin/users/" + itoa(u.ID) + "/disable")
	}
	if _, body := b.get("/admin/"); !strings.Contains(body, "Đăng nhập quản trị") {
		t.Error("tài khoản bị khoá vẫn còn phiên")
	}
	if code, _ := root.get("/admin/users"); code != 200 {
		t.Error("tự khoá được chính mình", code)
	}
	anon := &browser{env: e, c: &http.Client{}}
	for i := range 11 {
		want := 401
		if i == 10 {
			want = 429
		}
		if code, _ := anon.post("/admin/login", "email", "x@example.com", "password", "sai"); code != want {
			t.Fatal(i, code)
		}
	}
}

func TestMoney(t *testing.T) {
	for want, got := range map[string]string{"100.000 VND": payment.FormatMoney(100000, "VND"), "5 VND": payment.FormatMoney(5, "VND"), "0,05 USD": payment.FormatMoney(5, "USD"),
		"1.234,56 USD": payment.FormatMoney(123456, "USD"), "-1.000 VND": payment.FormatMoney(-1000, "VND")} {
		if got != want {
			t.Errorf("%s, muốn %s", got, want)
		}
	}
}
