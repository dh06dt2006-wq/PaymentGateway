package admin

import (
	"bytes"
	"cmp"
	"errors"
	"html"
	"html/template"
	"log/slog"
	"mime/multipart"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
	"github.com/dh06dt2006-wq/paymentgateway/internal/webauthn/softkey"
)

// Mỗi trang và mỗi nút được thử với từng truy vấn lần lượt bị hỏng: người dùng phải thấy "lỗi hệ thống, hãy thử lại",
// không phải lời báo họ nhập sai, và thử lại thì phải xong.
func TestPageFaults(t *testing.T) {
	e := central(t, 100)
	e.acc.UsePasskeys("https://admin.example")
	ids := e.seedB()
	b := e.login("")
	other := e.login(account.Viewer)
	half, _ := other.again() // mới qua mật khẩu
	_, err := e.acc.CreateUser(e.ctx, audit.CLI, "moi@example.com", false)
	e.must(err)
	fresh := &browser{env: e, c: e.stranger().c, email: "moi@example.com"}
	pw, err := e.acc.ResetPassword(e.ctx, audit.CLI, int64(e.count(`SELECT id::int FROM admin_users WHERE email='moi@example.com'`)))
	e.must(err)
	fresh.pw = pw

	try := faulted

	// Ngoài cửa hàng.
	for _, path := range []string{"/admin/", "/admin/plans", "/admin/users", "/admin/system", "/admin/audit", "/admin/shops/b", "/admin/password", "/admin/2fa", "/admin/connect?" + connectQuery().Encode()} {
		try(b, 200, "GET", path)
	}
	try(half, 200, "GET", "/admin/2fa")
	try(fresh, 200, "POST", "/admin/login", "email", fresh.email, "password", fresh.pw)
	try(fresh, 200, "GET", "/admin/2fa")
	try(half, 401, "POST", "/admin/2fa", "code", "000000")
	try(b, 200, "POST", "/admin/plans", "code", "pro", "name", "Pro", "price", "200.000", "currency", "VND", "active", "1")
	try(b, 200, "POST", "/admin/shops/b/plan", "plan", "pro", "until", "2099-01-01")
	try(b, 200, "POST", "/admin/m/b/enabled", "on", "1")
	try(b, 200, "POST", "/admin/system/notice", "notice", "Bảo trì")
	try(b, 200, "POST", "/admin/system/restored")
	try(b, 200, "POST", "/admin/users/"+ids["members"]+"/disable")
	try(b, 200, "POST", "/admin/users/"+ids["members"]+"/reset-2fa")
	try(b, 200, "POST", "/admin/users/"+ids["members"]+"/reset")
	try(b, 400, "POST", "/admin/passkeys", append(passkeyFields(softkey.New().Create(e.acc.Site(), nil)), "name", "x")...)

	// Trong cửa hàng. Chạy theo thứ tự khai báo của các trang, nên mở rồi mới sửa, đóng rồi mới huỷ đóng.
	review := e.buy("b", "r2", 1000)
	e.pay("b", review, 700, "VND")
	e.must(e.svc.SetCreditRule(e.ctx, audit.CLI, e.ids["b"], "VND", "xu", payment.CreditConfig{PerAmount: 1, Credits: 1}))
	ids["keys"] = itoa(e.keys["b"].APIKeyID)
	form := []string{"action", "approve", "note", "x", "reason", "x", "amount", "1000", "role", "admin", "email", "moi@example.com", "enabled", "1", "name", "x", "code", "moi", "provider", "mock", "title", "x",
		"min", "1", "max", "10", "cfg_secret", "x", "every", "month", "card", ids["cards"], "request_id", "z", "channel", "main", "from", today(), "to", today(), "currency", "VND", "days", "365",
		"url", "http://x.example/h", "account", "b", "confirm", "b", "on", "1"}
	special := map[string][]string{
		"/admin/m/{m}/refunds/{ref}/close": {"action", "succeeded", "note", "x"},
		"/admin/m/{m}/privacy/erase":       {"account", "u", "confirm", "u"},
	}
	wants := map[string]int{ // những nút không thể xong với dữ liệu ở đây
		"/admin/m/{m}/payments/{id}/{action}": 400, "/admin/m/{m}/plan/review": 400, "/admin/m/{m}/plan/buy": 400, "/admin/m/{m}/recon/file": 400, "/admin/m/{m}/recon/{id}/start": 400,
	}
	for _, route := range (&ui{}).merchantRoutes() {
		method, pattern, _ := strings.Cut(route.pattern, " ")
		if method == "POST" && strings.HasSuffix(pattern, "/review") {
			ids["t"], review = review, ids["t"]
		}
		path, f := e.fill(pattern, "b", ids), form
		if method == "GET" && strings.HasSuffix(pattern, "/new") {
			path += "?provider=mock"
		}
		if x := special[pattern]; x != nil {
			f = x
		}
		try(b, cmp.Or(wants[pattern], 200), method, path, f...)
		if method == "POST" && strings.HasSuffix(pattern, "/review") {
			ids["t"], review = review, ids["t"]
		}
	}
}

