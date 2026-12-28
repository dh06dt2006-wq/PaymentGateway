package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// bridge là merchant ở chế độ mặc định: không giữ số dư. Có hai kênh main và alt.
func bridge(t *testing.T) *merchant {
	t.Helper()
	m := setup(t).merchant("a")
	ctx := store.System(context.Background())
	for _, err := range []error{
		m.svc.SetWallet(ctx, audit.CLI, m.id, false),
		m.svc.SetReturnOrigins(ctx, audit.CLI, m.id, []string{"https://shop.example"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.svc.CreateChannel(ctx, audit.CLI, m.id, payment.NewChannel{Code: "alt", Provider: "mock", Currency: "VND",
		MinAmount: 1000, MaxAmount: 1_000_000, Config: map[string]string{"secret": hookSecret + "a"}}); err != nil {
		t.Fatal(err)
	}
	m.exec(`UPDATE merchants SET webhook_url='https://shop.example/hook' WHERE id=$1`, m.id)
	return m
}

func (m *merchant) rule(c payment.CreditConfig) {
	m.Helper()
	if err := m.svc.SetCreditRule(store.System(context.Background()), audit.CLI, m.id, "VND", "xu", c); err != nil {
		m.Fatal(err)
	}
}

func (m *merchant) order(req string, amount int64, rest string) map[string]any {
	m.Helper()
	code, out := m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":%q,"amount":%d,"currency":"VND"%s}`, req, amount, rest))
	if code != 201 {
		m.Fatal(code, out)
	}
	return out
}

var noFollow = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// choose bấm một cách thanh toán trên trang của khách, trả mã trạng thái và nơi được chuyển tới.
func (m *merchant) choose(id, channel string) (int, string) {
	m.Helper()
	res, err := noFollow.PostForm(m.url+"/pay/"+id, url.Values{"channel": {channel}})
	if err != nil {
		m.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode, res.Header.Get("Location")
}

func (m *merchant) attempt(id, channel string) string {
	m.Helper()
	code, to := m.choose(id, channel)
	if code != 303 || !strings.Contains(to, "/mock/pay/") {
		m.Fatal(code, to)
	}
	u, _ := url.Parse(to)
	return u.Path[strings.LastIndex(u.Path, "/")+1:]
}

func (m *merchant) payment(id string) map[string]any {
	m.Helper()
	code, out := m.call("GET", "/api/v1/payments/"+id, "")
	if code != 200 {
		m.Fatal(code, out)
	}
	return out
}

func (e *env) page(path string) (int, string, http.Header) {
	e.Helper()
	res, err := noFollow.Get(e.url + path)
	if err != nil {
		e.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

// events trả các webhook đã xếp hàng, theo thứ tự.
func (m *merchant) events() (types []string, last payment.PaymentView) {
	m.Helper()
	rows, err := m.db.Query(store.System(context.Background()), `SELECT type, payload FROM outbox WHERE merchant_id=$1 ORDER BY id`, m.id)
	if err != nil {
		m.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var typ, body string
		if err := rows.Scan(&typ, &body); err != nil {
			m.Fatal(err)
		}
		var e struct{ Data payment.PaymentView }
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			m.Fatal(err)
		}
		types, last = append(types, typ), e.Data
	}
	return types, last
}

func (m *merchant) wantEvents(want ...string) payment.PaymentView {
	m.Helper()
	got, last := m.events()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		m.Errorf("webhook %v, muốn %v", got, want)
	}
	return last
}

func (m *merchant) noWallet() {
	m.Helper()
	var n int
	m.scan(&n, `SELECT (SELECT count(*) FROM wallets) + (SELECT count(*) FROM ledger_entries)`)
	if n != 0 {
		m.Error("thanh toán đơn hàng không được tạo ví hay dòng sổ cái")
	}
}

// P1: trả tiền một đơn không sinh ví nào, credit khoá đúng lúc tạo.
func TestPaymentWithCredit(t *testing.T) {
	m := bridge(t)
	m.rule(payment.CreditConfig{PerAmount: 1000, Credits: 10, Bonuses: []payment.CreditBonus{{MinAmount: 100_000, Percent: 10}}})
	if code, out := m.call("POST", "/api/v1/credit_quotes", `{"amount":100000,"currency":"VND"}`); code != 200 || out["credit"].(map[string]any)["amount"] != 1100.0 {
		t.Fatal(code, out)
	}
	p := m.order("don-1", 100_000, `,"return_url":"https://shop.example/xong?a=1","credit":{},"account_ref":"u1"`)
	id := p["id"].(string)
	if p["status"] != "pending" || p["checkout_url"] != m.url+"/pay/"+id {
		t.Fatal(p)
	}
	m.rule(payment.CreditConfig{PerAmount: 1000, Credits: 1}) // đổi quy tắc sau khi tạo: không ảnh hưởng

	code, body, h := m.page("/pay/" + id)
	for _, want := range []string{"100.000 VND", "Nhận 1100 xu", `value="main"`, `value="alt"`} {
		if !strings.Contains(body, want) {
			t.Errorf("trang thiếu %q", want)
		}
	}
	if code != 200 || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") || h.Get("Referrer-Policy") != "no-referrer" {
		t.Error(code, h)
	}
	ref := m.attempt(id, "main")
	if again := m.attempt(id, "main"); again != ref {
		t.Error("bấm lại phải dùng tiếp lần thử cũ")
	}
	if _, _, h := m.page("/return/" + ref); h.Get("Location") != "/pay/"+id+"?wait=1" {
		t.Error("chưa trả:", h.Get("Location"))
	}
	if _, body, h := m.page("/pay/" + id + "?wait=1"); !strings.Contains(body, "Đang chờ xác nhận") || !strings.Contains(h.Get("Refresh"), "/return/"+ref) {
		t.Error("trang chờ", h.Get("Refresh"))
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { m.pay(ref, gateway.StatusPaid, 100_000) })
	}
	wg.Wait()
	ev := m.wantEvents("payment.paid")
	if ev.ID != id || ev.Credit == nil || ev.Credit.Amount != 1100 || *ev.PaidAmount != 100_000 || ev.TransactionRef != ref || ev.CheckoutURL != "" {
		t.Errorf("%+v", ev)
	}
	m.noWallet()
	if _, _, h := m.page("/return/" + ref); h.Get("Location") != "https://shop.example/xong?a=1&payment_id="+id+"&status=paid" {
		t.Error(h.Get("Location"))
	}
	if code, to := m.choose(id, "main"); code != 303 || to != "/pay/"+id {
		t.Error("đã trả thì không mở cổng nữa", code, to)
	}
	if _, body, _ := m.page("/pay/" + id); !strings.Contains(body, "Đã thanh toán") || strings.Contains(body, "<form") {
		t.Error(body)
	}

	unacked := func() int {
		_, out := m.call("GET", "/api/v1/payments?credit_unacked=true", "")
		return len(out["data"].([]any))
	}
	if unacked() != 1 {
		t.Error("phải nằm trong danh sách chưa cộng credit")
	}
	for range 2 {
		if code, out := m.call("POST", "/api/v1/payments/"+id+"/credit_ack", ""); code != 200 || out["credit_acked_at"] == nil {
			t.Error(code, out)
		}
	}
	if unacked() != 0 {
		t.Error("đã báo cộng rồi")
	}
}

func TestPaymentIdempotencyAndValidation(t *testing.T) {
	m := bridge(t)
	p := m.order("r1", 5000, "")
	if code, out := m.call("POST", "/api/v1/payments", `{"request_id":"r1","amount":5000,"currency":"VND"}`); code != 200 || out["id"] != p["id"] {
		t.Error("gửi lại", code, out)
	}
	if code, _ := m.call("POST", "/api/v1/payments", `{"request_id":"r1","amount":5001,"currency":"VND"}`); code != 409 {
		t.Error("cùng mã khác nội dung", code)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { m.call("POST", "/api/v1/payments", `{"request_id":"cung-luc","amount":5000,"currency":"VND"}`) })
	}
	wg.Wait()
	var n int
	m.scan(&n, `SELECT count(*) FROM payments`)
	if n != 2 {
		t.Error("số thanh toán", n)
	}
	for i, c := range []struct {
		rest string
		code int
	}{
		{`"amount":5000,"currency":"VND","return_url":"https://evil.example/"`, 400},
		{`"amount":5000,"currency":"VND","return_url":"https://shop.example.evil.example/"`, 400},
		{`"amount":5000,"currency":"VND","return_url":"https://shop.example@evil.example/"`, 400},
		{`"amount":5000,"currency":"VND","return_url":"https://shop.example:8443/"`, 400},
		{`"amount":5000,"currency":"VND","return_url":"http://shop.example/"`, 400},
		{`"amount":5000,"currency":"VND","return_url":"https://SHOP.example/a"`, 201},
		{`"amount":0,"currency":"VND"`, 400}, {`"amount":-5,"currency":"VND"`, 400}, {`"amount":5000.5,"currency":"VND"`, 400},
		{`"amount":999,"currency":"VND"`, 400}, {`"amount":5000,"currency":"USD"`, 400}, {`"amount":5000,"currency":""`, 400},
		{`"amount":5000,"currency":"VND","channel":"khong-co"`, 400},
		{`"amount":5000,"currency":"VND","expires_in":10`, 400}, {`"amount":5000,"currency":"VND","expires_in":9223372036854775807`, 400},
		{`"amount":5000,"currency":"VND","credit":{}`, 400}, // chưa đặt quy tắc
		{`"amount":5000,"currency":"VND","credit":{"amount":5}`, 400},
		{`"amount":5000,"currency":"VND","credit":{"amount":5,"unit":"xu"}`, 201}, // merchant tự tính
		{`"amount":5000,"currency":"VND","la":1`, 400},
	} {
		if code, out := m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":"v%d",%s}`, i, c.rest)); code != c.code {
			t.Errorf("%s: %d %v", c.rest, code, out)
		}
	}
	other := m.env.merchant("b")
	if code, _ := other.call("GET", "/api/v1/payments/"+p["id"].(string), ""); code != 404 {
		t.Error("merchant khác đọc được", code)
	}
	if code, _ := m.choose(p["id"].(string), "khong-co"); code != 502 {
		t.Error(code)
	}
	if code, _, _ := m.page("/pay/pay_khongco"); code != 404 {
		t.Error(code)
	}
	for _, o := range []string{"http://shop.example", "shop.example", "https://a.example/duong-dan", "javascript:alert(1)", "https://u@a.example"} {
		if m.svc.SetReturnOrigins(store.System(context.Background()), audit.CLI, m.id, []string{o}) == nil {
			t.Error("phải từ chối", o)
		}
	}
}

