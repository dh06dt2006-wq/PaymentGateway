package sepay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const ref = "270102000000001"

func config(k, v string) gateway.Config {
	m := map[string]string{"merchant_id": "MERCHANT_123", "secret_key": "spsk_test_abc", "ipn_secret": "khoa-ipn-rat-dai-1", "endpoint": testURL}
	m[k] = v
	return gateway.NewConfig(m)
}

var (
	cfg  = config("endpoint", testURL)
	req  = gateway.PaymentRequest{Ref: ref, Amount: 100000, Currency: "VND", AccountRef: "khach-bi-mat", ReturnURL: "https://pay.shop.example/return/" + ref, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	nilC context.Context // http.NewRequestWithContext từ chối, để thử nhánh lỗi
)

type fake func(*http.Request) (*http.Response, error)

func (f fake) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func answer(code int, body string) *Provider {
	return NewWith(false, fake(func(*http.Request) (*http.Response, error) { return reply(code, body), nil }))
}

func rejected(err error, code string) bool {
	r, ok := errors.AsType[*gateway.Rejection](err)
	return ok && r.Code == code
}

func TestConfig(t *testing.T) {
	good := map[string]string{"merchant_id": "M-1", "secret_key": "spsk_live_1", "ipn_secret": "0123456789abcdef", "endpoint": liveURL}
	if _, _, err := New(true).Info().SplitConfig(good, nil); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"merchant_id": "M:1", "secret_key": "spsk_test_1", "ipn_secret": "ngan", "endpoint": testURL} {
		bad := map[string]string{}
		for gk, gv := range good {
			bad[gk] = gv
		}
		bad[k] = v
		if _, _, err := New(true).Info().SplitConfig(bad, nil); err == nil || strings.Contains(err.Error(), v) && k != "endpoint" {
			t.Errorf("%s=%q: %v", k, v, err)
		}
	}
	if New(false).checkEndpoint("https://evil.example") == nil || New(false).checkEndpoint(testURL) != nil {
		t.Error("địa chỉ API")
	}
}

// Chữ ký mẫu tính độc lập bằng openssl từ chuỗi ký trong tài liệu:
// printf '%s' "$CHUOI" | openssl dgst -sha256 -hmac spsk_test_abc -binary | base64
func TestSignature(t *testing.T) {
	got := sign("spsk_test_abc", [][2]string{{"order_amount", "100000"}, {"merchant", "MERCHANT_123"}, {"currency", "VND"}, {"operation", "PURCHASE"},
		{"order_description", "Payment for order #12345"}, {"order_invoice_number", "INV_20231201_001"}, {"success_url", "https://yoursite.com/payment/success"},
		{"error_url", "https://yoursite.com/payment/error"}, {"cancel_url", "https://yoursite.com/payment/cancel"}})
	if got != "Z1RXNJYvoOLNwz9Xd+yVMPYNSPPTzSJyikkvogDVtl8=" {
		t.Error(got)
	}
}

func TestCreate(t *testing.T) {
	var sent url.Values
	link := func(host string, q url.Values) string { return host + "/v1/checkout?" + q.Encode() }
	good := url.Values{"merchant": {"MERCHANT_123"}, "order_invoice_number": {ref}, "order_amount": {"100000"}, "order_id": {"PAY1"}, "signature": {"x"}}
	with := func(k, v string) url.Values {
		q := url.Values{}
		for gk, gv := range good {
			q[gk] = gv
		}
		q.Set(k, v)
		return q
	}
	create := func(c gateway.Config, res func() (*http.Response, error)) (gateway.Payment, string, error) {
		var target string
		pay, err := NewWith(false, fake(func(r *http.Request) (*http.Response, error) {
			target = r.Method + " " + r.URL.String()
			r.ParseForm()
			sent = r.PostForm
			out, err := res()
			if out != nil {
				out.Request = r
			}
			return out, err
		})).CreatePayment(t.Context(), c, req)
		return pay, target, err
	}
	redirect := func(to string) func() (*http.Response, error) {
		return func() (*http.Response, error) {
			r := reply(302, "")
			r.Header.Set("Location", to)
			return r, nil
		}
	}
	pay, target, err := create(cfg, redirect(link(testForm, good)))
	if err != nil || pay != (gateway.Payment{PayURL: link(testForm, good), ProviderOrderID: "PAY1"}) || target != "POST https://pay-sandbox.sepay.vn/v1/checkout/init" {
		t.Fatal(pay, target, err)
	}
	if sent.Get("signature") != "p8l5qr6rbmiFXPZhL1kkb7PE4ItuP5ZMzP0y8YGlFdM=" || strings.Contains(sent.Encode(), "khach-bi-mat") || sent.Get("success_url") != req.ReturnURL {
		t.Error(sent)
	}
	if _, target, err = create(config("endpoint", liveURL), redirect(link(liveForm, good))); err != nil || target != "POST https://pay.sepay.vn/v1/checkout/init" {
		t.Error(target, err)
	}
	for name, to := range map[string]string{"nơi khác": link("https://evil.example", good), "http": link("http://pay-sandbox.sepay.vn", good), "đơn vị khác": link(testForm, with("merchant", "M2")),
		"đơn khác": link(testForm, with("order_invoice_number", "1")), "số tiền khác": link(testForm, with("order_amount", "1")), "không có": ""} {
		if pay, _, err := create(cfg, redirect(to)); err == nil {
			t.Error(name, pay)
		}
	}
	if _, _, err := create(cfg, func() (*http.Response, error) { return reply(200, "<html>lỗi</html>"), nil }); !rejected(err, "HTTP 200") {
		t.Error("sai chữ ký", err)
	}
	if _, _, err := create(cfg, func() (*http.Response, error) { return reply(502, ""), nil }); err == nil || rejected(err, "HTTP 502") {
		t.Error("lỗi máy chủ không phải là từ chối", err)
	}
	if _, _, err := create(cfg, func() (*http.Response, error) { return nil, io.ErrUnexpectedEOF }); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error(err)
	}
	if _, target, err := create(config("endpoint", "https://evil.example"), nil); err == nil || target != "" {
		t.Error("gửi khoá tới nơi lạ", target, err)
	}
	if _, err := New(false).CreatePayment(nilC, cfg, req); err == nil {
		t.Error("thiếu context")
	}
}

