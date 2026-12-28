package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// saveCard đi hết luồng lưu thẻ trên trang của cổng.
func (m *merchant) saveCard(account, method string) string {
	m.Helper()
	code, out := m.call("POST", "/api/v1/cards", fmt.Sprintf(`{"account_ref":%q,"channel":"main"}`, account))
	if code != 201 || out["status"] != "pending" {
		m.Fatal(code, out)
	}
	res, err := http.PostForm(out["setup_url"].(string), url.Values{"method": {method}})
	if err != nil {
		m.Fatal(err)
	}
	res.Body.Close()
	id := out["id"].(string)
	if _, k := m.call("GET", "/api/v1/cards/"+id, ""); k["status"] != "active" || k["last4"] == "" || k["setup_url"] != nil {
		m.Fatal(k)
	}
	return id
}

func (m *merchant) autopay(req, account, card, rest string) string {
	m.Helper()
	code, out := m.call("POST", "/api/v1/autopays", fmt.Sprintf(`{"request_id":%q,"account_ref":%q,"card_id":%q,%s}`, req, account, card, rest))
	if code != 201 {
		m.Fatal(code, out)
	}
	return out["id"].(string)
}

func (m *merchant) debit(req, account string, amount int64) (int, map[string]any) {
	m.Helper()
	return m.call("POST", "/api/v1/wallets/"+account+"/debits", fmt.Sprintf(`{"request_id":%q,"amount":%d,"currency":"VND"}`, req, amount))
}

func (m *merchant) balance(account string) (b int64) {
	m.Helper()
	m.scan(&b, `SELECT coalesce(sum(balance),0)::bigint FROM wallets WHERE merchant_id=$1 AND account_ref=$2`, m.id, account)
	var l int64
	m.scan(&l, `SELECT coalesce(sum(l.amount),0)::bigint FROM ledger_entries l JOIN wallets w ON w.id=l.wallet_id WHERE w.merchant_id=$1 AND w.account_ref=$2`, m.id, account)
	if l != b {
		m.Errorf("sổ cái %d khác số dư %d", l, b)
	}
	return b
}

func (e *env) scan(dst any, sql string, args ...any) {
	e.Helper()
	if err := e.db.QueryRow(store.System(context.Background()), sql, args...).Scan(dst); err != nil {
		e.Fatal(err)
	}
}

func (e *env) exec(sql string, args ...any) {
	e.Helper()
	if _, err := e.db.Exec(store.System(context.Background()), sql, args...); err != nil {
		e.Fatal(err)
	}
}

// tick chạy nhiều lượt cùng lúc như khi có nhiều máy chủ.
func (e *env) tick() {
	e.Helper()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := e.svc.RunAutopays(context.Background()); err != nil {
				e.Error(err)
			}
		})
	}
	wg.Wait()
}

func (e *env) now(uid string) { // giả lập thời gian trôi qua
	e.Helper()
	e.exec(`UPDATE autopays SET next_run_at=now(), check_at=now() WHERE uid=$1`, uid)
}

func TestDebit(t *testing.T) {
	e := setup(t)
	m, other := e.merchant("a"), e.merchant("b")
	card := m.saveCard("u1", mock.CardOK)
	if code, out := m.call("POST", "/api/v1/topups", fmt.Sprintf(`{"request_id":"t1","account_ref":"u1","card_id":%q,"amount":100000}`, card)); code != 201 || out["status"] != "paid" {
		t.Fatal(code, out)
	}
	if code, out := m.debit("d1", "u1", 30_000); code != 201 || out["balance_after"] != 70000.0 {
		t.Error(code, out)
	}
	if code, out := m.debit("d1", "u1", 30_000); code != 200 || out["balance_after"] != 70000.0 {
		t.Error("gửi lại", code, out)
	}
	if code, _ := m.debit("d1", "u1", 1); code != 409 {
		t.Error("cùng mã khác nội dung", code)
	}
	if code, out := m.debit("d2", "u1", 70_001); code != 409 || !strings.Contains(fmt.Sprint(out), "insufficient_balance") {
		t.Error("quá số dư", code, out)
	}
	if code, _ := other.debit("d3", "u1", 1); code != 409 {
		t.Error("trừ được ví của merchant khác", code)
	}
	if code, _ := m.debit("d4", "u1", -5); code != 400 {
		t.Error("số âm", code)
	}
	// 20 yêu cầu đồng thời, mỗi yêu cầu 10.000, chỉ đủ tiền cho 7.
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() { m.debit(fmt.Sprint("c", i), "u1", 10_000) })
	}
	wg.Wait()
	if b := m.balance("u1"); b != 0 {
		t.Error("số dư", b)
	}
	var n int
	if m.scan(&n, `SELECT count(*) FROM wallet_debits`); n != 8 {
		t.Error("số lần trừ", n)
	}
}

