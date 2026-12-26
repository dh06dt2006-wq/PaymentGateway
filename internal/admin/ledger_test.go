package admin

import (
	"encoding/csv"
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

func TestAdminRefund(t *testing.T) {
	e := setup(t)
	const acct = "=cmd()"
	e.db.Exec(e.ctx, `UPDATE merchants SET webhook_url='https://x.example/h'`)
	e.pay("a", e.topup("a", "nap", 100_000), 100_000, "VND")
	_, _, err := e.svc.DebitWallet(e.ctx, e.keys["a"], acct, payment.DebitRequest{RequestID: "mua-1", Amount: 30_000, Currency: "VND"})
	e.must(err)
	entries, err := e.svc.ListLedger(e.ctx, e.ids["a"], payment.LedgerFilter{Type: payment.EntryDebit, Limit: 1})
	e.must(err)
	p := fmt.Sprintf("/admin/m/a/debits/%d/refund", entries[0].DebitID)
	balance := func(want int64) {
		t.Helper()
		bs, err := e.svc.Balances(e.ctx, e.ids["a"], acct)
		e.must(err)
		if bs[0].Balance != want {
			t.Errorf("số dư %d, muốn %d", bs[0].Balance, want)
		}
	}

	for _, role := range []account.Role{account.Viewer, account.Operator} {
		v := e.login(role)
		if _, body := v.get("/admin/m/a/ledger"); strings.Contains(body, p) {
			t.Error(role, "thấy nút hoàn")
		}
		if code, _ := v.get(p); code != 403 {
			t.Error(role, code)
		}
		if code, _ := v.post(p, "request_id", "r0", "amount", "1", "reason", "x"); code != 403 {
			t.Error(role, code)
		}
	}
	b := e.login(account.Admin)
	if _, body := b.get("/admin/m/a/ledger"); !strings.Contains(body, p) {
		t.Error("thiếu nút hoàn")
	}
	if code, body := b.get(p); code != 200 || !strings.Contains(body, `name="amount" value="30000"`) {
		t.Error(code, body)
	}
	for name, c := range map[string][2]string{"thiếu lý do": {"1000", "  "}, "quá số còn lại": {"30001", "vi-sao"}, "không phải số": {"abc", "vi-sao"}, "số âm": {"-5", "vi-sao"}} {
		if code, body := b.post(p, "request_id", "r0", "amount", c[0], "reason", c[1]); code != 400 || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `value="`+c[0]+`"`) {
			t.Error(name, code, body)
		}
	}
	balance(70_000)
	for range 2 { // bấm gửi hai lần
		if code, body := b.post(p, "request_id", "r1", "amount", "10000", "reason", "khach doi goi"); code != 200 || !strings.Contains(body, "Đã hoàn vào số dư") || !strings.Contains(body, "khach doi goi") {
			t.Error(code, body)
		}
	}
	balance(80_000)
	if _, body := b.get("/admin/m/a/audit"); strings.Count(body, "khach doi goi") != 1 || !strings.Contains(body, "Hoàn lại lần trừ") {
		t.Error("nhật ký", body)
	}
	var n int
	e.must(e.db.QueryRow(e.ctx, `SELECT count(*) FROM outbox WHERE type='debit.refunded' AND payload LIKE '%"debit_request_id":"mua-1"%'`).Scan(&n))
	if n != 1 {
		t.Error("webhook", n)
	}
	b.post(p, "request_id", "r2", "amount", "20000", "reason", "hoan het")
	balance(100_000)
	if _, body := b.get("/admin/m/a/ledger"); strings.Contains(body, p) {
		t.Error("còn nút hoàn dù đã hoàn hết")
	}
	if _, body := b.get(p); !strings.Contains(body, "đã được hoàn hết") || strings.Contains(body, "Hoàn vào số dư</button>") {
		t.Error(body)
	}
	owner := e.login("") // quản trị nền tảng vào được cả hai merchant
	other := strings.Replace(p, "/m/a/", "/m/b/", 1)
	if code, _ := owner.post(other, "request_id", "r3", "amount", "1", "reason", "x"); code != 404 {
		t.Error("hoàn được lần trừ của merchant khác", code)
	}
}

