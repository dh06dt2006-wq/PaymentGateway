package admin

import (
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
)

func TestReportPage(t *testing.T) {
	e := setup(t)
	b := e.login(account.Viewer)
	if code, body := b.get("/admin/m/a/reports"); code != 200 || !strings.Contains(body, "Không có khoản nào") {
		t.Fatal(code, body)
	}
	_, ref := e.paidPayment("p1", 100_000)
	e.must(e.svc.RecordRefund(e.ctx, audit.CLI, e.ids["a"], ref, "r", 30_000, "tay"))
	for _, by := range []string{"", "?by=channel", "?by=site"} {
		if code, body := b.get("/admin/m/a/reports" + by); code != 200 || !strings.Contains(body, "Cả kỳ, VND") || !strings.Contains(body, "70.000") || !strings.Contains(body, "100%") {
			t.Error(by, code, body)
		}
	}
	if _, body := b.get("/admin/m/a/reports?by=site"); !strings.Contains(body, "Không qua website") {
		t.Error(body)
	}
	if code, body := b.get("/admin/m/a/reports.csv?by=channel&from=" + today() + "&to=" + today()); code != 200 || !strings.Contains(body, "main,VND,1,100000,1,30000,0,70000,1,1") {
		t.Error(code, body)
	}
	for _, q := range []string{"from=x", "by=khach", "from=2026-01-02&to=2026-01-01"} {
		for _, p := range []string{"reports", "reports.csv"} {
			if code, _ := b.get("/admin/m/a/" + p + "?" + q); code != 400 {
				t.Error(p, q, code)
			}
		}
	}
}

func TestKeyOpensPage(t *testing.T) {
	e := setup(t)
	b := e.login(account.Admin)
	if code, body := b.get("/admin/m/a/audit/keys"); code != 200 || !strings.Contains(body, "Chưa có tiến trình nào") {
		t.Fatal(code, body)
	}
	e.sql(`INSERT INTO key_opens (merchant_id, key_id, process) SELECT 1, 1, 'worker@may-1' FROM generate_series(1,3)`)
	e.sql(`INSERT INTO key_opens (merchant_id, key_id, process) VALUES (2, 1, 'worker@may-cua-b')`)
	if _, body := b.get("/admin/m/a/audit/keys"); !strings.Contains(body, "Việc chạy nền") || !strings.Contains(body, "may-1") || !strings.Contains(body, ">3</td>") || strings.Contains(body, "may-cua-b") {
		t.Error(body)
	}
	if code, _ := e.login(account.Operator).get("/admin/m/a/audit/keys"); code != 403 {
		t.Error(code)
	}
}

func TestPrivacyPage(t *testing.T) {
	e := setup(t)
	uid, ref := e.paidPayment("p1", 100_000)
	e.sql(`UPDATE payments SET account_ref='khach-1'`)
	e.sql(`UPDATE outbox SET delivered_at=now()`)
	b := e.login(account.Admin)
	const page = "/admin/m/a/privacy"
	if code, _ := b.post(page+"/retention", "days", "x"); code != 400 {
		t.Error(code)
	}
	if code, body := b.post(page+"/retention", "days", "30"); code != 400 || !strings.Contains(body, `value="30"`) {
		t.Error(code, body)
	}
	if code, body := b.post(page+"/retention", "days", "365"); code != 200 || !strings.Contains(body, `value="365"`) {
		t.Error(code, body)
	}
	if _, body := b.get(page + "?account=khong-co"); !strings.Contains(body, "Không có dữ liệu nào") {
		t.Error(body)
	}
	if _, body := b.get(page + "?account=khach-1"); !strings.Contains(body, "Có 1 thanh toán") {
		t.Error(body)
	}
	if code, body := b.post(page+"/export", "account", "khach-1"); code != 200 || !strings.Contains(body, ref) {
		t.Error(code, body)
	}
	if code, _ := b.post(page+"/export", "account", ""); code != 400 {
		t.Error(code)
	}
	if code, body := b.post(page+"/erase", "account", "khach-1", "confirm", "khach-2"); code != 400 || !strings.Contains(body, "không khớp") {
		t.Error(code, body)
	}
	if code, body := b.post(page+"/erase", "account", "khach-1", "confirm", "khach-1"); code != 200 || !strings.Contains(body, "Đã ẩn danh dữ liệu") {
		t.Error(code, body)
	}
	if _, body := b.get("/admin/m/a/payments/" + uid); !strings.Contains(body, "Đã ẩn danh lúc") || strings.Contains(body, "khach-1") {
		t.Error(body)
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE target || detail LIKE '%khach-1%'`); n != 0 {
		t.Error("nhật ký vẫn ghi mã khách đã xoá")
	}
}
