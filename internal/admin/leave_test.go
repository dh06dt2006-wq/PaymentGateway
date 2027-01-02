package admin

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/url"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// busyShop cho merchant a đủ loại dữ liệu, mọi chỗ của khách đều mang dấu mark.
func (e *env) busyShop(mark string) (card payment.Card) {
	e.Helper()
	p, _, err := e.svc.CreatePayment(e.ctx, e.keys["a"], payment.PaymentRequest{RequestID: "p1", AccountRef: mark, Description: mark, Amount: 5000, Currency: "VND", Channel: "main", Flow: "direct"})
	e.must(err)
	var ref string
	e.must(e.db.QueryRow(e.ctx, `SELECT ref FROM transactions WHERE payment_id=(SELECT id FROM payments WHERE uid=$1)`, p.UID).Scan(&ref))
	e.pay("a", ref, 5000, "VND")
	_, _, err = e.svc.CreateRefund(e.ctx, e.keys["a"], p.UID, payment.GatewayRefundRequest{RequestID: "f1", Amount: 1000, Reason: mark})
	e.must(err)
	card, err = e.svc.SetupCard(e.ctx, e.keys["a"], payment.CardRequest{AccountRef: mark, Channel: "main"})
	e.must(err)
	e.mock.SaveCard(card.UID, mock.CardOK)
	_, _, err = e.svc.OnCardReturn(context.Background(), card.UID)
	e.must(err)
	_, _, err = e.svc.CreateAutopay(e.ctx, audit.CLI, e.keys["a"], payment.AutopayRequest{RequestID: "a1", AccountRef: mark, CardID: card.UID, Type: "schedule", Every: "month", Amount: 5000})
	e.must(err)
	_, err = e.svc.CreateLink(e.ctx, audit.CLI, e.ids["a"], payment.NewLink{Title: "Áo", Amount: 5000, Currency: "VND", AccountRef: mark})
	e.must(err)
	_, err = e.hook.SetURL(e.ctx, audit.CLI, e.ids["a"], "http://x.example/hook")
	e.must(err)
	_, err = e.svc.CreateAPIKey(e.ctx, audit.CLI, e.ids["a"], payment.NewAPIKey{Name: "ký", Scopes: []string{payment.ScopeRead}})
	e.must(err)
	e.sql(`INSERT INTO connections (merchant_id, site, name, platform, webhook_url, webhook_secret, created_by) VALUES (1, 'https://shop.example', 's', '', 'https://shop.example/h', 'niêm-phong', 'x')`)
	return card
}

