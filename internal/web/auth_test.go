package web

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

func (m *merchant) newKey(k payment.NewAPIKey) string {
	m.Helper()
	k.Name = "k"
	key, err := m.svc.CreateAPIKey(store.System(context.Background()), audit.CLI, m.id, k)
	if err != nil {
		m.Fatal(err)
	}
	return key
}

// signed dựng yêu cầu đã ký đúng cách như một plugin làm.
func (m *merchant) signed(key, method, path, body string, at time.Time) *http.Request {
	r, _ := http.NewRequest(method, m.url+path, strings.NewReader(body))
	ts, nonce := strconv.FormatInt(at.Unix(), 10), rand.Text()
	r.Header.Set("X-Key-Id", strings.Split(key, "_")[1])
	r.Header.Set("X-Timestamp", ts)
	r.Header.Set("X-Nonce", nonce)
	r.Header.Set("X-Signature", payment.SignRequest(key, ts, nonce, method, path, []byte(body)))
	return r
}

func (m *merchant) do(r *http.Request) (int, string) {
	m.Helper()
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		m.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Error struct{ Code, Message string }
	}
	b, _ := io.ReadAll(res.Body)
	json.Unmarshal(b, &out)
	return res.StatusCode, out.Error.Code + " " + out.Error.Message
}

