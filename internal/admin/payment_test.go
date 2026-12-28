package admin

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

func TestIntegrationAndPaymentPages(t *testing.T) {
	e := setup(t)
	root, op := e.login(""), e.login(account.Operator)
	const p = "/admin/m/a/integration"
	if _, body := root.post(p+"/wallet", "on", "0"); !strings.Contains(body, "Đang tắt") || strings.Contains(body, "Lịch sử số dư") {
		t.Error("tắt giữ số dư phải ẩn trang số dư")
	}
	if code, body := root.post(p+"/origins", "origins", "https://shop.example\r\nhttp://xau.example"); code != 400 || !strings.Contains(body, "http://xau.example</textarea>") {
		t.Error("tên miền sai phải bị từ chối và giữ lại chữ đã nhập", code)
	}
	root.post(p+"/origins", "origins", "https://shop.example/\r\n\r\nhttps://m.shop.example")
	if in, err := e.svc.Integration(e.ctx, e.ids["a"]); err != nil || strings.Join(in.ReturnOrigins, " ") != "https://shop.example https://m.shop.example" {
		t.Error(in, err)
	}
	if code, body := root.post(p+"/credit", "currency", "VND", "unit", "xu", "per_amount", "1000", "credits", "10", "bonuses", "500.000 = 10"); code != 400 || !strings.Contains(body, "500.000") {
		t.Error(code)
	}
	if _, body := root.post(p+"/credit", "currency", "VND", "unit", "<b>xu", "per_amount", "1000", "credits", "10", "bonuses", "500000 = 10", "packages", "100000=1200\r\n"); !strings.Contains(body, "Gói 100.000 VND được 1200 &lt;b&gt;xu") || !strings.Contains(body, "thưởng thêm 10%") {
		t.Error(body)
	}
	if _, body := root.get(p + "?edit=VND"); !strings.Contains(body, "100000 = 1200\n</textarea>") {
		t.Error("nút Sửa phải điền sẵn quy tắc")
	}

	pay, _, err := e.svc.CreatePayment(e.ctx, e.keys["a"], payment.PaymentRequest{RequestID: "don-1", Amount: 100_000, Currency: "VND", AccountRef: "khach-1", Credit: &payment.CreditRequest{}})
	e.must(err)
	_, err = e.svc.StartPayment(context.Background(), pay.UID, "main", "127.0.0.1")
	e.must(err)
	ts, err := e.svc.Attempts(e.ctx, pay.ID)
	e.must(err)
	e.pay("a", ts[0].Ref, 100_000, "VND")
	_, err = e.db.Exec(e.ctx, `UPDATE payments SET paid_at = now() - interval '1 hour', duplicate_amount = 5000`)
	e.must(err)
	_, body := op.get("/admin/m/a/payments")
	for _, want := range []string{"don-1", "1200 &lt;b&gt;xu", "chưa báo đã cộng credit", "1 khoản khách trả trùng", "trả trùng 5.000 VND"} {
		if !strings.Contains(body, want) {
			t.Errorf("danh sách thiếu %q", want)
		}
	}
	one := "/admin/m/a/payments/" + pay.UID
	if _, body := op.get(one); !strings.Contains(body, ts[0].Ref) || !strings.Contains(body, "chưa báo đã cộng") {
		t.Error(body)
	}
	op.post(one + "/refunded")
	if _, body := op.post(one + "/ack"); !strings.Contains(body, "Đã báo cộng cho khách") || !strings.Contains(body, "Đã ghi nhận hoàn") {
		t.Error(body)
	}
	if _, body := op.get("/admin/m/a/payments"); strings.Contains(body, `class="note `) {
		t.Error("xử lý xong thì hết cảnh báo")
	}
	if _, body := op.get("/admin/m/a/t/" + ts[0].Ref); !strings.Contains(body, one) || strings.Contains(body, "Sổ cái") {
		t.Error("giao dịch phải dẫn về thanh toán và không có sổ cái")
	}
	if code, _ := root.get("/admin/m/b/payments/" + pay.UID); code != 404 {
		t.Error("xem được thanh toán của merchant khác", code)
	}
}

func TestKeyPage(t *testing.T) {
	e := setup(t)
	b := e.login("")
	const p = "/admin/m/a/keys"
	newKey := func(kv ...string) (int, string, string) {
		code, body := b.post(p, kv...)
		return code, body, regexp.MustCompile(`pg[ks]_\w+`).FindString(body)
	}
	_, body, key := newKey("name", "Plugin", "days", "90", "ips", "203.0.113.7\r\n10.1.2.3/8")
	if !strings.HasPrefix(key, "pgs_") || !strings.Contains(body, "chỉ từ 203.0.113.7/32, 10.0.0.0/8") || !strings.Contains(body, "Ký từng yêu cầu") {
		t.Error(key, body)
	}
	if _, body := b.get(p); strings.Contains(body, key) {
		t.Error("key bị hiện lại")
	}
	if code, body, _ := newKey("name", "Máy chủ", "days", "0", "charge", "1"); code != 400 || !strings.Contains(body, "phải có hạn mức") || !strings.Contains(body, `value="Máy chủ"`) {
		t.Error("thiếu hạn mức", code)
	}
	if _, body, key := newKey("name", "Máy chủ", "days", "0", "charge", "1", "limit_vnd", "5000000", "bearer", "1"); !strings.HasPrefix(key, "pgk_") || !strings.Contains(body, "tối đa 5.000.000 VND mỗi ngày") {
		t.Error(key, body)
	}
}