func TestExportEverything(t *testing.T) {
	e := setup(t)
	e.busyShop("KHACHMOT")
	e.buy("b", "cua-b", 7777)
	b := e.login(account.Admin)
	if _, body := b.get("/admin/m/a/privacy"); !strings.Contains(body, "/admin/m/a/leave") {
		t.Error("phải có đường tới trang rời đi")
	}
	code, body := b.post("/admin/m/a/leave/export")
	if code != 200 {
		t.Fatal(code, body)
	}
	z, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	lines := map[string]int{}
	for _, f := range z.File {
		r, err := f.Open()
		e.must(err)
		raw, err := io.ReadAll(r)
		e.must(err)
		for _, secret := range []string{hookSecret, "niêm-phong", "whsec_", "pgk_", "pgs_", "cua-b", "k1."} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Errorf("%s lộ %q", f.Name, secret)
			}
		}
		if f.Name == "DOC-TRUOC.txt" {
			continue
		}
		for line := range strings.Lines(string(raw)) {
			var v map[string]any
			if err := json.Unmarshal([]byte(line), &v); err != nil {
				t.Error(f.Name, err)
			}
			lines[strings.TrimSuffix(f.Name, ".ndjson")]++
		}
	}
	for name, n := range map[string]int{"merchant": 1, "members": 1, "payments": 1, "transactions": 1, "refunds": 1, "cards": 1, "autopays": 1, "payment_links": 1, "channels": 1, "api_keys": 2, "connections": 1, "disputes": 0} {
		if lines[name] != n {
			t.Errorf("%s: %d dòng, muốn %d", name, lines[name], n)
		}
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE action='merchant.export'`); n != 1 {
		t.Error("phải ghi nhật ký", n)
	}
	e.sql(`ALTER TABLE wallets RENAME TO x`)
	if res, err := b.c.PostForm(b.url+"/admin/m/a/leave/export", url.Values{}); err == nil {
		if _, err := io.ReadAll(res.Body); err == nil {
			t.Error("hỏng giữa chừng thì phải ngắt kết nối, không để file thiếu trông như đủ")
		}
	}
}

func TestCloseShop(t *testing.T) {
	e := setup(t)
	const mark = "KHACHMOT"
	e.busyShop(mark)
	both := e.login(account.Viewer) // còn là thành viên của b nên không bị xoá theo
	e.must(e.acc.SetMember(e.ctx, audit.CLI, e.ids["b"], both.email, account.Viewer))
	b := e.login(account.Admin)
	op := e.login("")
	other := testdb.Snapshot(t, e.db, e.ids["b"])
	ch, err := e.svc.GetChannel(e.ctx, e.ids["a"], "main")
	e.must(err)

	refused := func(want, confirm string) {
		t.Helper()
		if code, body := b.post("/admin/m/a/leave/close", "confirm", confirm); code != 400 || !strings.Contains(body, want) {
			t.Error(want, code, body)
		}
	}
	refused("không khớp", "b")
	e.sql(`UPDATE merchants SET enabled=false WHERE code='a'`)
	refused("đang bị khoá", "a")
	e.sql(`UPDATE merchants SET enabled=true WHERE code='a'`)
	e.svc.UseBilling("a")
	refused("đang nhận phí", "a")
	e.svc.UseBilling("")
	if code, body := b.post("/admin/m/a/leave/cancel"); code != 400 || !strings.Contains(body, "không chờ đóng") {
		t.Error(code, body)
	}

	// Ngừng nhận tiền ngay, đổi ý được.
	if code, body := b.post("/admin/m/a/leave/close", "confirm", " a "); code != 200 || !strings.Contains(body, "Đang chờ đóng") {
		t.Fatal(code, body)
	}
	refused("đang chờ đóng rồi", "a")
	_, _, err = e.svc.CreatePayment(e.ctx, e.keys["a"], payment.PaymentRequest{RequestID: "moi", Amount: 5000, Currency: "VND"})
	if !payment.IsCode(err, payment.CodeClosing) {
		t.Error("đang đóng mà vẫn nhận khoản mới", err)
	}
	if _, err := e.svc.SetupCard(e.ctx, e.keys["a"], payment.CardRequest{AccountRef: "x", Channel: "main"}); !payment.IsCode(err, payment.CodeClosing) {
		t.Error(err)
	}
	if _, body := b.get("/admin/m/a/payments"); !strings.Contains(body, "đang chờ đóng") {
		t.Error("trang chính phải nhắc")
	}
	e.must(e.svc.RunClosing(e.ctx))
	if n := e.count(`SELECT count(*) FROM merchants WHERE closed_at IS NOT NULL`); n != 0 {
		t.Fatal("chưa tới hạn mà đã xoá")
	}
	if code, body := b.post("/admin/m/a/leave/cancel"); code != 200 || !strings.Contains(body, "nhận tiền lại bình thường") {
		t.Error(code, body)
	}
	ref := e.buy("a", "moi", 5000)

	// Tới hạn nhưng còn khoản chưa xong: chờ, báo đúng một lần.
	b.post("/admin/m/a/leave/close", "confirm", "a")
	e.sql(`UPDATE merchants SET closing_at=now() WHERE code='a'`)
	e.sql(`DELETE FROM mails`)
	for range 2 {
		e.must(e.svc.RunClosing(e.ctx))
	}
	if subject, _ := e.mailed(b.email); !strings.HasPrefix(subject, "Cửa hàng chưa đóng được") || e.count(`SELECT count(*) FROM mails WHERE subject LIKE 'Cửa hàng chưa%'`) != 2 { // hai người có quyền Quản trị, mỗi người một thư
		t.Error(subject)
	}
	if _, body := b.get("/admin/m/a/leave"); !strings.Contains(body, "1 khoản đang chờ khách trả") {
		t.Error(body)
	}
	e.pay("a", ref, 5000, "VND")
	e.must(e.svc.RunClosing(e.ctx))
	if n := e.count(`SELECT count(*) FROM merchants WHERE code='a' AND closed_at IS NOT NULL AND NOT enabled`); n != 1 {
		t.Fatal("phải đóng xong")
	}

	// Không còn khoá nào, không còn dấu vết khách nào, tiền và trạng thái còn nguyên.
	for _, q := range []string{
		`SELECT count(*) FROM channels WHERE merchant_id=1 AND (secrets <> '{}' OR settings <> '{}' OR enabled)`, `SELECT count(*) FROM merchant_keys WHERE merchant_id=1`,
		`SELECT count(*) FROM api_keys WHERE merchant_id=1 AND (revoked_at IS NULL OR sign_secret IS NOT NULL)`, `SELECT count(*) FROM connections WHERE merchant_id=1 AND webhook_secret <> ''`,
		`SELECT count(*) FROM merchants WHERE code='a' AND webhook_secret || webhook_secret_old || webhook_url <> ''`, `SELECT count(*) FROM merchant_users WHERE merchant_id=1`,
		`SELECT count(*) FROM admin_sessions s JOIN admin_users u ON u.id=s.user_id WHERE u.email LIKE '%deleted.invalid'`, `SELECT count(*) FROM admin_users WHERE email='` + b.email + `'`,
	} {
		if n := e.count(q); n != 0 {
			t.Error(n, q)
		}
	}
	for _, table := range testdb.MerchantTables(t, e.db) {
		if n := e.count(`SELECT count(*) FROM ` + table + ` x WHERE merchant_id=1 AND x::text LIKE '%` + mark + `%'`); n != 0 {
			t.Error(table, "còn dấu vết khách")
		}
	}
	if n := e.count(`SELECT count(*) FROM webhook_events WHERE payload <> '' AND channel_id=` + itoa(ch.ID)); n != 0 {
		t.Error("còn tin gốc", n)
	}
	if n := e.count(`SELECT sum(paid_amount)::bigint FROM transactions WHERE merchant_id=1 AND status='paid'`); n != 10000 {
		t.Error("số tiền phải còn nguyên", n)
	}
	if e.count(`SELECT count(*) FROM admin_users WHERE email='`+both.email+`' AND enabled`) != 1 {
		t.Error("người còn merchant khác thì giữ tài khoản")
	}
	if subject, _ := e.mailed(b.email); !strings.HasPrefix(subject, "Cửa hàng đã đóng") {
		t.Error(subject)
	}
	if after := testdb.Snapshot(t, e.db, e.ids["b"]); !maps.Equal(other, after) {
		t.Error("đụng tới merchant khác")
	}

	// Sau khi đóng: không ai vào, không key nào dùng được, tin ký bằng khoá rỗng cũng không được nhận.
	if code, _ := b.get("/admin/"); code != 200 { // trang đăng nhập
		t.Error(code)
	}
	if _, body := b.get("/admin/m/a/payments"); !strings.Contains(body, "Đăng nhập") {
		t.Error("tài khoản đã xoá vẫn vào được")
	}
	raw, h := mock.Sign("", ref, gateway.StatusPaid, 5000, "VND")
	for _, uid := range []string{ch.UID, "closed-" + itoa(ch.ID)} {
		if r := e.svc.HandleWebhook(context.Background(), uid, gateway.WebhookRequest{Header: h, Body: raw}); r.Status < 400 {
			t.Error("nhận tin giả ở", uid)
		}
	}
	if _, body := op.get("/admin/"); !strings.Contains(body, "Đã đóng") {
		t.Error(body)
	}
	if code, body := op.post("/admin/m/a/enabled", "on", "1"); code != 400 || !strings.Contains(body, "đã đóng") {
		t.Error(code, body)
	}
	if code, body := op.get("/admin/shops/a"); code != 200 || !strings.Contains(body, "Đã đóng") {
		t.Error(code, body)
	}
	e.must(e.svc.RunClosing(e.ctx))
	_, err = e.svc.RotateKeys(e.ctx, audit.CLI, e.kr)
	e.must(err)
}

// Đóng xong thì mở lại được bằng cùng hộp thư, trừ khi từng bị báo lừa đảo.
func TestReopenAfterClosing(t *testing.T) {
	for _, reported := range []bool{false, true} {
		t.Run(map[bool]string{false: "sạch", true: "bị báo"}[reported], func(t *testing.T) {
			e := central(t, 5)
			e.openShop("hoa@example.com", "Hoa")
			if reported {
				e.buy("a", "r1", 5000)
				e.sql(`INSERT INTO abuse_reports (merchant_id, payment_id, reporter) SELECT m.id, p.id, '\x00' FROM merchants m, payments p WHERE m.code LIKE 'hoa-%'`)
			}
			e.sql(`UPDATE merchants SET closing_at=now() WHERE code LIKE 'hoa-%'`)
			e.must(e.svc.RunClosing(e.ctx))
			e.stranger().post("/admin/signup", "email", "hoa@example.com", "shop", "Hoa", "website", "https://hoa.example", "terms", "1")
			want := map[bool]string{false: "Xác minh email để mở cửa hàng", true: "Email này đã có tài khoản"}[reported]
			if subject, _ := e.mailed("hoa@example.com"); subject != want {
				t.Error(subject)
			}
		})
	}
}
