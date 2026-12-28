package admin

import (
	"context"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

func TestLinkPages(t *testing.T) {
	e := setup(t)
	op := e.login(account.Operator)
	const p = "/admin/m/a/links"
	if code, body := op.post(p, "title", "Cọc", "amount", "abc", "currency", "VND", "days", "7"); code != 400 || !strings.Contains(body, `value="Cọc"`) || !strings.Contains(body, `value="7" selected`) {
		t.Error("nhập sai phải giữ lại chữ đã nhập", code)
	}
	if code, body := op.post(p, "title", "Cọc <áo>", "amount", "250.000", "currency", "VND", "days", "7", "once", "1", "account_ref", "don-9"); code != 200 ||
		!strings.Contains(body, "250.000 VND") || !strings.Contains(body, "<svg") || !strings.Contains(body, "Cọc &lt;áo&gt;") {
		t.Fatal(code, body)
	}
	ls, err := e.svc.ListLinks(e.ctx, e.ids["a"])
	e.must(err)
	if len(ls) != 1 || ls[0].Amount != 250_000 || !ls[0].Once || ls[0].ExpiresAt == nil {
		t.Fatal(ls)
	}
	one := p + "/" + ls[0].UID
	id, err := e.svc.OpenLink(context.Background(), ls[0].UID, 0, "")
	e.must(err)
	if _, body := op.get("/admin/m/a/payments?q=" + ls[0].UID); !strings.Contains(body, id) {
		t.Error("tìm theo mã link")
	}
	if _, body := op.get("/admin/m/a/payments/" + id); !strings.Contains(body, one) {
		t.Error("thanh toán phải dẫn về link")
	}
	if _, body := op.post(one, "on", "0"); !strings.Contains(body, "không còn nhận thanh toán") {
		t.Error("tắt link")
	}
	if code, _ := e.login("").get("/admin/m/b/links/" + ls[0].UID); code != 404 {
		t.Error("xem được link của merchant khác", code)
	}
	if _, err := e.svc.GetLink(e.ctx, e.ids["b"], ls[0].UID); !payment.IsCode(err, payment.CodeNotFound) {
		t.Error(err)
	}
}

func TestEmbedSwitch(t *testing.T) {
	e := setup(t)
	root := e.login("")
	e.login(account.Admin) // người nhận email
	const p = "/admin/m/a/integration"
	if code, body := root.post(p+"/embed", "on", "1"); code != 400 || !strings.Contains(body, "tên miền") {
		t.Error("chưa khai tên miền thì chưa cho nhúng", code)
	}
	root.post(p+"/origins", "origins", "https://shop.example")
	if _, body := root.post(p+"/embed", "on", "1"); !strings.Contains(body, "Đang cho nhúng") {
		t.Error("bật nhúng")
	}
	var n int
	e.must(e.db.QueryRow(e.ctx, `SELECT count(*) FROM mails WHERE subject LIKE '%nhúng%' OR body LIKE '%nhúng%'`).Scan(&n))
	if n == 0 {
		t.Error("đổi quyền nhúng phải báo email")
	}
}
