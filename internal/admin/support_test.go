package admin

import (
	"regexp"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
)

func (e *env) count(q string, args ...any) (n int) {
	e.Helper()
	e.must(e.db.QueryRow(e.ctx, q, args...).Scan(&n))
	return n
}

// S11: người vận hành nền tảng không vào được merchant nào nếu chưa được cho phép, và không bao giờ tới được cấu hình.
func TestOperatorNeedsGrant(t *testing.T) {
	e := setup(t)
	owner := e.login(account.Admin)
	pw, err := e.acc.CreateUser(e.ctx, audit.CLI, "vanhanh@example.com", true)
	e.must(err)
	root := e.browser("vanhanh@example.com", pw)

	sweep := func(allowed account.Role) {
		t.Helper()
		param := regexp.MustCompile(`\{\w+\}`)
		for _, route := range (&ui{}).merchantRoutes() {
			method, pattern, _ := strings.Cut(route.pattern, " ")
			path := param.ReplaceAllString(strings.Replace(pattern, "{m}", "a", 1), "1")
			do := root.get
			if method == "POST" {
				do = func(p string) (int, string) { return root.post(p) }
			}
			code, _ := do(path)
			switch {
			case allowed == "" && code != 404, allowed != "" && !allowed.Allows(route.need) && code != 403, allowed.Allows(route.need) && code == 403:
				t.Errorf("quyền %q, %s: %d", allowed, route.pattern, code)
			}
		}
	}
	sweep("")
	if _, body := root.get("/admin/"); !strings.Contains(body, "Shop a") || strings.Contains(body, `href="/admin/m/a`) || !strings.Contains(body, "Không vào được") {
		t.Error("thấy tên merchant nhưng không có đường vào", body)
	}
	if code, _ := owner.post("/admin/m/a/support/grant", "role", "admin", "hours", "1"); code != 400 {
		t.Error("cho được quyền quản trị", code)
	}
	if code, _ := owner.post("/admin/m/a/support/grant", "role", "viewer", "hours", "9999"); code != 400 {
		t.Error("cho được thời hạn tuỳ ý", code)
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE action='support.access'`); n != 0 {
		t.Error(n)
	}
	for _, role := range []account.Role{account.Viewer, account.Operator} {
		if _, body := owner.post("/admin/m/a/support/grant", "role", string(role), "hours", "4"); !strings.Contains(body, "Đóng ngay") {
			t.Fatal(body)
		}
		sweep(role)
	}
	if _, body := root.get("/admin/m/a/payments"); !strings.Contains(body, "Bạn đang vào hỗ trợ") || strings.Contains(body, "/admin/m/a/channels") {
		t.Error(body)
	}
	if _, body := root.get("/admin/"); !strings.Contains(body, "Hỗ trợ đến") {
		t.Error(body)
	}
	if code, _ := root.get("/admin/m/b/payments"); code != 404 {
		t.Error("quyền ở a dùng được cho b", code)
	}
	if _, body := owner.get("/admin/m/a/audit"); !strings.Contains(body, "Người hỗ trợ mở trang") || !strings.Contains(body, "/admin/m/a/payments") || !strings.Contains(body, "vanhanh@example.com") {
		t.Error("chủ merchant phải thấy người hỗ trợ đã mở gì")
	}
	e.sql(`UPDATE support_grants SET created_at=now()-interval '5 hours', expires_at=now()-interval '1 second' WHERE revoked_at IS NULL`)
	sweep("")
	owner.post("/admin/m/a/support/grant", "role", "operator", "hours", "72")
	if code, _ := root.get("/admin/m/a"); code != 200 {
		t.Error(code)
	}
	owner.post("/admin/m/a/support/revoke")
	sweep("")

	// Khoá merchant vẫn là việc của người vận hành.
	if root.post("/admin/m/a/enabled", "on", "0"); e.count(`SELECT count(*) FROM merchants WHERE code='a' AND NOT enabled`) != 1 {
		t.Error("không khoá được merchant")
	}
}

// Đặt lại mật khẩu và hai bước không được thành đường vòng để vào bằng tên người khác.
func TestOperatorCannotTakeOver(t *testing.T) {
	e := setup(t)
	owner := e.login(account.Admin)
	pw, err := e.acc.CreateUser(e.ctx, audit.CLI, "vanhanh@example.com", true)
	e.must(err)
	root := e.browser("vanhanh@example.com", pw)
	uid, err := e.acc.UserID(e.ctx, owner.email)
	e.must(err)
	user := "/admin/users/" + itoa(uid)
	for _, action := range []string{"/reset", "/reset-2fa"} {
		if code, body := root.post(user + action); code != 400 || !strings.Contains(body, "chính họ") {
			t.Error(action, code)
		}
	}
	owner.sql(`UPDATE admin_users SET totp_last_step=0`)
	if code, _ := owner.get("/admin/m/a/channels"); code != 200 {
		t.Error("bị từ chối thì phiên của chủ phải còn nguyên", code)
	}

	e.acc.UseLinks(e.url)
	link := func() string {
		t.Helper()
		var body string
		e.must(e.db.QueryRow(e.ctx, `SELECT body FROM mails WHERE recipient=$1 AND subject LIKE 'Đặt mật khẩu%' ORDER BY id DESC LIMIT 1`, owner.email).Scan(&body))
		return regexp.MustCompile(`/admin/set-password\?token=\w+`).FindString(body)
	}
	for _, action := range []string{"/reset", "/reset-2fa"} {
		_, body := root.post(user + action)
		l := link()
		if !strings.Contains(body, "Đã gửi link") && action == "/reset" || strings.Contains(body, "token=") || strings.Contains(body, `class="secret"`) || l == "" {
			t.Fatal(action, "người vận hành không được thấy mật khẩu hay link", body)
		}
		if code, _ := owner.post("/admin/login", "email", owner.email, "password", owner.pw); code != 401 {
			t.Error(action, "mật khẩu cũ phải hết dùng", code)
		}
		if code, _ := owner.get(l + "x"); code != 400 {
			t.Error("nhận link sai", code)
		}
		token := l[strings.Index(l, "=")+1:]
		if code, body := owner.get(l); code != 200 || !strings.Contains(body, owner.email) {
			t.Error(code, body)
		}
		if code, _ := owner.post("/admin/set-password", "token", token, "new", "ngan", "again", "ngan"); code != 400 {
			t.Error("mật khẩu ngắn", code)
		}
		owner.pw = "mat-khau-moi-rat-dai" + action
		if _, body := owner.post("/admin/set-password", "token", token, "new", owner.pw, "again", owner.pw); !strings.Contains(body, "Đăng nhập quản trị") {
			t.Error(body)
		}
		if code, _ := owner.get(l); code != 400 {
			t.Error("link dùng được lần hai", code)
		}
		if code, _ := owner.post("/admin/login", "email", owner.email, "password", owner.pw); code != 200 {
			t.Error("mật khẩu mới không dùng được", code)
		}
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE merchant_id=$1 AND action='member.login_reset'`, e.ids["a"]); n != 2 {
		t.Error("merchant phải thấy trong nhật ký", n)
	}
	if _, body := root.post("/admin/users", "email", "moi@example.com"); strings.Contains(body, `class="secret"`) || !strings.Contains(body, "Đã gửi link") {
		t.Error(body)
	}
}