func TestSignedRequests(t *testing.T) {
	m := bridge(t)
	key := m.newKey(payment.NewAPIKey{Scopes: payment.PluginScopes})
	other := m.newKey(payment.NewAPIKey{Scopes: payment.PluginScopes})
	const order = `{"request_id":"r1","amount":5000,"currency":"VND"}`
	now := time.Now()
	ok := m.signed(key, "POST", "/api/v1/payments", order, now)
	if code, msg := m.do(ok); code != 201 {
		t.Fatal(code, msg)
	}
	if code, _ := m.do(m.signed(key, "GET", "/api/v1/payments?limit=1&q=a%20b", "", now)); code != 200 {
		t.Error("ký cả query", code)
	}

	change := func(f func(r *http.Request)) *http.Request {
		r := m.signed(key, "POST", "/api/v1/payments", order, now)
		f(r)
		return r
	}
	for name, r := range map[string]*http.Request{
		"gửi lại y nguyên": func() *http.Request {
			r, _ := http.NewRequest("POST", m.url+"/api/v1/payments", strings.NewReader(order))
			r.Header = ok.Header
			return r
		}(),
		"sửa số tiền": change(func(r *http.Request) {
			b := strings.Replace(order, "5000", "9000", 1)
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(b)), int64(len(b))
		}),
		"đổi đường dẫn": change(func(r *http.Request) { r.URL.Path = "/api/v1/credit_quotes" }),
		"thêm query":    change(func(r *http.Request) { r.URL.RawQuery = "a=1" }),
		"đổi giờ":       change(func(r *http.Request) { r.Header.Set("X-Timestamp", strconv.FormatInt(now.Unix()+1, 10)) }),
		"đổi nonce":     change(func(r *http.Request) { r.Header.Set("X-Nonce", rand.Text()) }),
		"nonce ngắn":    change(func(r *http.Request) { r.Header.Set("X-Nonce", "1") }),
		"key khác":      change(func(r *http.Request) { r.Header.Set("X-Key-Id", strings.Split(other, "_")[1]) }),
		"thiếu chữ ký":  change(func(r *http.Request) { r.Header.Del("X-Signature") }),
		"quá cũ":        m.signed(key, "POST", "/api/v1/payments", order, now.Add(-6*time.Minute)),
		"ở tương lai":   m.signed(key, "POST", "/api/v1/payments", order, now.Add(6*time.Minute)),
		"key không có":  change(func(r *http.Request) { r.Header.Set("X-Key-Id", rand.Text()) }),
		"gửi thẳng key ký": func() *http.Request {
			r, _ := http.NewRequest("GET", m.url+"/api/v1/payments", nil)
			r.Header.Set("Authorization", "Bearer "+key)
			return r
		}(),
	} {
		if code, msg := m.do(r); code != 401 || !strings.HasPrefix(msg, "unauthorized") {
			t.Errorf("%s: %d %s", name, code, msg)
		}
	}
	// Cùng một yêu cầu tới nhiều lần cùng lúc: đúng một lần được nhận.
	r := m.signed(key, "GET", "/api/v1/payments", "", now)
	var wg sync.WaitGroup
	var mu sync.Mutex
	passed := 0
	for range 10 {
		wg.Go(func() {
			q, _ := http.NewRequest("GET", m.url+"/api/v1/payments", nil)
			q.Header = r.Header.Clone()
			if code, _ := m.do(q); code == 200 {
				mu.Lock()
				passed++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if passed != 1 {
		t.Error("số lần được nhận", passed)
	}
	var leaked int
	m.scan(&leaked, `SELECT count(*) FROM api_keys WHERE sign_secret LIKE '%pgs_%'`)
	if leaked != 0 {
		t.Error("khoá ký phải được mã hoá trong database")
	}
	// Đổi khoá mã hoá chính: key đã cấp vẫn dùng được.
	rot := newService(t, m.db, m.mock, m.url, masterKeys("k2", "k1"))
	if _, err := rot.RotateKeys(store.System(context.Background()), audit.CLI, nil); err != nil {
		t.Fatal(err)
	}
	after := httptest.NewServer(Handler(newService(t, m.db, m.mock, m.url, masterKeys("k2")), slog.New(slog.DiscardHandler), options(nil)))
	defer after.Close()
	m.env.url = after.URL
	if code, msg := m.do(m.signed(key, "GET", "/api/v1/payments", "", now)); code != 200 {
		t.Error(code, msg)
	}
}

// P1: key đặt trong plugin không được trừ thẻ của khách.
func TestPluginKeyCannotCharge(t *testing.T) {
	m := bridge(t)
	card := m.saveCard("u1", mock.CardOK)
	id := m.order("r0", 5000, "")["id"].(string)
	m.key = m.newKey(payment.NewAPIKey{Scopes: payment.PluginScopes, Bearer: true})
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":"r1","amount":5000,"currency":"VND","account_ref":"u1","card_id":%q}`, card), 403},
		{"POST", "/api/v1/autopays", fmt.Sprintf(`{"request_id":"r1","amount":5000,"account_ref":"u1","card_id":%q,"type":"schedule","every":"day"}`, card), 403},
		{"POST", "/api/v1/cards", `{"account_ref":"u1","channel":"main"}`, 403},
		{"GET", "/api/v1/cards?account_ref=u1", "", 403},
		{"DELETE", "/api/v1/cards/" + card, "", 403},
		{"POST", "/api/v1/topups", fmt.Sprintf(`{"request_id":"r1","amount":5000,"account_ref":"u1","card_id":%q}`, card), 403},
		{"POST", "/api/v1/wallets/u1/debits", `{"request_id":"r1","amount":1,"currency":"VND"}`, 403},
		{"GET", "/api/v1/payments/" + id, "", 200},
		{"POST", "/api/v1/payments", `{"request_id":"r2","amount":5000,"currency":"VND"}`, 201},
	} {
		if code, out := m.call(c.method, c.path, c.body); code != c.want {
			t.Errorf("%s %s: %d %v", c.method, c.path, code, out)
		}
	}
	m.key = m.newKey(payment.NewAPIKey{Scopes: []string{payment.ScopeRead}, Bearer: true})
	if code, _ := m.call("POST", "/api/v1/payments", `{"request_id":"r3","amount":5000,"currency":"VND"}`); code != 403 {
		t.Error("key chỉ đọc", code)
	}
}

func TestKeyDailyLimit(t *testing.T) {
	m := bridge(t)
	card := m.saveCard("u1", mock.CardOK)
	bad := m.saveCard("u1", mock.CardDecline)
	m.key = m.newKey(payment.NewAPIKey{Scopes: payment.Scopes, Bearer: true, DailyLimits: map[string]int64{"VND": 20_000}, RefundLimits: map[string]int64{"VND": 20_000}})
	charge := func(id, card string) int {
		code, _ := m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":%q,"amount":5000,"currency":"VND","account_ref":"u1","card_id":%q}`, id, card))
		return code
	}
	if code := charge("loi", bad); code != 201 { // bị ngân hàng từ chối thì không tính vào hạn mức
		t.Error(code)
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() { charge(fmt.Sprint("r", i), card) })
	}
	wg.Wait()
	var paid int64
	m.scan(&paid, `SELECT sum(amount)::bigint FROM payments WHERE status='paid'`)
	if paid != 20_000 {
		t.Error("đã trừ", paid)
	}
	if code, out := m.call("POST", "/api/v1/autopays", fmt.Sprintf(`{"request_id":"a","amount":5000,"account_ref":"u1","card_id":%q,"type":"schedule","every":"day"}`, card)); code != 403 {
		t.Error("đặt lịch cũng tính vào hạn mức", code, out)
	}
	if code, _ := m.call("POST", "/api/v1/payments", `{"request_id":"tu-tra","amount":5000,"currency":"VND"}`); code != 201 {
		t.Error("khách tự trả thì không bị giới hạn", code)
	}
	m.exec(`UPDATE payments SET created_at = created_at - interval '1 day'`)
	if code := charge("hom-sau", card); code != 201 {
		t.Error("sang ngày mới", code)
	}
	for _, k := range []payment.NewAPIKey{{}, {Name: "x"}, {Name: "x", Scopes: []string{"la"}}, {Name: "x", Scopes: []string{payment.ScopeCharge}},
		{Name: "x", Scopes: payment.PluginScopes, AllowedIPs: []string{"x"}}, {Name: " ", Scopes: payment.PluginScopes}} {
		if _, err := m.svc.CreateAPIKey(store.System(context.Background()), audit.CLI, m.id, k); err == nil {
			t.Errorf("phải từ chối %+v", k)
		}
	}
}

func TestKeyIPAndExpiry(t *testing.T) {
	m := bridge(t)
	m.key = m.newKey(payment.NewAPIKey{Scopes: payment.PluginScopes, Bearer: true, AllowedIPs: []string{"203.0.113.0/24"}})
	if code, out := m.call("GET", "/api/v1/payments", ""); code != 403 || !strings.Contains(fmt.Sprint(out), "ip_not_allowed") {
		t.Error(code, out)
	}
	m.key = m.newKey(payment.NewAPIKey{Scopes: payment.PluginScopes, Bearer: true, AllowedIPs: []string{"127.0.0.1", "::1"}, ValidFor: time.Hour})
	if code, _ := m.call("GET", "/api/v1/payments", ""); code != 200 {
		t.Error(code)
	}
	m.exec(`UPDATE api_keys SET expires_at = now() - interval '1 second' WHERE expires_at IS NOT NULL`)
	if code, _ := m.call("GET", "/api/v1/payments", ""); code != 401 {
		t.Error("key hết hạn", code)
	}
}

func TestRateLimit(t *testing.T) {
	l := newLimiter(10, 3)
	now := time.Now()
	for i, want := range []bool{true, true, true, false} {
		if l.allowAt("a", now) != want {
			t.Error("lần", i)
		}
	}
	if !l.allowAt("b", now) {
		t.Error("khoá khác không bị ảnh hưởng")
	}
	if !l.allowAt("a", now.Add(100*time.Millisecond)) || l.allowAt("a", now.Add(100*time.Millisecond)) {
		t.Error("nạp lại một lượt sau 100 ms")
	}
	l.allowAt("c", now.Add(time.Minute))
	if len(l.buckets) != 1 {
		t.Error("phải dọn thùng cũ", len(l.buckets))
	}

	m := bridge(t)
	id := m.order("r1", 5000, "")["id"].(string)
	h := Handler(m.svc, slog.New(slog.DiscardHandler), options(nil))
	get := func(ip string) int {
		r := httptest.NewRequest("GET", "/pay/"+id, nil)
		r.RemoteAddr = ip
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	codes := map[int]int{}
	for i := range 400 {
		codes[get(fmt.Sprintf("[2001:db8::%x]:1", i))]++ // đổi địa chỉ trong cùng /64 không lách được
	}
	if codes[200] < 200 || codes[429] == 0 {
		t.Error(codes)
	}
	if get("198.51.100.1:1") != 200 {
		t.Error("IP khác vẫn vào được")
	}
}
