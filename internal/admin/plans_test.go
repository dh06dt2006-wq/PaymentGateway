package admin

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

// payInvoice trả hoá đơn mới nhất qua kênh giả của merchant nhận phí (b).
func (e *env) payInvoice() {
	e.Helper()
	var uid string
	var amount int64
	e.must(e.db.QueryRow(e.ctx, `SELECT p.uid, p.amount FROM invoices i JOIN payments p ON p.id=i.payment_id ORDER BY i.id DESC LIMIT 1`).Scan(&uid, &amount))
	_, err := e.svc.StartPayment(e.ctx, uid, "main", "127.0.0.1")
	e.must(err)
	var ref string
	e.must(e.db.QueryRow(e.ctx, `SELECT t.ref FROM transactions t JOIN payments p ON p.id=t.payment_id WHERE p.uid=$1`, uid).Scan(&ref))
	e.pay("b", ref, amount, "VND")
}

func (e *env) planUntil() (until *time.Time) {
	e.Helper()
	e.must(e.db.QueryRow(e.ctx, `SELECT plan_until FROM merchants WHERE code='a'`).Scan(&until))
	return until
}

func TestBuyPlan(t *testing.T) {
	e := setup(t)
	op := e.login("")
	save := func(kv ...string) (int, string) { return op.post("/admin/plans", kv...) }
	if code, body := op.get("/admin/plans"); code != 200 || !strings.Contains(body, "Chưa bán gói") || !strings.Contains(body, `name="max_VND" value="2.000.000"`) || !strings.Contains(body, `name="max_USD" value="80,00"`) {
		t.Fatal(code, body)
	}
	if code, body := save("code", "pro", "name", "Chuyên nghiệp", "price", "200.000", "currency", "VND", "active", "1", "max_VND", "50.000.000", "monthly", "5000"); code != 200 || !strings.Contains(body, "200.000 VND mỗi tháng") {
		t.Fatal(code, body)
	}
	save("code", "max", "name", "Lớn", "price", "400000", "currency", "VND", "active", "1")
	save("code", "cu", "name", "Cũ", "price", "100000", "currency", "VND")
	save("code", "quocte", "name", "Quốc tế", "price", "9,5", "currency", "USD", "active", "1")
	for _, c := range []struct {
		want string
		kv   []string
	}{
		{"mã gói", []string{"code", "A B", "name", "x", "price", "1", "currency", "VND"}},
		{"tên gói", []string{"code", "x", "price", "1", "currency", "VND"}},
		{"loại tiền", []string{"code", "x", "name", "x", "price", "1", "currency", "EUR"}},
		{"số tiền không hợp lệ", []string{"code", "x", "name", "x", "price", "-1", "currency", "VND"}},
		{"phải là số", []string{"code", "x", "name", "x", "price", "1", "currency", "VND", "monthly", "x"}},
		{"không hợp lệ", []string{"code", "x", "name", "x", "price", "1", "currency", "VND", "monthly", "-1"}},
		{"phải có giá", []string{"code", "x", "name", "x", "currency", "VND"}},
		{"không có giá", []string{"code", "free", "name", "x", "price", "5", "currency", "VND"}},
	} {
		if code, body := save(c.kv...); code != 400 || !strings.Contains(body, c.want) {
			t.Error(c.want, code, body)
		}
	}

	// Chưa bật thu phí, rồi bật nhưng cửa hàng chưa đủ điều kiện.
	b := e.login(account.Admin)
	buy := func(plan, months string) (int, string) {
		return b.post("/admin/m/a/plan/buy", "plan", plan, "months", months)
	}
	refused := func(want, plan, months string) {
		t.Helper()
		if code, body := buy(plan, months); code != 400 || !strings.Contains(body, want) {
			t.Error(want, code, body)
		}
	}
	refused("hiện không bán", "pro", "1")
	e.svc.UseBilling("b")
	refused("không cần mua gói", "pro", "1")
	e.sql(`UPDATE merchants SET approved_at=NULL, plan_id=(SELECT id FROM plans WHERE code='free') WHERE code='a'`)
	refused("cần được duyệt", "pro", "1")
	if _, body := b.get("/admin/m/a/plan"); strings.Contains(body, "Mua hoặc gia hạn") {
		t.Error("chưa duyệt thì chưa mời mua")
	}
	e.sql(`UPDATE merchants SET approved_at=now()`)
	refused("hiện không bán", "cu", "1")
	refused("hiện không bán", "free", "1")
	refused("chọn số tháng", "pro", "2")
	refused("báo người vận hành", "quocte", "1") // merchant nhận phí chưa có kênh USD
	if err := e.svc.BuyPlan(e.ctx, audit.CLI, e.ids["b"], "pro", 1, ""); !payment.IsCode(err, payment.CodeInvalid) {
		t.Error("merchant nhận phí không tự mua của mình", err)
	}
	if n := e.count(`SELECT count(*) FROM invoices`); n != 0 {
		t.Fatal(n)
	}

	// Mua, trả, có hiệu lực ngay khi quay về.
	_, body := buy("pro", "3")
	if !strings.Contains(body, "Đã ghi lần mua gói") || !strings.Contains(body, "600.000 VND") || !regexp.MustCompile(`<a href="http://x/pay/pay_\w+">Trả</a>`).MatchString(body) {
		t.Fatal(body)
	}
	if e.planUntil() != nil {
		t.Error("chưa trả thì chưa có gói")
	}
	e.payInvoice()
	if _, body = b.get("/admin/m/a/plan"); !strings.Contains(body, "Đã trả") || !strings.Contains(body, "Chuyên nghiệp, tới ") || !strings.Contains(body, "50.000.000 VND") {
		t.Error(body)
	}
	first := e.planUntil()
	if want := time.Now().In(vnTime).AddDate(0, 3, 0); first == nil || first.Sub(want).Abs() > time.Minute {
		t.Fatal(first)
	}
	for range 2 { // ghi nhận nhiều lần không cộng thêm
		e.must(e.svc.RunBilling(e.ctx))
	}
	if u := e.planUntil(); !u.Equal(*first) {
		t.Error("cộng hai lần", u)
	}
	// Tiền phí vào merchant của người vận hành, không đụng tới khoản nào của a.
	if n := e.count(`SELECT count(*) FROM payments WHERE merchant_id=` + fmt.Sprint(e.ids["a"])); n != 0 {
		t.Error(n)
	}
	if n := e.count(`SELECT coalesce(sum(paid_amount),0)::bigint FROM transactions WHERE merchant_id=` + fmt.Sprint(e.ids["b"])); n != 600_000 {
		t.Error(n)
	}
	refused("chờ hết hạn", "quocte", "1")

	// Đổi sang gói đắt gấp đôi: phần còn lại tính bằng nửa. Lần này tiến trình nền ghi nhận.
	buy("max", "1")
	e.payInvoice()
	e.must(e.svc.RunBilling(e.ctx))
	want := time.Now().Add(time.Until(*first)/2).In(vnTime).AddDate(0, 1, 0)
	if u := e.planUntil(); u.Sub(want).Abs() > time.Minute {
		t.Error(u, want)
	}
	if subject, _ := e.mailed(b.email); subject != "Đã nhận phí, gói được cộng thêm thời gian (Shop a)" {
		t.Error(subject)
	}
	// Khoản quá hạn thì không trả được nữa.
	buy("max", "1")
	e.sql(`UPDATE payments SET status='expired' WHERE status='pending'`)
	if _, body := b.get("/admin/m/a/plan"); strings.Contains(body, ">Trả</a>") || !strings.Contains(body, "Hết hạn") {
		t.Error(body)
	}
	if _, body := op.get("/admin/shops/a"); !strings.Contains(body, "600.000 VND") {
		t.Error("người vận hành phải thấy lần mua", body)
	}
	e.svc.UseBilling("khong-co")
	if code, _ := buy("max", "1"); code != 404 {
		t.Error(code)
	}
}

