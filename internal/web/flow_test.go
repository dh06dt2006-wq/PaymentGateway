package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

type rejecting struct{ *mock.Provider }

func (rejecting) CreatePayment(context.Context, gateway.Config, gateway.PaymentRequest) (gateway.Payment, error) {
	return gateway.Payment{}, errors.New("cổng không trả lời")
}

const direct = `,"flow":"direct","channel":"main","return_url":"https://shop.example/xong"`

// Ứng dụng tự dựng giao diện: core chỉ trả link hoặc mã QR, không có trang nào của core hiện ra.
func TestDirectFlow(t *testing.T) {
	m := bridge(t)
	next := func(p map[string]any) (ref string) {
		t.Helper()
		n, _ := p["next_action"].(map[string]any)
		if n == nil || p["checkout_url"] != nil || p["flow"] != "direct" {
			t.Fatal(p)
		}
		u, _ := url.Parse(n["url"].(string))
		return u.Path[strings.LastIndex(u.Path, "/")+1:]
	}
	p := m.order("d1", 50_000, direct+`,"client_ip":"203.0.113.9"`)
	id, ref := p["id"].(string), next(p)
	body := `{"request_id":"d1","amount":50000,"currency":"VND"` + direct + `,"client_ip":"203.0.113.9"}`
	if code, again := m.call("POST", "/api/v1/payments", body); code != 200 || next(again) != ref {
		t.Error("gửi lại phải nhận đúng link cũ", code, again)
	}
	m.exec(`UPDATE transactions SET qr_data='000201' WHERE ref=$1`, ref)
	if got := m.payment(id)["next_action"].(map[string]any); got["qr_data"] != "000201" || got["expires_at"] == nil {
		t.Error(got)
	}
	if code, _, _ := m.page("/pay/" + id); code != 404 {
		t.Error("không có trang của core cho kiểu direct", code)
	}
	if code, _ := m.choose(id, "alt"); code != 404 {
		t.Error("không mở được lần thử thứ hai", code)
	}
	if _, _, h := m.page("/return/" + ref); h.Get("Location") != "https://shop.example/xong?payment_id="+id+"&status=pending" {
		t.Error(h.Get("Location"))
	}
	m.pay(ref, gateway.StatusPaid, 50_000)
	m.wantEvents("payment.paid")
	if got := m.payment(id); got["status"] != "paid" || got["next_action"] != nil {
		t.Error(got)
	}

	// Chỉ có một lần thử, nên lần thử hỏng hay hết hạn là thanh toán kết thúc; tiền về muộn vẫn tính.
	p = m.order("d2", 50_000, direct)
	ref = next(p)
	m.pay(ref, gateway.StatusFailed, 50_000)
	if got := m.payment(p["id"].(string)); got["status"] != "failed" || got["next_action"] != nil {
		t.Error(got)
	}
	m.pay(ref, gateway.StatusPaid, 50_000)
	m.wantEvents("payment.paid", "payment.failed", "payment.paid")

	for name, rest := range map[string]string{
		"thiếu kênh": `,"flow":"direct"`, "flow lạ": `,"flow":"popup"`, "ip hỏng": direct + `,"client_ip":"abc"`,
		"ip khi hosted": `,"client_ip":"203.0.113.9"`, "có hạn": direct + `,"expires_in":600`, "có thẻ": `,"flow":"direct","channel":"main","account_ref":"u","card_id":"x"`,
		"tiền tố dành riêng": `,"request_id":"link:x"`,
	} {
		if code, out := m.call("POST", "/api/v1/payments", `{"request_id":"d9","amount":50000,"currency":"VND"`+rest+`}`); code != 400 && code != 422 {
			t.Error(name, code, out)
		}
	}
}

// Cổng không cấp được link: thanh toán hỏng ngay, báo đúng một lần, gửi lại không gọi cổng nữa.
func TestDirectFlowProviderDown(t *testing.T) {
	m := bridge(t)
	k, err := secret.ParseKeyring(masterKeys("k1"))
	if err != nil {
		t.Fatal(err)
	}
	svc := payment.New(m.db, gateway.NewRegistry(rejecting{m.mock}), secret.LocalBox(k), m.url, slog.New(slog.DiscardHandler))
	for range 2 {
		p, _, err := svc.CreatePayment(store.System(context.Background()), payment.Caller{MerchantID: m.id}, payment.PaymentRequest{RequestID: "x", Amount: 5000, Currency: "VND", Flow: "direct", Channel: "main"})
		if err != nil || p.Status != "failed" || p.FailureReason != "create_failed" || p.Next != nil {
			t.Error(p, err)
		}
	}
	m.wantEvents("payment.failed")
}