func TestMerchantKeepsAnAdmin(t *testing.T) {
	e := setup(t)
	owner := e.login(account.Admin)
	uid, err := e.acc.UserID(e.ctx, owner.email)
	e.must(err)
	if code, _ := owner.post("/admin/m/a/members", "email", owner.email, "role", "viewer"); code != 400 {
		t.Error("tự hạ quyền người quản trị cuối cùng", code)
	}
	if code, _ := owner.post("/admin/m/a/members/" + itoa(uid) + "/remove"); code != 400 {
		t.Error("tự gỡ người quản trị cuối cùng", code)
	}
	root := e.login("")
	if code, _ := root.post("/admin/merchants", "code", "c", "name", "Shop c", "owner", "la@example.com"); code != 400 || e.count(`SELECT count(*) FROM merchants`) != 2 {
		t.Error("giao cho tài khoản không có", code)
	}
	if _, body := root.post("/admin/merchants", "code", "c", "name", "Shop c", "owner", owner.email); !strings.Contains(body, "Shop c") || strings.Contains(body, `href="/admin/m/c`) {
		t.Error("tạo cho người khác thì mình không vào được", body)
	}
	if code, _ := owner.get("/admin/m/c/channels"); code != 200 {
		t.Error("chủ mới không vào được", code)
	}
	if code, body := root.post("/admin/merchants", "code", "d", "name", "Shop d"); code != 200 || !strings.Contains(body, "Kênh thanh toán") {
		t.Error("để trống thì là của mình", code)
	}
}