func detail(status string, txs ...string) string {
	return fmt.Sprintf(`{"data":{"id":"u","order_id":"PAY1","order_invoice_number":%q,"order_status":%q,"order_amount":"100000.00","order_currency":"VND","transactions":[%s]}}`, ref, status, strings.Join(txs, ","))
}

func tx(id, method, typ, status string, amount int) string {
	return fmt.Sprintf(`{"id":%q,"payment_method":%q,"transaction_type":%q,"transaction_status":%q,"transaction_amount":"%d","transaction_currency":"VND"}`, id, method, typ, status, amount)
}

var (
	card = tx("t1", "CARD", "PAYMENT", "APPROVED", 100000)
	bank = tx("t1", "BANK_TRANSFER", "PAYMENT", "APPROVED", 100000)
	void = tx("t2", "CARD", "VOID", "APPROVED", 100000)
)

func TestQuery(t *testing.T) {
	p := NewWith(false, fake(func(r *http.Request) (*http.Response, error) {
		if u, pw, _ := r.BasicAuth(); u != "MERCHANT_123" || pw != "spsk_test_abc" || r.Method != "GET" || r.URL.String() != testURL+"/v1/order/detail/"+ref {
			t.Error(r.Method, r.URL, u)
		}
		return reply(200, detail("CAPTURED", bank)), nil
	}))
	if r, err := p.Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); err != nil || r != (gateway.Result{Ref: ref, ProviderTxnID: "PAY1", Status: gateway.StatusPaid, Amount: 100000, Currency: "VND", RawCode: "CAPTURED"}) {
		t.Fatal(r, err)
	}
	for name, c := range map[string]struct {
		body     string
		refunded int64
		want     gateway.Status
		amount   int64
	}{
		"chưa trả": {detail("AUTHENTICATION_NOT_NEEDED"), 0, gateway.StatusPending, 0},
		"thẻ bị từ chối, còn trả lại": {detail("FAILED", tx("t1", "CARD", "PAYMENT", "DECLINED", 100000)), 0, gateway.StatusPending, 0},
		"đã huỷ":                         {detail("CANCELLED"), 0, gateway.StatusFailed, 0},
		"đã huỷ nhưng có tiền":           {detail("CANCELLED", bank), 0, gateway.StatusPaid, 100000},
		"trả thiếu":                      {detail("CAPTURED", tx("t1", "BANK_TRANSFER", "PAYMENT", "APPROVED", 4000)), 0, gateway.StatusPaid, 4000},
		"đã hoàn qua app":                {detail("CANCELLED", card, void), 100000, gateway.StatusPaid, 100000},
		"lần huỷ không thành thì bỏ qua": {detail("CAPTURED", card, tx("t2", "CARD", "VOID", "DECLINED", 100000)), 0, gateway.StatusPaid, 100000},
	} {
		if r, err := answer(200, c.body).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref, Refunded: c.refunded}); err != nil || r.Status != c.want || r.Amount != c.amount {
			t.Error(name, r, err)
		}
	}
	if _, err := answer(200, detail("CANCELLED", card, void)).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); !errors.Is(err, gateway.ErrReversed) {
		t.Error("huỷ ở nơi khác", err)
	}
	if r, err := answer(404, `{"status":404,"error":404,"messages":{"error":"Not Found"}}`).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); err != nil || r.Status != gateway.StatusNotFound {
		t.Error(r, err)
	}
	for name, body := range map[string]string{"không JSON": "x", "rỗng": "{}", "đơn khác": strings.ReplaceAll(detail("CAPTURED", card), ref, "1"), "tiền tệ khác": strings.ReplaceAll(detail("CAPTURED", card), "VND", "USD"),
		"thiếu mã": detail("CAPTURED", tx("", "CARD", "PAYMENT", "APPROVED", 1)), "đã thu mà không có giao dịch": detail("CAPTURED"), "số tiền lẻ": strings.ReplaceAll(detail("CAPTURED", card), ".00", ".50")} {
		if r, err := answer(200, body).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); err == nil {
			t.Error(name, r)
		}
	}
}