// faulted gửi một yêu cầu mà mỗi truy vấn của nó lần lượt bị hỏng, rồi so mã trả về của lần trọn vẹn.
func faulted(b *browser, want int, method, path string, kv ...string) string {
	b.Helper()
	b.faults.Store(true)
	defer b.faults.Store(false)
	code, body := 0, ""
	if method == "GET" {
		code, body = b.get(path)
	} else {
		code, body = b.post(path, kv...)
	}
	if code != want {
		b.Errorf("%s %s: %d %s", method, path, code, alert(body))
	}
	return body
}

func alert(body string) string {
	_, a, _ := strings.Cut(body, `role="alert"`)
	return a[:min(len(a), 200)]
}

// Người lạ mở cửa hàng, quên mật khẩu, tải file đối soát và rời đi, trong lúc database chập chờn.
func TestAccountFaults(t *testing.T) {
	e := central(t, 100)
	root := e.login("")
	shop := e.openShop("chu@hoa.example", "Shop Hoa")
	var code string
	e.must(e.db.QueryRow(e.ctx, `SELECT code FROM merchants ORDER BY id DESC LIMIT 1`).Scan(&code))
	faulted(shop, 200, "POST", "/admin/m/"+code+"/plan/review", "note", "Bán hoa tươi giao trong ngày ở Hà Nội")
	faulted(root, 200, "GET", "/admin/shops/"+code)
	faulted(root, 200, "POST", "/admin/shops/"+code+"/approve")
	if n := e.count(`SELECT count(*) FROM merchants WHERE code=$1 AND approved_at IS NOT NULL`, code); n != 1 {
		t.Error("chưa duyệt")
	}
	faulted(shop, 400, "POST", "/admin/shops", "name", "Shop hai", "website", "https://hai.example") // chưa đồng ý điều khoản
	shop.post("/admin/shops", "name", "Shop hai", "website", "https://hai.example", "terms", "1")
	e.faults.Store(true)
	shop.post("/admin/shops", "name", "Shop ba", "website", "https://ba.example", "terms", "1")
	root.post("/admin/merchants", "code", "moi", "name", "Mới")
	root.post("/admin/users", "email", "thu@example.com")
	e.faults.Store(false)
	if n := e.count(`SELECT count(*) FROM merchants WHERE name IN ('Shop hai','Mới')`) + e.count(`SELECT count(*) FROM admin_users WHERE email='thu@example.com'`); n != 3 {
		t.Error("tạo thiếu hoặc thừa", n)
	}

	e.must(e.acc.GrantSupport(e.ctx, audit.CLI, int64(e.count(`SELECT id::int FROM merchants WHERE code=$1`, code)), account.Viewer, 1))
	faulted(root, 200, "GET", "/admin/m/"+code+"/payments")

	n := e.stranger()
	faulted(n, 200, "POST", "/admin/signup", "email", "la@example.com", "shop", "Lạ", "website", "https://la.example", "terms", "1")
	_, link := e.mailed("la@example.com")
	faulted(n, 200, "GET", link)
	faulted(n, 400, "POST", "/admin/signup/confirm", "token", link[strings.Index(link, "=")+1:], "new", newPw, "again", newPw) // link đã dùng ở lần hỏng cuối
	if code, _ := n.post("/admin/login", "email", "la@example.com", "password", newPw); code != 200 {
		t.Error("mở cửa hàng xong mà không đăng nhập được", code)
	}

	faulted(n, 200, "POST", "/admin/forgot", "email", "la@example.com")
	_, link = e.mailed("la@example.com")
	faulted(n, 200, "GET", link)
	token := link[strings.Index(link, "=")+1:]
	if code, body := n.post("/admin/set-password", "token", token, "new", "a", "again", "b"); code != 400 || !strings.Contains(body, "không khớp") {
		t.Error(code, body)
	}

	// Nối một website: mỗi lần làm lại là một mã mới, mã của lần hỏng không ai nhận được nên tự hết hạn.
	b := e.login(account.Admin)
	e.faults.Store(true)
	res, body := b.consent(connectQuery(), "merchant", "a", "mine", "1")
	e.faults.Store(false)
	if res.StatusCode != 303 || !strings.Contains(res.Header.Get("Location"), "code=") {
		t.Error(res.StatusCode, alert(body))
	}

	// Đối soát bằng file.
	ref := e.buy("a", "r1", 10_000)
	e.faults.Store(true)
	path, body := b.upload("a", "Mã;Số tiền\n"+ref+";10000\n")
	e.faults.Store(false)
	if !strings.Contains(body, "Chọn cột") {
		t.Fatal(path, body)
	}
	faulted(b, 200, "GET", path)
	faulted(b, 200, "POST", path+"/start", "ref", "0", "amount", "1")
	if run, _ := e.finish("a"); run.Status != "done" {
		t.Error(run.Status)
	}

	// Passkey, đổi mật khẩu, đăng xuất.
	e.acc.UsePasskeys("https://admin.example")
	key := softkey.New()
	_, body = b.get("/admin/password")
	if code, body := b.post("/admin/passkeys", append(passkeyFields(key.Create(e.acc.Site(), b.challenge(body))), "name", "x")...); code != 200 {
		t.Fatal(code, body)
	}
	again, _ := b.again()
	faulted(again, 200, "GET", "/admin/2fa")
	e.faults.Store(true)
	b.post("/admin/passkeys/" + itoa(int64(e.count(`SELECT max(id)::int FROM passkeys`))) + "/remove")
	e.faults.Store(false)
	if n := e.count(`SELECT count(*) FROM passkeys`); n != 0 {
		t.Error("chưa gỡ passkey", n)
	}
	faulted(root, 200, "POST", "/admin/logout")
	if _, body := root.get("/admin/"); !strings.Contains(body, `name="password"`) {
		t.Error("đăng xuất rồi vẫn vào được")
	}
	if code, body := b.post("/admin/password", "old", b.pw, "new", newPw, "again", "khac"); code != 400 || !strings.Contains(body, "không khớp") {
		t.Error(code, body)
	}
	faulted(b, 200, "POST", "/admin/password", "old", b.pw, "new", newPw, "again", newPw)
	if code, _ := e.stranger().post("/admin/login", "email", b.email, "password", newPw); code != 200 {
		t.Error("mật khẩu mới chưa dùng được", code)
	}
}