// Mặc định dịch vụ không giữ số dư: các API ví phải đóng.
func TestWalletAPIsOffByDefault(t *testing.T) {
	m := bridge(t)
	for path, b := range map[string]string{"/api/v1/topups": body("r1", 5000), "/api/v1/wallets/u/debits": `{}`, "/api/v1/wallets/u/refunds": `{}`} {
		if code, out := m.call("POST", path, b); code != 403 || !strings.Contains(fmt.Sprint(out), "feature_disabled") {
			t.Error(path, code, out)
		}
	}
	if code, _ := m.call("GET", "/api/v1/wallets/u", ""); code != 403 {
		t.Error(code)
	}
}

// Khách thử hai kênh rồi trả cả hai: chỉ báo thành công một lần, khoản thừa báo riêng để hoàn.
func TestPaymentPaidTwice(t *testing.T) {
	m := bridge(t)
	id := m.order("r1", 5000, `,"credit":{"amount":50,"unit":"xu"}`)["id"].(string)
	a := m.attempt(id, "main")
	b := m.attempt(id, "alt")
	if a == b {
		t.Fatal("đổi kênh phải là lần thử khác")
	}
	alt, err := m.svc.GetChannel(store.System(context.Background()), m.id, "alt")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { m.pay(a, gateway.StatusPaid, 5000) })
		wg.Go(func() { m.hook(alt.UID, hookSecret+"a", b, gateway.StatusPaid, 5000) })
	}
	wg.Wait()
	last := m.wantEvents("payment.paid", "payment.duplicate")
	if last.DuplicateAmount != 5000 || last.Credit.Amount != 50 {
		t.Errorf("%+v", last)
	}
	if p := m.payment(id); p["status"] != "paid" || p["duplicate_amount"] != 5000.0 {
		t.Error(p)
	}
	ctx := store.System(context.Background())
	if at, _ := m.svc.PaymentAttention(ctx, m.id); at.Duplicate != 1 {
		t.Error(at)
	}
	if _, err := m.svc.ResolveDuplicate(ctx, audit.CLI, m.id, id); err != nil {
		t.Error(err)
	}
	if at, _ := m.svc.PaymentAttention(ctx, m.id); at.Duplicate != 0 {
		t.Error(at)
	}
	m.noWallet()
}

