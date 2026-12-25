package admin

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
)

func TestLedgerPage(t *testing.T) {
	e := setup(t)
	const acct, q = "=cmd()", "?account=%3Dcmd%28%29" // tài khoản dùng trong topup()
	for _, m := range []string{"a", "b"} {
		e.pay(m, e.topup(m, "nap-"+m, 100_000), 100_000, "VND")
	}
	_, _, err := e.svc.DebitWallet(e.ctx, e.keys["a"], acct, payment.DebitRequest{RequestID: "mua-1", Amount: 30_000, Currency: "VND", Description: "<b>don 7</b>"})
	e.must(err)
	_, _, err = e.svc.RefundDebit(e.ctx, e.keys["a"], acct, payment.RefundRequest{RequestID: "hoan-1", DebitRequestID: "mua-1", Amount: 10_000})
	e.must(err)

	b := e.login(account.Viewer)
	const p = "/admin/m/a/ledger"
	code, body := b.get(p + q)
	for _, want := range []string{"<strong>80.000 VND</strong>", "nap-a", "&#43;100.000 VND", "mua-1", "-30.000 VND", "đã hoàn 10.000 VND", "&lt;b&gt;don 7", "hoan-1", "hoàn cho lần trừ mua-1", ">70.000 VND"} {
		if !strings.Contains(strings.ReplaceAll(body, ">+", ">&#43;"), want) {
			t.Errorf("thiếu %q", want)
		}
	}
	if code != 200 || strings.Contains(body, "nap-b") || strings.Index(body, "hoan-1") > strings.Index(body, "nap-a") {
		t.Error("lộ merchant khác hoặc sai thứ tự", code, body)
	}
	if code, _ := b.get("/admin/m/b/ledger"); code != 404 {
		t.Error("xem được merchant khác", code)
	}
	for typ, want := range map[string]string{"topup": "nap-a", "debit": "mua-1", "refund": "hoan-1"} {
		if _, body := b.get(p + "?type=" + typ); strings.Count(body, "<tr>") != 2 || !strings.Contains(body, want) {
			t.Error("lọc", typ, body)
		}
	}
	if _, body := b.get(p + "?to=2020-01-01"); !strings.Contains(body, "Không có thay đổi") {
		t.Error("lọc ngày")
	}
	if code, _ := b.get(p + "?from=xx"); code != 400 {
		t.Error("ngày sai", code)
	}
	if _, body := b.get(p + "?account=khong-co"); !strings.Contains(body, "chưa từng có số dư") {
		t.Error(body)
	}

	// Phân trang: 53 dòng, mỗi dòng hiện đúng một lần, giữ nguyên bộ lọc.
	for i := range 50 {
		_, _, err := e.svc.DebitWallet(e.ctx, e.keys["a"], acct, payment.DebitRequest{RequestID: fmt.Sprintf("x-%02d;", i), Amount: 1, Currency: "VND"})
		e.must(err)
	}
	_, one := b.get(p + q)
	_, rest, _ := strings.Cut(one, `Về trang đầu`)
	if rest != "" {
		t.Error("trang đầu không cần nút về trang đầu")
	}
	_, link, ok := strings.Cut(one, `<p class="pager"><a href="`)
	link, _, _ = strings.Cut(link, `"`)
	if !ok || !strings.Contains(link, "account=") {
		t.Fatal("thiếu trang sau", link)
	}
	_, two := b.get(strings.ReplaceAll(link, "&amp;", "&"))
	if strings.Count(one, "<tr>") != 51 || strings.Count(two, "<tr>") != 4 || strings.Contains(two, "Trang sau") {
		t.Error("phân trang", strings.Count(one, "<tr>"), strings.Count(two, "<tr>"))
	}
	for i := range 50 {
		if n := strings.Count(one+two, fmt.Sprintf("x-%02d;", i)); n != 1 {
			t.Error("dòng", i, "hiện", n, "lần")
		}
	}
}
