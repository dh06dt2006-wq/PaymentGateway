package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"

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

func TestSavedCard(t *testing.T) {
	e := setup(t)
	m, other := e.merchant("a"), e.merchant("b")
	card := m.saveCard("u1", mock.CardOK)
	pay := func(m *merchant, req, account, card string) (int, map[string]any) {
		return m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":%q,"account_ref":%q,"card_id":%q,"amount":5000,"currency":"VND"}`, req, account, card))
	}
	for range 2 { // lần hai là gửi lại
		if _, out := pay(m, "p1", "u1", card); out["status"] != "paid" {
			t.Error(out)
		}
	}
	if e.mock.Charges != 1 || m.collected("u1") != 5000 {
		t.Error("trừ thẻ", e.mock.Charges, "lần, đã thu", m.collected("u1"))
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
	if code, _ := m.call("POST", "/api/v1/payments", `{"request_id":"autopay:x:1","account_ref":"u1","channel":"main","amount":5000,"currency":"VND"}`); code != 400 {
		t.Error("chiếm được request_id dành riêng", code)
	}
	// Mất phản hồi: giữ chờ, bộ quét tra lại và cộng đúng một lần.
	slow := m.saveCard("u4", mock.CardTimeout)
	if _, out := pay(m, "p4", "u4", slow); out["status"] != "pending" {
		t.Error(out)
	}
	pol := payment.DefaultPollPolicy
	pol.MinAge = 0
	if _, err := e.svc.PollPending(context.Background(), pol); err != nil || m.collected("u4") != 5000 {
		t.Error(err, m.collected("u4"))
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

func TestScheduleAutopay(t *testing.T) {
	e := setup(t)
	m := e.merchant("a")
	e.exec(`UPDATE merchants SET webhook_url='https://x.example/h' WHERE id=$1`, m.id)
	get := func(id string) map[string]any { _, out := m.call("GET", "/api/v1/autopays/"+id, ""); return out }

	ok := m.autopay("s1", "u1", m.saveCard("u1", mock.CardOK), `"type":"schedule","every":"month","amount":20000`)
	e.tick()
	e.tick()
	if m.collected("u1") != 20_000 {
		t.Error("lần đầu", m.collected("u1"))
	}
	e.now(ok)
	e.tick()
	if m.collected("u1") != 40_000 {
		t.Error("kỳ sau", m.collected("u1"))
	}

	// Máy dừng sau khi nhận lượt nhưng trước khi ghi kết quả: chạy lại không trừ thêm.
	e.exec(`UPDATE autopays SET running=true, check_at=now() WHERE uid=$1`, ok)
	charges := e.mock.Charges
	e.tick()
	if e.mock.Charges != charges || m.collected("u1") != 40_000 {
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
	if e.mock.Charges != charges+1 || m.collected("u4") != 0 {
		t.Error("trừ thẻ", e.mock.Charges-charges, "lần khi chưa rõ kết quả")
	}
	pol := payment.DefaultPollPolicy
	pol.MinAge = 0
	if _, err := e.svc.PollPending(context.Background(), pol); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if out := get(lost); m.collected("u4") != 20_000 || out["failures"] != 0.0 {
		t.Error(m.collected("u4"), out)
	}

	for _, bad := range []string{`"type":"schedule","every":"year","amount":20000`, `"type":"schedule","every":"day","amount":1`, `"type":"threshold","every":"day","amount":20000`, `"threshold":1,"every":"day","amount":20000`,
		`"amount":20000`, `"type":"schedule","every":"day","amount":20000,"start_at":"2020-01-01T00:00:00Z"`} {
		if code, out := m.call("POST", "/api/v1/autopays", fmt.Sprintf(`{"request_id":"bad","account_ref":"u1","card_id":%q,%s}`, get(ok)["card_id"], bad)); code != 400 {
			t.Error(bad, code, out)
		}
	}
}
