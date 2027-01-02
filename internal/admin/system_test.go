package admin

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

const zeroKeyTail = "AAAAAAA=" // khoá thử toàn byte 0

func TestFirstSetup(t *testing.T) {
	e := setup(t)
	db := testdb.New(t) // bản cài còn trống
	acc := account.New(db, e.kr)
	srv := httptest.NewServer(Handler(db, e.svc, acc, e.rec, e.hook, System{Check: ops.Checker{}.Run}, false, slog.New(slog.DiscardHandler)))
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	do := func(res *http.Response, err error) (int, string, string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b), res.Request.URL.Path
	}
	open := func(token string) (int, string) {
		code, body, _ := do(c.Get(srv.URL + "/admin/setup?token=" + token))
		return code, body
	}
	if code, body := open(""); code != 404 || strings.Contains(body, "<form method=\"post\" action=\"/admin/setup\"") {
		t.Error("chưa lấy link thì không ai mở được trang thiết lập", code)
	}
	old, err := acc.NewSetupToken(e.ctx)
	e.must(err)
	token, err := acc.NewSetupToken(e.ctx)
	e.must(err)
	if code, _ := open(old); code != 404 {
		t.Error("link mới phải thay link cũ", code)
	}
	if _, err := db.Exec(e.ctx, `UPDATE system_state SET updated_at = now() - interval '61 minutes'`); err != nil {
		t.Fatal(err)
	}
	if code, _ := open(token); code != 404 {
		t.Error("link quá hạn", code)
	}
	if _, err := db.Exec(e.ctx, `UPDATE system_state SET updated_at = now()`); err != nil {
		t.Fatal(err)
	}
	if code, body := open(token); code != 200 || strings.Contains(body, "AAAAAAA") {
		t.Error("trang không được để lộ khoá chính", code)
	}

	good := url.Values{"token": {token}, "email": {"Chu@example.com"}, "password": {"mat-khau-rat-dai"}, "again": {"mat-khau-rat-dai"}, "name": {"Shop Hoa"}, "code": {"shop-hoa"}, "key_tail": {zeroKeyTail}}
	for field, bad := range map[string]string{"key_tail": "BBBBBBBB", "again": "khac", "email": "khong-phai-email", "code": "Có Dấu", "name": " "} {
		v := url.Values{}
		for k := range good {
			v.Set(k, good.Get(k))
		}
		v.Set(field, bad)
		if code, body, _ := do(c.PostForm(srv.URL+"/admin/setup", v)); code != 400 || !strings.Contains(body, `role="alert"`) || strings.Contains(body, "mat-khau-rat-dai") {
			t.Error(field, code)
		}
	}
	good.Set("password", "ngan")
	good.Set("again", "ngan")
	if code, _, _ := do(c.PostForm(srv.URL+"/admin/setup", good)); code != 400 {
		t.Error("mật khẩu ngắn", code)
	}
	var n int
	e.must(db.QueryRow(e.ctx, `SELECT (SELECT count(*) FROM admin_users) + (SELECT count(*) FROM merchants)`).Scan(&n))
	if n != 0 {
		t.Fatal("lần gửi hỏng không được để lại gì", n)
	}

	good.Set("password", "mat-khau-rat-dai")
	good.Set("again", "mat-khau-rat-dai")
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 5 {
		v, _ := url.ParseQuery(good.Encode())
		v.Set("email", string(rune('a'+i))+"@example.com")
		wg.Go(func() {
			j, _ := cookiejar.New(nil)
			res, err := (&http.Client{Jar: j}).PostForm(srv.URL+"/admin/setup", v)
			if err != nil {
				return
			}
			res.Body.Close()
			if res.Request.URL.Path == "/admin/2fa" {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	e.must(db.QueryRow(e.ctx, `SELECT count(*) FROM admin_users WHERE is_platform_admin`).Scan(&n))
	if won.Load() != 1 || n != 1 {
		t.Error("mã chỉ dùng được một lần", won.Load(), n)
	}
	if code, _ := open(token); code != 404 {
		t.Error("đã có tài khoản thì đóng trang thiết lập", code)
	}
	if _, err := acc.NewSetupToken(e.ctx); err != account.ErrSetupDone {
		t.Error("đã có tài khoản thì không cấp link nữa", err)
	}
}

func TestSystemPageAndRestore(t *testing.T) {
	e := setup(t)
	root, viewer := e.login(""), e.login(account.Viewer)
	taken := time.Now().Add(-5 * time.Hour)
	e.sql(`INSERT INTO cards (merchant_id, channel_id, uid, account_ref, status) SELECT merchant_id, id, 'card_x', 'u1', 'active' FROM channels WHERE merchant_id=` + itoa(e.ids["a"]))
	e.sql(`INSERT INTO autopays (merchant_id, card_id, uid, request_id, account_ref, currency, type, amount, every, start_at, next_run_at)
		SELECT merchant_id, id, 'auto_x', 'r', 'u1', 'VND', 'schedule', 5000, 'month', now(), now() - interval '1 hour' FROM cards`)
	if paused, err := ops.AfterRestore(e.ctx, e.db, taken); err != nil || paused != 1 {
		t.Fatal(paused, err)
	}
	if _, err := e.svc.RunAutopays(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.mock.Charges != 0 {
		t.Error("khôi phục xong không được tự trừ thẻ", e.mock.Charges)
	}
	if _, body := root.get("/admin/"); !strings.Contains(body, "Đăng nhập quản trị") {
		t.Error("khôi phục phải huỷ mọi phiên")
	}
	e.sql(`DELETE FROM login_failures`)
	root.relogin()
	viewer.relogin()
	if _, body := root.get("/admin/"); !strings.Contains(body, "vừa được khôi phục") {
		t.Error("trang chủ phải nhắc")
	}
	if _, body := viewer.get("/admin/"); strings.Contains(body, "vừa được khôi phục") {
		t.Error("người không quản trị nền tảng không cần thấy")
	}
	if _, body := root.get("/admin/m/a/autopay"); !strings.Contains(body, "vừa được khôi phục; kiểm tra ở cổng") {
		t.Error("lịch phải ghi lý do dừng")
	}
	if _, body := root.get("/admin/system"); !strings.Contains(body, "v-test") || !strings.Contains(body, "Mở được mọi key đã lưu") || !strings.Contains(body, "Đối soát từng kênh") {
		t.Error(body)
	}
	if _, body := root.post("/admin/system/restored"); strings.Contains(body, "Đối soát từng kênh") {
		t.Error("xác nhận xong thì hết nhắc")
	}
	e.must(ops.MarkBackup(e.ctx, e.db, time.Now().Add(-72*time.Hour), false))
	if _, body := root.get("/admin/"); !strings.Contains(body, "không có bản sao lưu mới") {
		t.Error("sao lưu ngừng chạy phải báo ở trang chủ")
	}
}

// relogin đăng nhập lại bằng tài khoản cũ.
func (b *browser) relogin() {
	b.Helper()
	b.sql(`UPDATE admin_users SET totp_last_step = 0`) // cho dùng lại mã của cùng nửa phút
	b.post("/admin/login", "email", b.email, "password", b.pw)
	if code, body := b.post("/admin/2fa", "code", account.TOTP(b.totp, account.Step(time.Now()))); code != 200 || strings.Contains(body, `role="alert"`) {
		b.Fatal("đăng nhập lại", code, body)
	}
}