// Khách trả xong rồi bấm quay lại chọn kênh khác khi webhook chưa tới: không được mở lần trả thứ hai.
func TestSwitchChannelAfterPaying(t *testing.T) {
	m := bridge(t)
	id := m.order("r1", 5000, "")["id"].(string)
	m.mock.SetStatus(m.attempt(id, "main"), gateway.StatusPaid, 5000)
	if code, to := m.choose(id, "alt"); code != 303 || to != "/pay/"+id {
		t.Error(code, to)
	}
	m.wantEvents("payment.paid")
}

func TestPaymentFailRetryExpireLate(t *testing.T) {
	m := bridge(t)
	id := m.order("r1", 5000, "")["id"].(string)
	a := m.attempt(id, "main")
	m.pay(a, gateway.StatusFailed, 5000)
	if p := m.payment(id); p["status"] != "pending" {
		t.Error("một lần thử lỗi chưa phải là thất bại", p)
	}
	if _, body, _ := m.page("/pay/" + id); !strings.Contains(body, "không thành công") || !strings.Contains(body, "<form") {
		t.Error(body)
	}
	b := m.attempt(id, "main")
	m.exec(`UPDATE payments SET expires_at = now() - interval '1 hour'`)
	if _, err := m.svc.ExpirePayments(context.Background()); err != nil || m.payment(id)["status"] != "pending" {
		t.Error("còn lần thử đang chờ thì chưa được đóng", err)
	}
	if code, to := m.choose(id, "main"); code != 303 || to != "/pay/"+id {
		t.Error("quá hạn thì không mở cổng", code, to)
	}
	m.exec(`UPDATE transactions SET status='expired' WHERE ref=$1`, b)
	for range 2 {
		if _, err := m.svc.ExpirePayments(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	m.wantEvents("payment.expired")
	m.pay(b, gateway.StatusPaid, 5000) // cổng báo muộn: tiền đã về nên vẫn phải ghi nhận
	m.wantEvents("payment.expired", "payment.paid")
	m.noWallet()
}

func TestPaymentWrongAmount(t *testing.T) {
	m := bridge(t)
	ctx := store.System(context.Background())
	by := audit.CLI
	m.rule(payment.CreditConfig{PerAmount: 1000, Credits: 10})
	ok := m.order("r1", 100_000, `,"credit":{}`)["id"].(string)
	a := m.attempt(ok, "main")
	m.pay(a, gateway.StatusPaid, 40_000)
	if p := m.payment(ok); p["status"] != "review" {
		t.Error(p)
	}
	if _, body, _ := m.page("/pay/" + ok); !strings.Contains(body, "Đang kiểm tra") || strings.Contains(body, "<form") {
		t.Error(body)
	}
	m.wantEvents("payment.review") // báo để bên bán biết, nhưng chưa phải đã trả
	m.rule(payment.CreditConfig{PerAmount: 1, Credits: 1})
	if err := m.svc.ResolveReview(ctx, by, m.id, a, true, "đồng ý"); err != nil {
		t.Fatal(err)
	}
	if ev := m.wantEvents("payment.review", "payment.paid"); *ev.PaidAmount != 40_000 || ev.Credit.Amount != 400 {
		t.Errorf("credit phải tính lại theo số thực nhận bằng quy tắc đã khoá: %+v %+v", ev, ev.Credit)
	}

	// Credit do merchant tự tính thì không đoán được số mới: bỏ credit, merchant tự quyết theo paid_amount.
	own := m.order("r2", 100_000, `,"credit":{"amount":7,"unit":"xu"}`)["id"].(string)
	b := m.attempt(own, "main")
	m.pay(b, gateway.StatusPaid, 99_000)
	if err := m.svc.ResolveReview(ctx, by, m.id, b, true, "đồng ý"); err != nil {
		t.Fatal(err)
	}
	if p := m.payment(own); p["status"] != "paid" || p["credit"] != nil {
		t.Error(p)
	}
	no := m.order("r3", 100_000, "")["id"].(string)
	c := m.attempt(no, "main")
	m.pay(c, gateway.StatusPaid, 1000)
	if err := m.svc.ResolveReview(ctx, by, m.id, c, false, "không nhận"); err != nil {
		t.Fatal(err)
	}
	if ev := m.wantEvents("payment.review", "payment.paid", "payment.review", "payment.paid", "payment.review", "payment.failed"); ev.Status != "failed" || ev.FailureReason != "rejected" {
		t.Errorf("%+v", ev)
	}
	m.noWallet()
}

func TestPaymentWithSavedCard(t *testing.T) {
	m := bridge(t)
	m.rule(payment.CreditConfig{PerAmount: 1000, Credits: 10})
	card := m.saveCard("u1", mock.CardOK)
	rest := fmt.Sprintf(`,"account_ref":"u1","card_id":%q,"credit":{}`, card)
	p := m.order("r1", 5000, rest)
	if p["status"] != "paid" || p["credit"].(map[string]any)["amount"] != 50.0 || p["checkout_url"] != nil {
		t.Fatal(p)
	}
	if code, again := m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":"r1","amount":5000,"currency":"VND"%s}`, rest)); code != 200 || again["id"] != p["id"] {
		t.Error(code, again)
	}
	if code, _ := m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":"r2","amount":5000,"currency":"VND","account_ref":"u2","card_id":%q}`, card)); code != 404 {
		t.Error("thẻ của khách khác", code)
	}
	if code, _, _ := m.page("/pay/" + p["id"].(string)); code != 404 {
		t.Error("thanh toán bằng thẻ đã lưu không có trang cho khách", code)
	}
	bad := m.saveCard("u1", mock.CardDecline)
	if p := m.order("r3", 5000, fmt.Sprintf(`,"account_ref":"u1","card_id":%q`, bad)); p["status"] != "failed" || p["failure_reason"] == "" {
		t.Error(p)
	}
	// Dừng máy ngay sau khi ghi thanh toán, trước khi trừ thẻ: gửi lại thì trừ, và chỉ một lần.
	raw, _ := json.Marshal(payment.PaymentRequest{RequestID: "r4", Amount: 5000, Currency: "VND", AccountRef: "u1", CardID: card})
	hash := sha256.Sum256(raw)
	m.exec(`INSERT INTO payments (merchant_id, uid, request_id, request_hash, account_ref, amount, currency, card_id, channel, expires_at)
		SELECT merchant_id, 'pay_x', 'r4', $1, account_ref, amount, currency, card_id, channel, now() + interval '1 hour' FROM payments WHERE request_id='r1'`, hash[:])
	again := fmt.Sprintf(`{"request_id":"r4","amount":5000,"currency":"VND","account_ref":"u1","card_id":%q}`, card)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { m.call("POST", "/api/v1/payments", again) })
	}
	wg.Wait()
	var charged int
	m.scan(&charged, `SELECT count(*) FROM transactions WHERE status='paid'`)
	if charged != 2 {
		t.Error("số lần trừ thẻ", charged)
	}
	m.wantEvents("card.saved", "payment.paid", "card.saved", "payment.failed", "payment.paid")
	m.noWallet()
}