func TestFirstSetupFaults(t *testing.T) {
	e := setup(t)
	empty := testdb.New(t)
	e.acc, e.db = account.New(empty, e.kr), empty
	e.serve(System{})
	token, err := e.acc.NewSetupToken(e.ctx)
	e.must(err)
	b := e.stranger()
	faulted(b, 200, "GET", "/admin/setup?token="+token)
	faulted(b, 404, "POST", "/admin/setup", "token", token, "email", "chu@example.com", "password", newPw, "again", newPw, "name", "Shop Hoa", "code", "hoa", "key_tail", zeroKeyTail) // đã xong từ lần hỏng ở bước đăng nhập
	if code, _ := b.post("/admin/login", "email", "chu@example.com", "password", newPw); code != 200 || e.count(`SELECT count(*) FROM merchants`) != 1 {
		t.Error("thiết lập xong mà không đăng nhập được", code)
	}
}

// Danh sách dài phải chia trang, không mất và không lặp dòng.
func TestLongLists(t *testing.T) {
	e := setup(t)
	b := e.login(account.Admin)
	e.sql(`INSERT INTO payments (merchant_id, uid, request_id, request_hash, amount, currency, status, expires_at, created_at) SELECT 1, 'pay_'||i, 'r'||i, '', 5, 'VND', 'expired', now(), now()-interval '1 minute'*i FROM generate_series(1,1050) i`)
	e.sql(`INSERT INTO transactions (merchant_id, channel_id, payment_id, ref, request_id, account_ref, amount, currency, status, expires_at) SELECT 1, (SELECT id FROM channels WHERE merchant_id=1), id, lpad(id::text, 15, '0'), request_id, '', 5, 'VND', 'expired', now() FROM payments`)
	e.sql(`INSERT INTO outbox (merchant_id, event_id, type, payload, delivered_at) SELECT 1, 'ev'||i, 'ping', '{}', now() FROM generate_series(1,60) i`)
	e.sql(`INSERT INTO recon_runs (merchant_id, channel_id, source, trigger, status, period_from, period_to, created_by) SELECT 1, (SELECT id FROM channels WHERE merchant_id=1), 'api', 'manual', 'done', now(), now()+interval '1 day', 'x' FROM generate_series(1,60)`)
	e.sql(`INSERT INTO recon_items (merchant_id, run_id, kind, ref) SELECT 1, 60, 'missing_local', 'm'||i FROM generate_series(1,250) i`)
	next := regexp.MustCompile(`href="([^"]*[?&](?:amp;)?(?:after|before)=[^"]*)"`)
	for path, want := range map[string]int{"/admin/m/a?status=expired": 1050, "/admin/m/a/payments?status=expired": 1050, "/admin/m/a/webhook": 60, "/admin/m/a/recon": 60, "/admin/m/a/recon/60": 250} {
		rows := regexp.MustCompile(map[bool]string{true: `<td><code>m\d+`, false: `(?s)<tr>\s*<td`}[want == 250])
		seen := 0
		for page := path; page != ""; {
			code, body := b.get(page)
			if code != 200 {
				t.Fatal(page, code, body)
			}
			n := len(rows.FindAllString(body, -1))
			if seen += n; n == 0 || seen > 2*want {
				t.Error(page, n)
				break
			}
			m := next.FindAllStringSubmatch(body, -1)
			if page = ""; len(m) > 0 {
				if page = html.UnescapeString(m[len(m)-1][1]); strings.HasPrefix(page, "?") {
					u, _ := url.Parse(path)
					page = u.Path + page
				}
			}
		}
		if seen != want {
			t.Errorf("%s: thấy %d dòng, muốn %d", path, seen, want)
		}
	}
	if csv := faulted(b, 200, "GET", "/admin/m/a/transactions.csv"); strings.Count(csv, "\n") != 1051 {
		t.Error("file thiếu dòng", strings.Count(csv, "\n"))
	}
	if code, _ := b.post("/admin/m/a/leave/export"); code != 200 {
		t.Error(code)
	}
}