func TestRefundDebit(t *testing.T) {
	e := setup(t)
	m, other := e.merchant("a"), e.merchant("b")
	for _, c := range []*merchant{m, other} {
		if code, out := c.call("POST", "/api/v1/topups", fmt.Sprintf(`{"request_id":"t1","account_ref":"u1","card_id":%q,"amount":100000}`, c.saveCard("u1", mock.CardOK))); code != 201 || out["status"] != "paid" {
			t.Fatal(code, out)
		}
	}
	refund := func(c *merchant, account, req, debit string, amount int64) (int, string) {
		code, out := c.call("POST", "/api/v1/wallets/"+account+"/refunds", fmt.Sprintf(`{"request_id":%q,"debit_request_id":%q,"amount":%d}`, req, debit, amount))
		return code, fmt.Sprint(out)
	}
	m.debit("d1", "u1", 60_000)
	m.debit("d2", "u1", 10_000)
	if code, out := refund(m, "u1", "r1", "d1", 20_000); code != 201 || !strings.Contains(out, "balance_after:50000") || !strings.Contains(out, "refunded_amount:20000") {
		t.Error("hoàn một phần", code, out)
	}
	if code, out := refund(m, "u1", "r1", "d1", 20_000); code != 200 || !strings.Contains(out, "balance_after:50000") {
		t.Error("gửi lại", code, out)
	}
	for _, c := range []struct {
		name                string
		m                   *merchant
		account, req, debit string
		amount              int64
		code                int
		want                string
	}{
		{"cùng mã khác số tiền", m, "u1", "r1", "d1", 1, 409, "conflict"},
		{"cùng mã khác lần trừ", m, "u1", "r1", "d2", 10_000, 409, "conflict"},
		{"quá số còn lại", m, "u1", "r2", "d1", 40_001, 409, "refund_exceeds_debit"},
		{"lần trừ không có", m, "u1", "r2", "xx", 1, 404, "not_found"},
		{"tài khoản khác", m, "u2", "r2", "d1", 1, 404, "not_found"},
		{"merchant khác", other, "u1", "r2", "d1", 1, 404, "not_found"},
		{"số âm", m, "u1", "r2", "d1", -1, 400, ""},
		{"thiếu số tiền", m, "u1", "r2", "d1", 0, 400, ""},
	} {
		if code, out := refund(c.m, c.account, c.req, c.debit, c.amount); code != c.code || !strings.Contains(out, c.want) {
			t.Error(c.name, code, out)
		}
	}
	// 20 yêu cầu đồng thời, mỗi yêu cầu hai lần, chỉ còn hoàn được 4 lần 10.000.
	var wg sync.WaitGroup
	for i := range 20 {
		for range 2 {
			wg.Go(func() { refund(m, "u1", fmt.Sprint("c", i), "d1", 10_000) })
		}
	}
	wg.Wait()
	if b := m.balance("u1"); b != 90_000 {
		t.Error("số dư", b)
	}
	if code, out := m.debit("d1", "u1", 60_000); code != 200 || out["refunded_amount"] != 60000.0 {
		t.Error("lần trừ phải cho biết đã hoàn hết", code, out)
	}
	if b := other.balance("u1"); b != 100_000 {
		t.Error("đụng ví merchant khác", b)
	}
}