func TestSetPlan(t *testing.T) {
	e := setup(t)
	op := e.login("")
	e.must(e.svc.SavePlan(e.ctx, audit.CLI, payment.Plan{Code: "pro", Name: "Pro", Price: 100, Currency: "VND", Active: true}))
	set := func(plan, until string) (int, string) {
		return op.post("/admin/shops/a/plan", "plan", plan, "until", until)
	}
	if code, body := set("pro", "2099-12-31"); code != 200 || !strings.Contains(body, "Pro, tới 31/12/2099") {
		t.Error(code, body)
	}
	b := e.login(account.Viewer)
	if _, body := b.get("/admin/m/a/plan"); !strings.Contains(body, "31/12/2099") || strings.Contains(body, "<form method=\"post\" action=\"/admin/m/a/plan") {
		t.Error(body)
	}
	for _, c := range [][3]string{{"pro", "x", "không hợp lệ"}, {"trial", "", "không có gói"}, {"free", "2099-12-31", "gói có giá"}, {"", "2099-12-31", "gói có giá"}} {
		if code, body := set(c[0], c[1]); code != 400 || !strings.Contains(body, c[2]) {
			t.Error(c, code, body)
		}
	}
	if code, body := set("", ""); code != 200 || !strings.Contains(body, "Không có hạn mức") {
		t.Error(code, body)
	}
	if code, _ := op.post("/admin/shops/khong-co/plan", "until", "2099-12-31"); code != 404 {
		t.Error(code)
	}
}

// Nhắc đúng bốn lần cho mỗi hạn, không lặp.
func TestPlanReminders(t *testing.T) {
	e := setup(t)
	b := e.login(account.Admin)
	e.must(e.svc.SavePlan(e.ctx, audit.CLI, payment.Plan{Code: "pro", Name: "Pro", Price: 100, Currency: "VND", Active: true}))
	e.sql(`DELETE FROM mails`)
	at := func(shift, want string) {
		t.Helper()
		e.sql(`DELETE FROM mails`)
		e.sql(`UPDATE merchants SET plan_id=(SELECT id FROM plans WHERE code='pro'), plan_until=now()+interval '` + shift + `' WHERE code='a'`)
		for range 2 {
			e.must(e.svc.RunBilling(e.ctx))
		}
		n := e.count(`SELECT count(*) FROM mails`)
		if want == "" {
			if n != 0 {
				t.Error(shift, n)
			}
			return
		}
		if subject, _ := e.mailed(b.email); n != 1 || subject != want+" (Shop a)" {
			t.Error(shift, n, subject)
		}
	}
	at("8 days", "")
	at("6 days", "Gói Pro còn 7 ngày")
	at("20 hours", "Gói Pro hết hạn vào ngày mai")
	at("-1 hour", "Gói Pro đã hết hạn")
	if _, body := b.get("/admin/m/a/plan"); !strings.Contains(body, "đã hết hạn") || !strings.Contains(body, "giữ thêm 7 ngày") {
		t.Error(body)
	}
	at("-8 days", "Gói Pro đã ngừng, cửa hàng về gói Miễn phí")
	if _, body := b.get("/admin/m/a/plan"); !strings.Contains(body, "<dd>Miễn phí") {
		t.Error(body)
	}
}