func TestFormMistakes(t *testing.T) {
	e := setup(t)
	root, b := e.login(""), e.login(account.Admin)
	e.login(account.Viewer)
	lost := e.buy("a", "lost", 1000)
	e.mock.FailQuery(lost, errors.New("bảo trì"))
	bigFile := "a;b\n" + strings.Repeat("x", maxFile)
	if _, body := b.upload("a", bigFile); !strings.Contains(body, "File tối đa 10 MB") {
		t.Error(alert(body))
	}
	e.sql(`INSERT INTO channels (merchant_id, code, name, uid, provider, currency, min_amount, max_amount) VALUES (1, 'cu', 'Cổng cũ', 'ch_cu', 'khong-con', 'VND', 1, 2)`)
	for _, c := range []struct {
		b    *browser
		want string
		code int
		path string
		kv   []string
	}{
		{b, "chưa được bật trên máy chủ|hiện không được bật", 400, "/admin/m/a/channels/cu/edit", nil},
		{b, "Không tìm thấy", 404, "/admin/m/a/channels/new", nil},
		{b, "Ngày không hợp lệ", 400, "/admin/m/a?from=x", nil},
		{b, "Ngày không hợp lệ", 400, "/admin/m/a/transactions.csv?to=x", nil},
		{b, "không hỏi được cổng", 502, "/admin/m/a/t/" + lost + "/sync", []string{}},
		{b, "Mã website", 200, "/admin/m/a/channels/new?provider=vnpay", nil},
		{b, "số nguyên", 400, "/admin/m/a/channels/new", []string{"provider", "vnpay", "min", "x", "cfg_tmn_code", "GIU-LAI"}},
		{b, "Hạn mức phải là số nguyên", 400, "/admin/m/a/keys", []string{"name", "x", "charge", "1", "limit_vnd", "1.000", "days", "1"}},
		{b, "Hạn mức phải là số nguyên", 400, "/admin/m/a/keys", []string{"name", "x", "refund", "1", "refund_vnd", "1.000", "days", "1"}},
		{b, "Không tìm thấy", 404, "/admin/m/a/support/khac", []string{}},
		{b, "Tỉ lệ phải là số nguyên", 400, "/admin/m/a/integration/credit", []string{"currency", "VND", "unit", "xu", "per_amount", "1.000"}},
		{b, "Đã lưu", 200, "/admin/m/a/integration/credit", []string{"currency", "VND", "unit", "xu", "per_amount", "1000", "credits", "1", "bonuses", "\n100000 = 5\n\n"}},
		{b, "Đã lưu", 200, "/admin/m/a/integration/credit-remove", []string{"currency", "VND"}},
		{b, "URL", 400, "/admin/m/a/webhook/url", []string{"url", "ftp://x"}},
		{b, "Không tìm thấy", 404, "/admin/m/a/autopay", []string{"card", "khong-co"}},
		{b, "Hạn mức phải là số nguyên", 400, "/admin/connect", strings.Split("mine 1 merchant a refund 1 refund_vnd 1.000", " ")},
		{root, "tối đa 500 ký tự", 400, "/admin/system/notice", []string{"notice", strings.Repeat("x", 501)}},
		{root, "Không tìm thấy", 404, "/admin/users/1/khac", []string{}},
		{root, "Chỉ hiện một lần", 200, "/admin/users/3/reset", []string{}},
		{root, "@font-face|font", 200, "/admin/style.css", nil},
		{e.stranger(), "Đăng nhập", 200, "/admin/2fa", nil},
	} {
		if c.path == "/admin/connect" {
			for k, v := range connectQuery() {
				c.kv = append(c.kv, k, v[0])
			}
		}
		var code int
		var body string
		if c.kv == nil {
			code, body = c.b.get(c.path)
		} else {
			code, body = c.b.post(c.path, c.kv...)
		}
		if code != c.code || !regexp.MustCompile(c.want).MatchString(body) {
			t.Errorf("%s: %d, muốn %q: %s", c.path, code, c.want, alert(body))
		}
	}
	id := e.count(`SELECT user_id::int FROM merchant_users WHERE merchant_id=1 ORDER BY user_id LIMIT 1`)
	if code, body := root.post("/admin/m/a/members/" + itoa(int64(id)) + "/remove"); code != 200 || !strings.Contains(body, "Đã gỡ") { // tự gỡ mình thì về trang chủ
		t.Error(code, alert(body))
	}
	e.sql(`DELETE FROM admin_sessions`)
	if _, body := b.get("/admin/2fa"); !strings.Contains(body, `name="password"`) {
		t.Error("phiên đã hết mà vẫn hỏi bước hai")
	}

	// File thiếu, và lịch trừ thẻ với giờ bịa.
	b.relogin()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range map[string]string{"channel": "main", "from": today(), "to": today()} {
		w.WriteField(k, v)
	}
	w.Close()
	res, err := b.c.Post(b.url+"/admin/m/a/recon/file", w.FormDataContentType(), &buf)
	if code, body := b.read(res, err); code != 400 || !strings.Contains(body, "Cần chọn file CSV") {
		t.Error(code, body)
	}
	card := e.busyShop("KHACH")
	if code, body := b.post("/admin/m/a/autopay", "card", card.UID, "request_id", "q", "amount", "1000", "every", "month", "start", "ngày mai"); code != 400 || !strings.Contains(body, "Thời điểm lần đầu không hợp lệ") {
		t.Error(code, body)
	}
}

// Mẫu trang hỏng thì báo lỗi, không hiện nửa trang.
func TestBrokenTemplate(t *testing.T) {
	u := &ui{log: slog.New(slog.DiscardHandler), pages: map[string]*template.Template{"x": template.Must(template.New("layout.html").Parse(`nửa trang {{.KhongCo}}`))}}
	w := httptest.NewRecorder()
	u.render(w, nil, 200, "x", page{})
	if w.Code != 500 || strings.Contains(w.Body.String(), "nửa trang") {
		t.Error(w.Code, w.Body)
	}
	if qrSVG(strings.Repeat("x", 5000), "") != "" {
		t.Error("chữ quá dài không vẽ được mã QR")
	}
}