func TestSavedCard(t *testing.T) {
	e := setup(t)
	m, other := e.merchant("a"), e.merchant("b")
	card := m.saveCard("u1", mock.CardOK)
	pay := func(m *merchant, req, account, card string) (int, map[string]any) {
		return m.call("POST", "/api/v1/topups", fmt.Sprintf(`{"request_id":%q,"account_ref":%q,"card_id":%q,"amount":5000}`, req, account, card))
	}
	for range 2 { // lần hai là gửi lại
		if _, out := pay(m, "p1", "u1", card); out["status"] != "paid" || out["card_id"] != card {
			t.Error(out)
		}
	}
	if e.mock.Charges != 1 || m.balance("u1") != 5000 {
		t.Error("trừ thẻ", e.mock.Charges, "lần, số dư", m.balance("u1"))
	}
	if code, _ := pay(m, "p2", "u2", card); code != 404 {
		t.Error("dùng thẻ của tài khoản khác", code)
	}
	if code, _ := pay(other, "p2", "u1", card); code != 404 {
		t.Error("dùng thẻ của merchant khác", code)
	}
	if code, _ := other.call("DELETE", "/api/v1/cards/"+card, ""); code != 404 {
		t.Error("gỡ thẻ của merchant khác", code)
	}
	if _, out := pay(m, "p3", "u3", m.saveCard("u3", mock.CardDecline)); out["status"] != "failed" || out["failure_reason"] != "provider:insufficient_funds" {
		t.Error(out)
	}
	if code, _ := m.call("POST", "/api/v1/topups", `{"request_id":"autopay:x:1","account_ref":"u1","channel":"main","amount":5000}`); code != 400 {
		t.Error("chiếm được request_id dành riêng", code)
	}
	// Mất phản hồi: giữ chờ, bộ quét tra lại và cộng đúng một lần.
	slow := m.saveCard("u4", mock.CardTimeout)
	if _, out := pay(m, "p4", "u4", slow); out["status"] != "pending" {
		t.Error(out)
	}
	pol := payment.DefaultPollPolicy
	pol.MinAge = 0
	if _, err := e.svc.PollPending(context.Background(), pol); err != nil || m.balance("u4") != 5000 {
		t.Error(err, m.balance("u4"))
	}
	// Gỡ thẻ: không dùng được nữa, lịch bị huỷ, phía cổng cũng gỡ.
	rule := m.autopay("a1", "u1", card, `"type":"schedule","every":"day","amount":5000`)
	if code, _ := m.call("DELETE", "/api/v1/cards/"+card, ""); code != 200 {
		t.Error(code)
	}
	if code, _ := pay(m, "p5", "u1", card); code != 400 {
		t.Error("dùng được thẻ đã gỡ", code)
	}
	if _, out := m.call("GET", "/api/v1/autopays/"+rule, ""); out["status"] != "cancelled" {
		t.Error(out)
	}
	if len(e.mock.Removed) != 1 || e.mock.Removed[0] != "CUS-"+card {
		t.Error("phía cổng chưa gỡ thẻ", e.mock.Removed)
	}
	// Mất webhook: trang quay về tự hỏi cổng.
	_, out := m.call("POST", "/api/v1/cards", `{"account_ref":"u9","channel":"main"}`)
	id := out["id"].(string)
	e.mock.SaveCard(id, mock.CardOK)
	res, err := http.Get(e.url + "/return/card/" + id)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if _, k := m.call("GET", "/api/v1/cards/"+id, ""); k["status"] != "active" {
		t.Error(k)
	}
}

func TestThresholdAutopay(t *testing.T) {
	e := setup(t)
	m := e.merchant("a")
	card := m.saveCard("u1", mock.CardOK)
	const rule = `"type":"threshold","threshold":50000,"amount":100000,"max_per_day":2`
	id := m.autopay("a1", "u1", card, rule)
	if code, out := m.call("POST", "/api/v1/autopays", fmt.Sprintf(`{"request_id":"a1","account_ref":"u1","card_id":%q,%s}`, card, rule)); code != 200 || out["id"] != id {
		t.Error("gửi lại tạo lịch mới", code, out)
	}
	if code, _ := m.call("POST", "/api/v1/autopays", fmt.Sprintf(`{"request_id":"a2","account_ref":"u1","card_id":%q,%s}`, card, rule)); code != 400 {
		t.Error("cho hai quy tắc ngưỡng trên một ví", code)
	}
	step := func(name string, debit, balance int64, charges int) {
		t.Helper()
		if debit > 0 {
			if code, out := m.debit(name, "u1", debit); code != 201 {
				t.Fatal(name, code, out)
			}
		}
		e.tick()
		e.tick()
		if b := m.balance("u1"); b != balance || e.mock.Charges != charges {
			t.Errorf("%s: số dư %d (muốn %d), trừ thẻ %d lần (muốn %d)", name, b, balance, e.mock.Charges, charges)
		}
	}
	step("ví trống", 0, 100_000, 1)
	step("đúng bằng ngưỡng", 50_000, 50_000, 1)
	step("dưới ngưỡng", 1, 149_999, 2)
	step("hết lượt trong ngày", 149_999, 0, 2)
	e.exec(`UPDATE transactions SET created_at = created_at - interval '25 hours'`)
	if err := e.svc.SetMerchantEnabled(store.System(context.Background()), audit.CLI, m.id, false); err != nil {
		t.Fatal(err)
	}
	step("merchant bị khoá", 0, 0, 2)
	if err := e.svc.SetMerchantEnabled(store.System(context.Background()), audit.CLI, m.id, true); err != nil {
		t.Fatal(err)
	}
	m.call("POST", "/api/v1/autopays/"+id+"/pause", "")
	step("tạm dừng", 0, 0, 2)
	m.call("POST", "/api/v1/autopays/"+id+"/resume", "")
	step("chạy tiếp", 0, 100_000, 3)
}