func (m *merchant) newLink(n payment.NewLink) payment.Link {
	m.Helper()
	if n.Currency == "" {
		n.Currency = "VND"
	}
	l, err := m.svc.CreateLink(store.System(context.Background()), audit.CLI, m.id, n)
	if err != nil {
		m.Fatal(err)
	}
	return l
}

func (m *merchant) open(l payment.Link, kv ...string) (int, string, string) {
	m.Helper()
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	res, err := noFollow.PostForm(m.url+"/l/"+l.UID, v)
	if err != nil {
		m.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, strings.TrimPrefix(res.Header.Get("Location"), "/pay/"), string(b)
}

func TestPaymentLinks(t *testing.T) {
	m := bridge(t)
	m.rule(payment.CreditConfig{PerAmount: 1000, Credits: 10})

	// Khách tự nhập số tiền và mã của mình.
	l := m.newLink(payment.NewLink{Title: "Nạp <b>học phí", RefLabel: "Mã học viên", Credit: true})
	if code, body, h := m.page("/l/" + l.UID); code != 200 || !strings.Contains(body, "Nạp &lt;b&gt;học phí") || !strings.Contains(body, "Mã học viên") ||
		!strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Error(code, body)
	}
	for _, kv := range [][]string{{"amount", "abc", "ref", "hv1"}, {"amount", "50.000"}, {"amount", "1", "ref", "hv1"}, {"amount", "-5000", "ref", "hv1"}} {
		if code, _, body := m.open(l, kv...); code != 400 || !strings.Contains(body, `role="alert"`) {
			t.Error(kv, code)
		}
	}
	if _, _, body := m.open(l, "amount", "12", "ref", "hv1"); !strings.Contains(body, "số tiền tối thiểu là 1.000 VND") || !strings.Contains(body, `value="hv1"`) {
		t.Error("phải nói rõ mức cho phép và giữ chữ đã nhập", body)
	}
	if _, _, body := m.open(l, "amount", "2000000", "ref", "hv1"); !strings.Contains(body, "số tiền tối đa là 1.000.000 VND") {
		t.Error(body)
	}
	code, id, _ := m.open(l, "amount", "50.000", "ref", " hv1 ")
	if code != 303 {
		t.Fatal(code)
	}
	p := m.payment(id)
	if p["amount"] != 50_000.0 || p["account_ref"] != "hv1" || p["link_id"] != l.UID || p["credit"].(map[string]any)["amount"] != 500.0 || p["flow"] != "hosted" {
		t.Error(p)
	}
	if _, second, _ := m.open(l, "amount", "50.000", "ref", "hv1"); second == id {
		t.Error("link dùng nhiều lần: mỗi lần mở là một khoản riêng")
	}
	m.pay(m.attempt(id, "main"), gateway.StatusPaid, 50_000)

	// Link một lần: mười người bấm cùng lúc vẫn chung một khoản, trả xong thì đóng.
	once := m.newLink(payment.NewLink{Title: "Cọc", Amount: 20_000, Once: true, AccountRef: "don-7"})
	var mu sync.Mutex
	ids := map[string]bool{}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_, id, _ := m.open(once, "amount", "1000") // số tiền khách gửi lên bị bỏ qua
			mu.Lock()
			defer mu.Unlock()
			ids[id] = true
		})
	}
	wg.Wait()
	if len(ids) != 1 || ids[""] {
		t.Fatal(ids)
	}
	for first := range ids {
		if p := m.payment(first); p["amount"] != 20_000.0 || p["account_ref"] != "don-7" {
			t.Error(p)
		}
		m.exec(`UPDATE payments SET expires_at = now() - interval '1 hour' WHERE uid=$1`, first)
		_, id, _ := m.open(once)
		if id == first || id == "" {
			t.Error("khoản cũ hết hạn thì mở khoản mới", id)
		}
		m.pay(m.attempt(id, "main"), gateway.StatusPaid, 20_000)
	}
	if code, _, body := m.open(once); code != 400 || !strings.Contains(body, "Đã thanh toán") || strings.Contains(body, "<form") {
		t.Error(code, body)
	}
	if got, _ := m.svc.GetLink(store.System(context.Background()), m.id, once.UID); got.Paid != 1 || got.PaidAmount != 20_000 || got.Open() {
		t.Error(got)
	}

	if err := m.svc.SetLinkEnabled(store.System(context.Background()), audit.CLI, m.id, l.UID, false); err != nil {
		t.Fatal(err)
	}
	if code, id, _ := m.open(l, "amount", "50000", "ref", "hv1"); code != 400 || id != "" {
		t.Error("link đã tắt", code)
	}
	old := m.newLink(payment.NewLink{Title: "x", Amount: 5000, ValidFor: time.Hour})
	m.exec(`UPDATE payment_links SET expires_at = now() WHERE uid=$1`, old.UID)
	if code, _, _ := m.open(old); code != 400 {
		t.Error("link hết hạn", code)
	}
	if code, _, _ := m.page("/l/link_khong_co"); code != 404 {
		t.Error(code)
	}
	req, _ := http.NewRequest("POST", m.url+"/l/"+old.UID, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if res, err := noFollow.Do(req); err != nil || res.StatusCode != 403 {
		t.Error("trang khác không được bấm hộ khách", err)
	}

	for name, n := range map[string]payment.NewLink{
		"thiếu nội dung": {Amount: 5000}, "một lần mà không có số tiền": {Title: "x", Once: true}, "credit mà không biết của ai": {Title: "x", Amount: 5000, Credit: true},
		"quá mức kênh": {Title: "x", Amount: 900_000_000}, "tiền tệ lạ": {Title: "x", Currency: "EUR"},
	} {
		if n.Currency == "" {
			n.Currency = "VND"
		}
		if _, err := m.svc.CreateLink(store.System(context.Background()), audit.CLI, m.id, n); err == nil {
			t.Error(name)
		}
	}
}