func TestScheduledPayment(t *testing.T) {
	m := bridge(t)
	m.rule(payment.CreditConfig{PerAmount: 1000, Credits: 10})
	card := m.saveCard("u1", mock.CardOK)
	if code, out := m.call("POST", "/api/v1/autopays", fmt.Sprintf(`{"request_id":"x","account_ref":"u1","card_id":%q,"type":"threshold","amount":5000,"threshold":1}`, card)); code != 403 {
		t.Error("không giữ số dư thì không có ngưỡng", code, out)
	}
	uid := m.autopay("a1", "u1", card, `"type":"schedule","every":"month","amount":5000,"credit":true`)
	m.tick()
	m.tick()
	if ev := m.wantEvents("card.saved", "payment.paid"); ev.AutopayID != uid || ev.Credit == nil || ev.Credit.Amount != 50 {
		t.Errorf("%+v", ev)
	}
	m.now(uid)
	m.tick()
	m.tick()
	m.wantEvents("card.saved", "payment.paid", "payment.paid")
	m.noWallet()
}

func TestTrustProxies(t *testing.T) {
	var got string
	h := TrustProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = clientIP(r) }))
	for _, c := range []struct{ remote, xff, want string }{
		{"203.0.113.9:1", "1.1.1.1", "203.0.113.9"}, // không qua proxy của mình: không tin header
		{"10.0.0.1:1", "1.1.1.1, 203.0.113.7", "203.0.113.7"},
		{"10.0.0.1:1", "1.1.1.1, 203.0.113.7, 10.0.0.2", "203.0.113.7"},
		{"10.0.0.1:1", "", "10.0.0.1"},
		{"10.0.0.1:1", "203.0.113.7, rác", "10.0.0.1"},
		{"[::ffff:10.0.0.1]:1", "2001:db8::1", "2001:db8::1"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		if got != c.want {
			t.Errorf("%v: %s", c, got)
		}
	}
}