func TestLedgerCSV(t *testing.T) {
	e := setup(t)
	const acct = "=cmd()"
	for _, m := range []string{"a", "b"} {
		e.pay(m, e.topup(m, "nap-"+m, 100_000), 100_000, "VND")
	}
	_, _, err := e.svc.DebitWallet(e.ctx, e.keys["a"], acct, payment.DebitRequest{RequestID: "-mua,1", Amount: 30_000, Currency: "VND", Description: "@SUM(\"x\")"})
	e.must(err)
	_, _, err = e.svc.RefundDebit(e.ctx, e.keys["a"], acct, payment.RefundRequest{RequestID: "hoan-1", DebitRequestID: "-mua,1", Amount: 10_000})
	e.must(err)
	b := e.login(account.Viewer)
	const p = "/admin/m/a/ledger.csv"
	read := func(path string) [][]string {
		t.Helper()
		code, body := b.get(path)
		body, bom := strings.CutPrefix(body, "\ufeff")
		rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
		if code != 200 || !bom || err != nil {
			t.Fatal(code, bom, err, body)
		}
		return rows[1:]
	}
	rows := read(p)
	if len(rows) != 3 {
		t.Fatal(rows)
	}
	for i, want := range []string{
		"'=cmd()|refund|false|10000|80000|VND|hoan-1||'-mua,1||",
		"'=cmd()|debit|false|-30000|70000|VND|'-mua,1|||10000|'@SUM(\"x\")",
		"'=cmd()|topup|false|100000|100000|VND|nap-a|" + rows[2][8] + "|||",
	} {
		if got := strings.Join(rows[i][1:], "|"); got != want || !strings.HasSuffix(rows[i][0], "+07:00") {
			t.Errorf("dòng %d: %s, muốn %s", i, got, want)
		}
	}
	if rows[2][8] == "" {
		t.Error("thiếu mã giao dịch")
	}
	if _, body := b.get("/admin/m/a/ledger?type=debit"); !strings.Contains(body, "/ledger.csv?type=debit\"") {
		t.Error("link xuất không giữ bộ lọc")
	}
	if rows := read(p + "?type=debit&account=%3Dcmd%28%29"); len(rows) != 1 || rows[0][2] != "debit" {
		t.Error(rows)
	}
	if rows := read(p + "?account=khac"); len(rows) != 0 {
		t.Error(rows)
	}
	if code, _ := b.get(p + "?from=xx"); code != 400 {
		t.Error("ngày sai", code)
	}
	if code, _ := b.get("/admin/m/b/ledger.csv"); code != 404 {
		t.Error("xuất được của merchant khác", code)
	}

	// Nhiều hơn hai lô: đủ dòng, không trùng.
	_, err = e.db.Exec(e.ctx, `WITH d AS (INSERT INTO wallet_debits (merchant_id, api_key_id, request_id, account_ref, currency, amount)
			SELECT $1, $2, 'lo-' || i, $3, 'VND', 1 FROM generate_series(1,2500) i RETURNING id)
		INSERT INTO ledger_entries (merchant_id, wallet_id, debit_id, amount, balance_after)
			SELECT $1, w.id, d.id, -1, 0 FROM d, wallets w WHERE w.merchant_id=$1 AND w.account_ref=$3`, e.ids["a"], e.keys["a"].APIKeyID, acct)
	e.must(err)
	seen := map[string]bool{}
	for _, r := range read(p) {
		seen[r[7]] = true
	}
	if n := len(read(p)); n != 2503 || len(seen) != 2503 {
		t.Error("số dòng", n, "không trùng", len(seen))
	}
}