func TestCall(t *testing.T) {
	call := func(ctx context.Context, p *Provider, c gateway.Config, body any) error {
		var out struct{}
		return p.call(ctx, c, "POST", "/x", body, &out)
	}
	if err := call(t.Context(), answer(401, `{"status":401,"error":401,"messages":{"error":"Unauthorized"}}`), cfg, nil); !rejected(err, "401") || !strings.Contains(err.Error(), "Unauthorized") {
		t.Error(err)
	}
	if err := call(t.Context(), answer(422, `{"message":"không được"}`), cfg, nil); !rejected(err, "422") || !strings.Contains(err.Error(), "không được") {
		t.Error(err)
	}
	for name, err := range map[string]error{
		"404 của proxy":   call(t.Context(), answer(404, "<html>"), cfg, nil),
		"500":             call(t.Context(), answer(500, `{}`), cfg, nil),
		"địa chỉ lạ":      call(t.Context(), answer(200, `{}`), config("endpoint", "https://evil.example"), nil),
		"body không được": call(t.Context(), answer(200, `{}`), cfg, func() {}),
		"thiếu context":   call(nilC, answer(200, `{}`), cfg, nil),
		"mạng":            call(t.Context(), NewWith(false, fake(func(*http.Request) (*http.Response, error) { return nil, io.EOF })), cfg, nil),
		"đứt giữa chừng": call(t.Context(), NewWith(false, fake(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
		})), cfg, nil),
	} {
		if r, ok := errors.AsType[*gateway.Rejection](err); err == nil || ok {
			t.Error(name, err, r)
		}
	}
}

// Mẫu IPN lấy từ tài liệu, chỉ đổi mã đơn.
const ipn = `{"timestamp":1759134682,"notification_type":"ORDER_PAID","order":{"id":"e2c195be-c721-47eb-b323-99ab24e52d85","order_id":"NQD-68DA43D73C1A5","order_status":"CAPTURED","order_currency":"VND","order_amount":"100000.00","order_invoice_number":"270102000000001","custom_data":[],"order_description":"Test payment"},"transaction":{"id":"384c66dd-41e6-4316-a544-b4141682595c","payment_method":"BANK_TRANSFER","transaction_id":"68da43da2d9de","transaction_type":"PAYMENT","transaction_date":"2025-09-29 15:31:22","transaction_status":"APPROVED","transaction_amount":"100000","transaction_currency":"VND","card_number":null},"customer":null,"agreement":null}`

func TestWebhook(t *testing.T) {
	parse := func(c gateway.Config, key, body string) (gateway.Result, error) {
		return New(false).ParseWebhook(c, gateway.WebhookRequest{Header: http.Header{"X-Secret-Key": {key}}, Body: []byte(body)})
	}
	const key = "khoa-ipn-rat-dai-1"
	want := gateway.Result{Ref: ref, ProviderTxnID: "NQD-68DA43D73C1A5", Status: gateway.StatusPaid, Amount: 100000, Currency: "VND", RawCode: "CAPTURED", Unsigned: true}
	if r, err := parse(cfg, key, ipn); err != nil || r != want {
		t.Fatal(r, err)
	}
	want.Status, want.Reversal = gateway.StatusPending, true
	if r, err := parse(cfg, key, strings.Replace(ipn, "ORDER_PAID", "TRANSACTION_VOID", 1)); err != nil || r != want {
		t.Error(r, err)
	}
	if _, err := parse(cfg, key, strings.Replace(ipn, "ORDER_PAID", "MOI", 1)); !errors.Is(err, gateway.ErrIgnored) {
		t.Error(err)
	}
	for _, k := range []string{"", "sai", key + "1"} {
		if _, err := parse(cfg, k, ipn); !errors.Is(err, gateway.ErrInvalidSignature) {
			t.Error(k, err)
		}
	}
	if _, err := parse(config("ipn_secret", ""), "", ipn); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("kênh thiếu khoá phải từ chối mọi IPN", err)
	}
	for _, body := range []string{"x", strings.Replace(ipn, ref, "", 1)} {
		if _, err := parse(cfg, key, body); err == nil || errors.Is(err, gateway.ErrIgnored) {
			t.Error(body, err)
		}
	}
	for o, code := range map[gateway.Outcome]int{gateway.OutcomeOK: 200, gateway.OutcomeNotFound: 200, gateway.OutcomeError: 500, gateway.OutcomeInvalidSignature: 401, gateway.OutcomeBadRequest: 400} {
		if r := New(false).WebhookReply(o); r.Status != code || (code == 200) != strings.Contains(r.Body, "true") {
			t.Error(o, r)
		}
	}
}
