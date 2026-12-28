package admin

import (
	"context"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

func TestAutopayPage(t *testing.T) {
	e := setup(t)
	const p = "/admin/m/a/autopay"
	k, err := e.svc.SetupCard(e.ctx, e.keys["a"], payment.CardRequest{AccountRef: "khach-1", Channel: "main"})
	e.must(err)
	e.mock.SaveCard(k.UID, mock.CardOK)
	_, _, err = e.svc.OnCardReturn(context.Background(), k.UID)
	e.must(err)

	b := e.login(account.Admin)
	form := []string{"request_id", "r1", "card", k.UID, "amount", "100000", "when", "threshold", "threshold", "50000", "max_per_day", "2"}
	for range 2 { // bấm gửi hai lần
		if code, body := b.post(p, form...); code != 200 || strings.Count(body, "Số dư dưới 50.000 VND") != 1 || !strings.Contains(body, "4242") {
			t.Fatal(code, body)
		}
	}
	if code, body := b.post(p, "request_id", "r2", "card", k.UID, "amount", "abc", "when", "month"); code != 400 || !strings.Contains(body, `value="abc"`) {
		t.Error("số tiền sai phải báo lỗi và giữ nội dung đã nhập", code)
	}
	if code, body := b.post(p, "request_id", "r3", "card", k.UID, "amount", "5000", "when", "month", "start", "2027-01-31T09:00"); code != 200 || !strings.Contains(body, "31/01/2027 09:00:00") {
		t.Error(code, body)
	}
	rules, err := e.svc.ListAutopays(e.ctx, e.ids["a"], "")
	e.must(err)
	if len(rules) != 2 {
		t.Fatal(rules)
	}
	id := rules[1].UID

	for _, role := range []account.Role{account.Viewer, account.Operator} {
		v := e.login(role)
		if code, body := v.get(p); code != 200 || strings.Contains(body, "Gỡ thẻ</button>") || strings.Contains(body, "Thêm lịch trừ thẻ") {
			t.Error(role, code)
		}
		for _, path := range []string{p, p + "/" + id + "/cancel", p + "/cards/" + k.UID + "/remove"} {
			if code, _ := v.post(path, form...); code != 403 {
				t.Error(role, path, code)
			}
		}
	}
	if code, _ := b.post("/admin/m/b/autopay/" + id + "/cancel"); code != 404 {
		t.Error("đụng được lịch của merchant khác", code)
	}
	if _, body := b.post(p + "/" + id + "/pause"); !strings.Contains(body, "Tạm dừng<br>") || !strings.Contains(body, "Chạy tiếp") {
		t.Error(body)
	}
	if _, body := b.post(p + "/cards/" + k.UID + "/remove"); !strings.Contains(body, "Chưa có lịch nào") || strings.Contains(body, "4242") {
		t.Error("gỡ thẻ phải huỷ lịch", body)
	}
	if _, body := b.get("/admin/m/a/audit"); !strings.Contains(body, "Gỡ thẻ đã lưu") || !strings.Contains(body, "Tạo lịch trừ thẻ") {
		t.Error("thiếu nhật ký")
	}
}
