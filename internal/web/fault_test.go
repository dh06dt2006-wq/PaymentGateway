package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// Mỗi yêu cầu dưới đây được chạy với từng truy vấn lần lượt bị hỏng. Hỏng ở đâu cũng phải báo lỗi máy chủ để bên gọi thử
// lại, và lần thử lại phải ra đúng kết quả, tiền chỉ tính một lần.
func TestDatabaseFaults(t *testing.T) {
	e := setupWith(t, func(h http.Handler) Options {
		return Options{Limits: config.Limits{PerIP: 1e6, PerKey: 1e6, PerMerchant: 1e6}, Public: true, MockPay: h}
	}, func(db *pgxpool.Pool, h http.Handler) http.Handler { return testdb.Faulty(t, db, h) })
	e.faulty = true
	m := bridgeOn(e)
	ids := m.seed()
	for _, path := range []string{"/payments", "/payments/" + ids["payments"], "/payments/" + ids["payments"] + "/refunds", "/credit_rules", "/transactions", "/channels",
		"/cards?account_ref=user-42", "/cards/" + ids["cards"], "/autopays?account_ref=user-42", "/autopays/" + ids["autopays"]} {
		if code, out := m.call("GET", "/api/v1"+path, ""); code != 200 {
			t.Error(path, code, out)
		}
	}
	credited, _ := m.paidCredit("o0", 5000)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/credit_quotes", `{"amount":5000,"currency":"VND"}`}, {"POST", "/payments/" + credited + "/credit_ack", `{}`},
		{"POST", "/autopays/" + ids["autopays"] + "/cancel", ""}, {"DELETE", "/cards/" + ids["cards"], ""},
	} {
		if code, out := m.call(c.method, "/api/v1"+c.path, c.body); code >= 300 {
			t.Error(c, code, out)
		}
	}

	// Khách mở trang, chọn cổng, trả tiền rồi quay về.
	id := m.order("o1", 20_000, `,"return_url":"https://shop.example/xong"`)["id"].(string)
	if code, body, _ := m.page("/pay/" + id); code != 200 || !strings.Contains(body, "20.000") {
		t.Error(code, body)
	}
	ref := m.attempt(id, "main")
	m.pay(ref, gateway.StatusPaid, 20_000)
	if code, _, h := m.page("/return/" + ref); code != 303 || !strings.Contains(h.Get("Location"), "status=paid") {
		t.Error(code, h)
	}
	var got string
	if m.scan(&got, `SELECT count(*) || ' ' || sum(t.paid_amount) FROM transactions t JOIN payments p ON p.paid_transaction_id=t.id WHERE p.uid=$1 AND p.status='paid'`, id); got != "1 20000" {
		t.Error(got)
	}
	m.trial()
	res, err := noFollow.PostForm(m.url+"/pay/"+m.order("o2", 20_000, "")["id"].(string)+"/report", url.Values{"note": {"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Body.Close(); res.StatusCode != 303 {
		t.Error(res.StatusCode)
	}

	l := m.newLink(payment.NewLink{Title: "Áo"})
	if code, body, _ := m.page("/l/" + l.UID); code != 200 || !strings.Contains(body, "Áo") {
		t.Error(code, body)
	}
	if code, to, body := m.open(l, "amount", "5000"); code != 303 || !strings.HasPrefix(to, "pay_") {
		t.Error(code, to, body)
	}

	code, out := m.call("POST", "/api/v1/cards", `{"account_ref":"k2","channel":"main","return_url":"https://shop.example/the"}`)
	if code != 201 {
		t.Fatal(out)
	}
	m.mock.SaveCard(out["id"].(string), mock.CardOK)
	if code, _, h := m.page("/return/card/" + out["id"].(string)); code != 303 || !strings.HasPrefix(h.Get("Location"), "https://shop.example/the?card_id=") {
		t.Error(code, h)
	}

	// Mã kết nối chỉ dùng được một lần: hỏng giữa chừng thì người quản trị bấm Kết nối lại, không bao giờ cấp key hai lần.
	s := m.site()
	if code, out := s.exchange(s.approve(), s.verifier); code != 401 {
		t.Error(code, out)
	}
	out2, err := m.svc.Connect(t.Context(), s.approve(), s.verifier)
	if err != nil {
		t.Fatal(err)
	}
	s.keys = out2
	// Ngắt xong thì key cũng hết hiệu lực nên làm lại sẽ nhận 401. Mỗi chữ ký chỉ dùng được một lần, phải ký lại từng lượt.
	h := Handler(m.svc, slog.New(slog.DiscardHandler), options(nil))
	testdb.Retry(t, t.Context(), func(ctx context.Context) error {
		r, w := s.signed(s.keys.APIKey, "DELETE", "/api/v1/connection", "", time.Now()), httptest.NewRecorder()
		r.RequestURI = r.URL.RequestURI()
		if h.ServeHTTP(w, r.WithContext(ctx)); w.Code != 200 && w.Code != 401 {
			return errors.New(w.Body.String())
		}
		return nil
	})
	var on int
	if m.scan(&on, `SELECT count(*) FROM connections WHERE disconnected_at IS NULL`); on != 0 {
		t.Error("vẫn còn nối")
	}
}

func TestBadRequests(t *testing.T) {
	m := bridge(t)
	first, second := m.order("r1", 5000, "")["id"], m.order("r2", 5000, "")["id"]
	m.attempt(first.(string), "main")
	m.attempt(second.(string), "main")
	for path, want := range map[string]string{
		"/cards": "thiếu account_ref", "/autopays": "thiếu account_ref", "/payments?limit=0": "1 đến 200", "/payments?limit=201": "1 đến 200", "/payments?limit=x": "1 đến 200",
		"/transactions?limit=201": "1 đến 200", "/transactions?limit=x": "1 đến 200", "/transactions?from=hôm%20nay": "RFC 3339", "/transactions?to=2026-01-02": "RFC 3339",
	} {
		if code, out := m.call("GET", "/api/v1"+path, ""); code != 400 || !strings.Contains(fmt.Sprint(out), want) {
			t.Error(path, code, out)
		}
	}
	day := func(d time.Duration) string { return url.QueryEscape(time.Now().Add(d).Format(time.RFC3339)) }
	for path, want := range map[string]int{"/payments?limit=1": 1, "/transactions?limit=1&from=" + day(-time.Hour) + "&to=" + day(time.Hour): 1, "/transactions?to=" + day(-time.Hour): 0} {
		code, out := m.call("GET", "/api/v1"+path, "")
		if data, _ := out["data"].([]any); code != 200 || len(data) != want || (out["next_after"] != nil) != (want == 1) {
			t.Error(path, code, out)
		}
	}
	if code, out := m.call("POST", "/api/v1/payments", `{"description":"`+strings.Repeat("x", maxAPIBody)+`"}`); code != 400 || !strings.Contains(fmt.Sprint(out), "64 KB") {
		t.Error(code, out)
	}
	for _, path := range []string{"/api/v1/cards", "/api/v1/credit_quotes", "/connect/token"} {
		if code, out := m.call("POST", path, `{`); code != 400 {
			t.Error(path, code, out)
		}
	}
	for _, path := range []string{"/l/khong-co", "/webhooks/" + m.channel.UID} {
		res, err := http.Post(m.url+path, "application/x-www-form-urlencoded", strings.NewReader(strings.Repeat("x", maxWebhookBody+1)))
		if err != nil {
			t.Fatal(err)
		}
		if res.Body.Close(); res.StatusCode != map[bool]int{true: 404, false: 400}[path[1] == 'l'] {
			t.Error(path, res.StatusCode)
		}
	}
	for _, path := range []string{"/return/khong-co", "/return/card/khong-co"} {
		if code, _, _ := m.page(path); code != 404 {
			t.Error(path, code)
		}
	}
	m.mock.FailCreate(hookSecret+"a", errors.New("bảo trì"))
	if code, out := m.call("POST", "/api/v1/cards", `{"account_ref":"k","channel":"main"}`); code != 502 {
		t.Error(code, out)
	}
	m.exec(`INSERT INTO transactions (merchant_id, channel_id, ref, request_id, account_ref, amount, currency, status, return_url, expires_at) VALUES ($1,$2,'000000000000009','cu','u',5,'VND','expired','https://shop.example/vi',now())`, m.id, m.channel.ID)
	if code, _, h := m.page("/return/000000000000009"); code != 303 || h.Get("Location") != "https://shop.example/vi?ref=000000000000009&status=expired" { // giao dịch nạp ví của bản cũ
		t.Error(code, h)
	}
}

func TestTooFast(t *testing.T) {
	m := setup(t).merchant("a")
	try := func(l config.Limits, method, path string) (code int, h http.Header) {
		l.Replicas = 1
		srv := Handler(m.svc, slog.New(slog.DiscardHandler), Options{Public: true, Limits: l})
		for range 2 {
			r, w := httptest.NewRequest(method, path, strings.NewReader("{}")), httptest.NewRecorder()
			r.Header.Set("Authorization", "Bearer "+m.key)
			srv.ServeHTTP(w, r)
			code, h = w.Code, w.Header()
		}
		return code, h
	}
	slow := config.Limits{PerIP: 1e-3, PerKey: 100, PerMerchant: 100}
	key := config.Limits{PerIP: 100, PerKey: 1e-3, PerMerchant: 100}
	for _, c := range []struct {
		l            config.Limits
		method, path string
	}{{slow, "GET", "/api/v1/channels"}, {key, "GET", "/api/v1/channels"}, {slow, "POST", "/connect/token"}} {
		if code, h := try(c.l, c.method, c.path); code != 429 || h.Get("Retry-After") == "" {
			t.Error(c, code, h)
		}
	}
}

// gone là kết nối đã đứt: ghi gì cũng lỗi.
type gone struct{ *httptest.ResponseRecorder }

func (gone) Write([]byte) (int, error) { return 0, errors.New("khách đã đóng trang") }

func TestClientGone(t *testing.T) {
	m := bridge(t)
	l := m.newLink(payment.NewLink{Title: "Áo"})
	h := Handler(m.svc, slog.New(slog.DiscardHandler), options(nil))
	for _, path := range []string{"/pay/" + m.order("r1", 5000, "")["id"].(string), "/l/" + l.UID} {
		w := gone{httptest.NewRecorder()}
		if h.ServeHTTP(w, httptest.NewRequest("GET", path, nil)); w.Code != 200 {
			t.Error(path, w.Code)
		}
	}
}

// Bộ đếm yêu cầu không được làm mất khả năng của kết nối, và phải đếm cả lượt bị cắt ngang.
func TestTrafficCount(t *testing.T) {
	admin := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Error(err)
		}
		if r.URL.Path == "/admin/cat" {
			panic(http.ErrAbortHandler)
		}
	})
	srv := httptest.NewServer(Handler(nil, slog.New(slog.DiscardHandler), Options{MetricsToken: "0123456789abcdef", Admin: admin,
		Status:  func(context.Context) (ops.Status, error) { return ops.Status{OK: true}, nil },
		Metrics: func(context.Context, io.Writer) error { return nil }}))
	defer srv.Close()
	for _, path := range []string{"/admin/", "/admin/cat", "/status", "/status.json"} {
		if res, err := http.Get(srv.URL + path); err == nil {
			res.Body.Close()
		}
	}
	r, _ := http.NewRequest("GET", srv.URL+"/metrics", nil)
	r.Header.Set("Authorization", "Bearer 0123456789abcdef")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	for _, want := range []string{`{area="admin",code="2xx"} 1`, `{area="admin",code="5xx"} `, `{area="other",code="2xx"} 2`} {
		if !strings.Contains(string(b), want) {
			t.Error("thiếu", want, string(b))
		}
	}
}