func TestScheduleAutopay(t *testing.T) {
	e := setup(t)
	m := e.merchant("a")
	e.exec(`UPDATE merchants SET webhook_url='https://x.example/h' WHERE id=$1`, m.id)
	get := func(id string) map[string]any { _, out := m.call("GET", "/api/v1/autopays/"+id, ""); return out }

	ok := m.autopay("s1", "u1", m.saveCard("u1", mock.CardOK), `"type":"schedule","every":"month","amount":20000`)
	e.tick()
	e.tick()
	if m.balance("u1") != 20_000 {
		t.Error("lần đầu", m.balance("u1"))
	}
	e.now(ok)
	e.tick()
	if m.balance("u1") != 40_000 {
		t.Error("kỳ sau", m.balance("u1"))
	}

	// Máy dừng sau khi nhận lượt nhưng trước khi ghi kết quả: chạy lại không trừ thêm.
	e.exec(`UPDATE autopays SET running=true, check_at=now() WHERE uid=$1`, ok)
	charges := e.mock.Charges
	e.tick()
	if e.mock.Charges != charges || m.balance("u1") != 40_000 {
		t.Error("chạy lại đã trừ thêm", e.mock.Charges-charges)
	}

	// Không đủ tiền: thử lại sau 24 giờ, quá ba lần thì dừng và báo merchant.
	poor := m.autopay("s2", "u2", m.saveCard("u2", mock.CardDecline), `"type":"schedule","every":"month","amount":20000`)
	for i := 1; i <= 3; i++ {
		charges = e.mock.Charges
		e.tick()
		e.tick()
		if out := get(poor); e.mock.Charges != charges+1 || out["failures"] != float64(i) || (out["status"] == "paused") != (i == 3) {
			t.Errorf("lần %d: %v", i, out)
		}
		e.now(poor)
	}
	e.tick()
	if e.mock.Charges != charges+1 {
		t.Error("vẫn trừ thẻ sau khi tạm dừng")
	}
	var n int
	if m.scan(&n, `SELECT count(*) FROM outbox WHERE type='autopay.paused' AND payload LIKE '%insufficient_funds%'`); n != 1 {
		t.Error("webhook tạm dừng:", n)
	}

	expired := m.autopay("s3", "u3", m.saveCard("u3", mock.CardExpired), `"type":"schedule","every":"day","amount":20000`)
	e.tick()
	if out := get(expired); out["status"] != "paused" || out["paused_reason"] != "expired_card" {
		t.Error("thẻ hết hạn phải dừng ngay", out)
	}

	// Mất phản hồi: không được bắt đầu lượt khác khi chưa rõ kết quả.
	lost := m.autopay("s4", "u4", m.saveCard("u4", mock.CardTimeout), `"type":"schedule","every":"day","amount":20000`)
	charges = e.mock.Charges
	for range 3 {
		e.tick()
		e.now(lost)
	}
	if e.mock.Charges != charges+1 || m.balance("u4") != 0 {
		t.Error("trừ thẻ", e.mock.Charges-charges, "lần khi chưa rõ kết quả")
	}
	pol := payment.DefaultPollPolicy
	pol.MinAge = 0
	if _, err := e.svc.PollPending(context.Background(), pol); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if out := get(lost); m.balance("u4") != 20_000 || out["failures"] != 0.0 {
		t.Error(m.balance("u4"), out)
	}

	for _, bad := range []string{`"type":"schedule","every":"year","amount":20000`, `"type":"schedule","every":"day","amount":1`, `"type":"threshold","amount":20000`,
		`"type":"threshold","threshold":1,"amount":20000,"max_per_day":99`, `"type":"schedule","every":"day","amount":20000,"start_at":"2020-01-01T00:00:00Z"`} {
		if code, out := m.call("POST", "/api/v1/autopays", fmt.Sprintf(`{"request_id":"bad","account_ref":"u1","card_id":%q,%s}`, get(ok)["card_id"], bad)); code != 400 {
			t.Error(bad, code, out)
		}
	}
}
