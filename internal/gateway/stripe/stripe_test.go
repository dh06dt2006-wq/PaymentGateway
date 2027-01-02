package stripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const ref = "261225000000001"

func config(key, secret string) gateway.Config {
	return gateway.NewConfig(map[string]string{"secret_key": key, "webhook_secret": secret})
}

var (
	cfg = config("sk_test_abc", "whsec_test")
	at  = time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	req = gateway.PaymentRequest{Ref: ref, Amount: 1999, Currency: "USD", AccountRef: "khach-bi-mat", ReturnURL: "https://pay.shop.example/return/" + ref,
		CreatedAt: at, ExpiresAt: at.Add(15 * time.Minute)}
)

type fake func(*http.Request) (int, string)

func (f fake) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := f(r)
	if code == 0 {
		return nil, errors.New("mất kết nối")
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func answer(code int, body string) *Provider {
	return NewWith(false, fake(func(*http.Request) (int, string) { return code, body }))
}

func sessionJSON(status, payment string) string {
	return fmt.Sprintf(`{"id":"cs_test_a1","object":"checkout.session","client_reference_id":"%s","mode":"payment","status":"%s","payment_status":"%s",
		"amount_total":1999,"currency":"usd","payment_intent":"pi_1","livemode":false,"url":"https://checkout.stripe.com/c/pay/cs_test_a1#x"}`, ref, status, payment)
}

func TestCreate(t *testing.T) {
	ok := strings.Replace(sessionJSON("open", "unpaid"), `"pi_1"`, "null", 1)
	var got *http.Request
	var form url.Values
	p := NewWith(false, fake(func(r *http.Request) (int, string) {
		b, _ := io.ReadAll(r.Body)
		got = r
		form, _ = url.ParseQuery(string(b))
		return 200, ok
	}))
	pay, err := p.CreatePayment(t.Context(), cfg, req)
	if err != nil || pay != (gateway.Payment{PayURL: "https://checkout.stripe.com/c/pay/cs_test_a1#x", ProviderOrderID: "cs_test_a1"}) {
		t.Fatal(pay, err)
	}
	if got.Method != "POST" || got.URL.String() != "https://api.stripe.com/v1/checkout/sessions" || got.Header.Get("Authorization") != "Bearer sk_test_abc" ||
		got.Header.Get("Stripe-Version") != apiVersion || got.Header.Get("Idempotency-Key") != ref {
		t.Error(got.Method, got.URL, got.Header)
	}
	for k, want := range map[string]string{"mode": "payment", "client_reference_id": ref, "line_items[0][price_data][currency]": "usd", "line_items[0][price_data][unit_amount]": "1999",
		"line_items[0][quantity]": "1", "adaptive_pricing[enabled]": "false", "expires_at": fmt.Sprint(at.Add(31 * time.Minute).Unix()), "success_url": req.ReturnURL} {
		if form.Get(k) != want {
			t.Errorf("%s = %q, muốn %q", k, form.Get(k), want)
		}
	}
	if strings.Contains(form.Encode(), "khach-bi-mat") {
		t.Error("lộ mã tài khoản")
	}
	for _, body := range []string{strings.Replace(ok, "https:", "http:", 1), strings.Replace(ok, `"livemode":false`, `"livemode":true`, 1), strings.Replace(ok, "cs_test_a1", "x", 1), "{}", "<html>"} {
		if _, err := answer(200, body).CreatePayment(t.Context(), cfg, req); err == nil {
			t.Error("chấp nhận", body)
		}
	}
	if _, err := p.CreatePayment(t.Context(), config("sk_test_abc", ""), req); err == nil {
		t.Error("tạo giao dịch khi chưa có webhook_secret")
	}
	// Phản hồi thật của api.stripe.com khi sai khoá.
	_, err = answer(401, `{"error":{"message":"Invalid API Key provided: sk_test_***alid","type":"invalid_request_error"}}`).CreatePayment(t.Context(), cfg, req)
	if r, ok := errors.AsType[*gateway.Rejection](err); !ok || r.Code != "401" {
		t.Error(err)
	}
}

// Header do gói npm chính thức stripe 23.4.0 tạo (generateTestHeaderString).
func TestVerify(t *testing.T) {
	const body, sig = `{"id":"evt_1","amount":50000}`, "ebe8e83c7f3e25c1e73b57eaa7950ff6a57da4443c46df776013401de0cf1071"
	now := time.Unix(1798167600, 0)
	for _, c := range []struct {
		header, body, secret string
		now                  time.Time
		want                 bool
	}{
		{"t=1798167600,v1=" + sig, body, "whsec_test", now, true},
		{"t=1798167600,v1=00,v1=" + sig + ",v0=x,secret=whsec_*,la=1", body, "whsec_test", now.Add(299 * time.Second), true},
		{"t=1798167600,v1=" + sig, body, "whsec_test", now.Add(301 * time.Second), false},
		{"t=1798167600,v1=" + sig, body, "whsec_test", now.Add(-301 * time.Second), false},
		{"t=1798167601,v1=" + sig, body, "whsec_test", now, false},
		{"t=1798167600,v0=" + sig, body, "whsec_test", now, false},
		{"t=1798167600,v1=" + sig, body + " ", "whsec_test", now, false},
		{"t=1798167600,v1=" + sig, body, "whsec_khac", now, false},
		{"t=1798167600,v1=" + sig, body, "", now, false},
		{"v1=" + sig, body, "whsec_test", now, false}, {"", body, "whsec_test", now, false},
	} {
		if got := verify(c.secret, c.header, []byte(c.body), c.now); got != c.want {
			t.Errorf("%q: %v", c.header, got)
		}
	}
}

func hook(p *Provider, c gateway.Config, body string) (gateway.Result, error) {
	ts := fmt.Sprint(time.Now().Unix())
	m := hmac.New(sha256.New, []byte(c.Get("webhook_secret")))
	io.WriteString(m, ts+"."+body)
	return p.ParseWebhook(c, gateway.WebhookRequest{Header: http.Header{"Stripe-Signature": {"t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))}}, Body: []byte(body)})
}

func event(typ, object string) string {
	return fmt.Sprintf(`{"id":"evt_1","object":"event","type":"%s","livemode":false,"data":{"object":%s}}`, typ, object)
}

func TestWebhook(t *testing.T) {
	p := New(false)
	const done, late, lateFail, expired = "checkout.session.completed", "checkout.session.async_payment_succeeded", "checkout.session.async_payment_failed", "checkout.session.expired"
	for _, c := range []struct {
		typ, status, payment string
		want                 gateway.Status
	}{{done, "complete", "paid", gateway.StatusPaid}, {done, "complete", "unpaid", gateway.StatusPending}, {late, "complete", "paid", gateway.StatusPaid},
		{lateFail, "complete", "unpaid", gateway.StatusFailed}, {expired, "expired", "unpaid", gateway.StatusFailed}} {
		r, err := hook(p, cfg, event(c.typ, sessionJSON(c.status, c.payment)))
		if err != nil || r.Status != c.want || r.Ref != ref || r.Amount != 1999 || r.Currency != "USD" || r.ProviderTxnID != "pi_1" {
			t.Errorf("%+v: %+v %v", c, r, err)
		}
	}
	ok := event(done, sessionJSON("complete", "paid"))
	for name, body := range map[string]string{
		"loại khác":         strings.Replace(ok, done, "charge.refunded", 1),
		"thu định kỳ":       strings.Replace(ok, `"mode":"payment"`, `"mode":"subscription"`, 1),
		"không có mã":       strings.Replace(ok, `"`+ref+`"`, "null", 1),
		"đối tượng loại lạ": strings.Replace(ok, `"checkout.session",`, `"charge",`, 1),
	} {
		if _, err := hook(p, cfg, body); !errors.Is(err, gateway.ErrIgnored) {
			t.Error(name, err)
		}
	}
	for name, body := range map[string]string{
		"khác môi trường": strings.Replace(ok, `"livemode":false`, `"livemode":true`, 1),
		"thiếu tiền":      strings.Replace(ok, "1999", "0", 1),
		"thiếu mã":        strings.Replace(ok, `"pi_1"`, "null", 1),
		"trạng thái lạ":   strings.Replace(ok, `"paid"`, `"no_payment_required"`, 1),
		"không phải JSON": "x",
	} {
		if r, err := hook(p, cfg, body); err == nil || errors.Is(err, gateway.ErrIgnored) {
			t.Error(name, r, err)
		}
	}
	if _, err := hook(p, config("sk_test_abc", ""), ok); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("kênh thiếu webhook_secret", err)
	}
	if _, err := hook(New(true), cfg, ok); err == nil {
		t.Error("production chấp nhận tiền thử")
	}
}

func TestQuery(t *testing.T) {
	q := gateway.QueryRequest{Ref: ref, ProviderOrderID: "cs_test_a1", Currency: "USD"}
	for _, c := range []struct {
		code int
		body string
		want gateway.Status // rỗng: phải báo lỗi, không kết luận
	}{
		{200, sessionJSON("complete", "paid"), gateway.StatusPaid}, {200, sessionJSON("complete", "unpaid"), gateway.StatusPending},
		{200, sessionJSON("open", "unpaid"), gateway.StatusPending}, {200, sessionJSON("expired", "unpaid"), gateway.StatusFailed},
		{404, `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"No such checkout.session"}}`, gateway.StatusNotFound},
		{401, `{"error":{"type":"invalid_request_error","message":"x"}}`, ""}, {429, `{"error":{"type":"invalid_request_error","code":"rate_limit"}}`, ""},
		{500, "", ""}, {404, "<html>", ""}, {200, "{}", ""}, {200, strings.ReplaceAll(sessionJSON("complete", "paid"), "cs_test_a1", "cs_test_b2"), ""},
	} {
		r, err := answer(c.code, c.body).Query(t.Context(), cfg, q)
		if (err != nil) != (c.want == "") || r.Status != c.want || err == nil && r.Ref != ref {
			t.Errorf("%d %s: %+v %v", c.code, c.body, r, err)
		}
	}
	for _, id := range []string{"", "../charges", "cs_test_a?x"} {
		if _, err := answer(200, sessionJSON("complete", "paid")).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref, ProviderOrderID: id}); err == nil {
			t.Error("chấp nhận", id)
		}
	}
}

func TestKeyChecks(t *testing.T) {
	for v, want := range map[string][2]bool{"sk_test_a1": {true, false}, "rk_test_a1": {true, false}, "sk_live_a1": {true, true}, "rk_live_a1": {true, true},
		"pk_live_a1": {}, "whsec_a": {}, "sk_org_live_a": {}, "sk_live_a\nb": {}, "": {}} {
		for i, prod := range []bool{false, true} {
			err := New(prod).checkKey(v)
			if (err == nil) != want[i] {
				t.Error(v, prod, err)
			}
		}
	}
	if _, _, err := New(false).Info().SplitConfig(map[string]string{"secret_key": "pk_test_abc"}, nil); err == nil || strings.Contains(err.Error(), "pk_test_abc") {
		t.Error("nhận khoá công khai hoặc lộ giá trị:", err)
	}
	if _, sec, err := New(false).Info().SplitConfig(map[string]string{"secret_key": "sk_test_abc"}, nil); err != nil || len(sec) != 1 {
		t.Error("phải tạo được kênh trước khi có webhook_secret:", err)
	}
}