// Mở link là ghi database, nên một IP không được mở ồ ạt.
func TestLinkRateLimit(t *testing.T) {
	m := bridge(t)
	l := m.newLink(payment.NewLink{Title: "x", Amount: 5000})
	h := Handler(m.svc, slog.New(slog.DiscardHandler), options(nil))
	limited := 0
	for range 60 {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/l/"+l.UID, nil))
		if w.Code == 429 {
			limited++
		}
	}
	if limited < 20 {
		t.Error("chỉ chặn", limited)
	}
}

func TestEmbed(t *testing.T) {
	m := bridge(t)
	ctx := store.System(context.Background())
	id := m.order("e1", 5000, "")["id"].(string)
	csp := func(q string) string {
		_, _, h := m.page("/pay/" + id + q)
		_, after, _ := strings.Cut(h.Get("Content-Security-Policy"), "frame-ancestors ")
		return after
	}
	if got := csp("?embed=1"); got != "'none'" {
		t.Error("mặc định không cho nhúng", got)
	}
	if err := m.svc.SetEmbed(ctx, audit.CLI, m.id, true); err != nil {
		t.Fatal(err)
	}
	if got := csp("?embed=1"); got != "https://shop.example" {
		t.Error(got)
	}
	if got := csp(""); got != "'none'" {
		t.Error("không xin nhúng thì vẫn chặn", got)
	}
	if _, body, _ := m.page("/pay/" + id + "?embed=1"); !strings.Contains(body, `target="_top"`) {
		t.Error("trang của cổng phải mở ở cả cửa sổ")
	}
	if got := csp("?embed=popup"); got != "https://shop.example" {
		t.Error(got)
	}
	// Tên miền đi thẳng vào header, nên không được chứa ký tự tách chỉ thị CSP.
	for _, o := range []string{"https://a.example;script-src *", "https://*", "https://a.example,b", "https://a b.example"} {
		if err := m.svc.SetReturnOrigins(ctx, audit.CLI, m.id, []string{o}); err == nil {
			t.Error("nhận tên miền", o)
		}
	}
	if err := m.svc.SetReturnOrigins(ctx, audit.CLI, m.id, nil); err != nil {
		t.Fatal(err)
	}
	if got := csp("?embed=1"); got != "'none'" {
		t.Error("hết tên miền thì hết nhúng", got)
	}
}
