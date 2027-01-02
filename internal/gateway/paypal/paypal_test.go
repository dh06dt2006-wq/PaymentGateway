package paypal

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	ref     = "270102123456789"
	orderID = "5O190127TN364715T"
	txnID   = "3C679366HH908993F"
)

var (
	values = map[string]string{"client_id": "ID", "client_secret": "SECRET", "webhook_id": hookID, "endpoint": testURL}
	cfg    = gateway.NewConfig(values)
	query  = gateway.QueryRequest{Ref: ref, ProviderOrderID: orderID, Currency: "USD"}
)

func with(k, v string) gateway.Config {
	m := maps.Clone(values)
	m[k] = v
	return gateway.NewConfig(m)
}

type answer struct {
	status int
	body   string
}

// fake là PayPal giả: trả lời theo "METHOD /đường-dẫn", nhiều câu trả lời thì lần lượt.
type fake struct {
	*testing.T
	answers map[string][]answer
	sent    []*http.Request
	bodies  []string
	tokens  int
}

func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}
	if r.URL.Host != "api-m.sandbox.paypal.com" || r.URL.Scheme != "https" {
		f.Errorf("gọi ra ngoài PayPal: %s", r.URL)
	}
	key := r.Method + " " + r.URL.RequestURI()
	a := answer{200, `{"access_token":"T","expires_in":32400}`}
	if list := f.answers[key]; len(list) > 0 {
		a = list[0]
		if len(list) > 1 {
			f.answers[key] = list[1:]
		}
	} else if r.URL.Path != "/v1/oauth2/token" {
		f.Errorf("yêu cầu không mong đợi: %s", key)
	}
	if r.URL.Path == "/v1/oauth2/token" {
		f.tokens++
		if u, p, _ := r.BasicAuth(); u != "ID" || p != "SECRET" || body != "grant_type=client_credentials" {
			f.Error("xin mã truy cập sai cách", u, p, body)
		}
	} else if !strings.HasPrefix(r.URL.Path, "/v1/notifications/certs/") {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer T") {
			f.Error("thiếu mã truy cập")
		}
		f.sent, f.bodies = append(f.sent, r), append(f.bodies, body)
	}
	switch a.status {
	case 0:
		return nil, io.EOF
	case -1:
		return &http.Response{StatusCode: 200, Body: io.NopCloser(broken{}), Request: r}, nil
	}
	return &http.Response{StatusCode: a.status, Header: http.Header{"Location": {"https://evil.example"}}, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}, nil
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func sandbox(t *testing.T, answers map[string][]answer) (*Provider, *fake) {
	f := &fake{T: t, answers: answers}
	return NewWith(false, f), f
}

func one(key string, status int, body string) map[string][]answer {
	return map[string][]answer{key: {{status, body}}}
}

func code(err error) string {
	if r, ok := errors.AsType[*gateway.Rejection](err); ok {
		return r.Code
	}
	return ""
}

const getOrder, doCapture, create = "GET /v2/checkout/orders/" + orderID, "POST /v2/checkout/orders/" + orderID + "/capture", "POST /v2/checkout/orders"

func orderBody(status, captures, refunds string) string {
	return `{"id":"` + orderID + `","intent":"CAPTURE","status":"` + status + `","purchase_units":[{"custom_id":"` + ref + `","payments":{"captures":[` + captures + `],"refunds":[` + refunds + `]}}]}`
}

func captureBody(status string) string {
	return `{"id":"` + txnID + `","status":"` + status + `","amount":{"currency_code":"USD","value":"12.05"},"supplementary_data":{"related_ids":{"order_id":"` + orderID + `"}}}`
}

func refusal(issue string) string {
	return `{"name":"UNPROCESSABLE_ENTITY","message":"m","details":[{"issue":"` + issue + `","description":"d"}]}`
}

func TestCreate(t *testing.T) {
	req := gateway.PaymentRequest{Ref: ref, Amount: 1205, Currency: "USD", ReturnURL: "https://pay.shop.example/return/" + ref, Description: "bí mật"}
	// Câu trả lời mẫu trong tài liệu, đổi tên miền sang bản thử.
	const good = `{"id":"5O190127TN364715T","status":"PAYER_ACTION_REQUIRED","payment_source":{"paypal":{}},"links":[{"href":"https://api-m.paypal.com/v2/checkout/orders/5O190127TN364715T","rel":"self","method":"GET"},{"href":"https://www.sandbox.paypal.com/checkoutnow?token=5O190127TN364715T","rel":"payer-action","method":"GET"}]}`
	p, f := sandbox(t, one(create, 200, good))
	for range 2 {
		if r, err := p.CreatePayment(t.Context(), cfg, req); err != nil || r != (gateway.Payment{PayURL: "https://www.sandbox.paypal.com/checkoutnow?token=" + orderID, ProviderOrderID: orderID}) {
			t.Fatal(r, err)
		}
	}
	var in struct {
		Intent string
		Units  []struct {
			CustomID  string `json:"custom_id"`
			InvoiceID string `json:"invoice_id"`
			Amount    money
		} `json:"purchase_units"`
		Source struct {
			PayPal struct {
				Context map[string]string `json:"experience_context"`
			}
		} `json:"payment_source"`
	}
	if err := json.Unmarshal([]byte(f.bodies[0]), &in); err != nil {
		t.Fatal(err)
	}
	if in.Intent != "CAPTURE" || in.Units[0].CustomID != ref || in.Units[0].InvoiceID != ref || in.Units[0].Amount != (money{"USD", "12.05"}) ||
		in.Source.PayPal.Context["return_url"] != req.ReturnURL || strings.Contains(f.bodies[0], "bí mật") {
		t.Error(f.bodies[0])
	}
	if h := f.sent[0].Header; h.Get("PayPal-Request-Id") != "order-"+ref || h.Get("Prefer") == "" || f.tokens != 1 {
		t.Error(h, "số lần xin mã truy cập:", f.tokens)
	}
	if _, err := p.CreatePayment(t.Context(), with("webhook_id", ""), req); code(err) != "config" {
		t.Error("chưa có Webhook ID mà vẫn tạo được đơn", err)
	}
	for name, a := range map[string]answer{"tên miền lạ": {200, strings.Replace(good, "www.sandbox.paypal.com", "www.paypal.com.evil.example", 1)}, "không mã hoá": {200, strings.Replace(good, "https://www.s", "http://www.s", 1)},
		"không có link": {200, `{"id":"5O190127TN364715T"}`}, "không phải JSON": {200, "x"}, "máy chủ lỗi": {500, "{}"}, "đang chạy": {409, "{}"}, "chuyển hướng": {302, ""}, "mất kết nối": {0, ""}, "đứt giữa chừng": {-1, ""}} {
		p, _ := sandbox(t, one(create, a.status, a.body))
		if r, err := p.CreatePayment(t.Context(), cfg, req); err == nil || code(err) != "" {
			t.Error(name, r, err)
		}
	}
	p, _ = sandbox(t, one(create, 422, refusal("DUPLICATE_INVOICE_ID")))
	if _, err := p.CreatePayment(t.Context(), cfg, req); code(err) != "DUPLICATE_INVOICE_ID" {
		t.Error(err)
	}
	p, _ = sandbox(t, one(create, 200, strings.ReplaceAll(good, "www.sandbox.paypal.com", "www.paypal.com")))
	if _, err := p.CreatePayment(t.Context(), cfg, req); err == nil {
		t.Error("bản thử không được đưa khách sang trang thật")
	}
	live := NewWith(true, liveOnly{t, strings.ReplaceAll(good, "www.sandbox.paypal.com", "www.paypal.com")})
	if r, err := live.CreatePayment(t.Context(), with("endpoint", liveURL), req); err != nil || !strings.HasPrefix(r.PayURL, "https://www.paypal.com/") {
		t.Error(r, err)
	}
}

type liveOnly struct {
	*testing.T
	body string
}

func (l liveOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api-m.paypal.com" {
		l.Error(r.URL)
	}
	b := l.body
	if r.URL.Path == "/v1/oauth2/token" {
		b = `{"access_token":"T","expires_in":1}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b)), Request: r}, nil
}

func TestQuery(t *testing.T) {
	paid := gateway.Result{Ref: ref, ProviderTxnID: txnID, Status: gateway.StatusPaid, Amount: 1205, Currency: "USD"}
	state := func(s gateway.Status, raw string, approved bool) gateway.Result {
		return gateway.Result{Ref: ref, Status: s, RawCode: raw, Approved: approved}
	}
	done := func(raw string) gateway.Result { r := paid; r.RawCode = raw; return r }
	for body, want := range map[string]gateway.Result{
		orderBody("PAYER_ACTION_REQUIRED", "", ""):                                                state(gateway.StatusPending, "PAYER_ACTION_REQUIRED", false),
		orderBody("CREATED", "", ""):                                                              state(gateway.StatusPending, "CREATED", false),
		orderBody("APPROVED", "", ""):                                                             state(gateway.StatusPending, "APPROVED", true),
		orderBody("APPROVED", captureBody("DECLINED"), ""):                                        state(gateway.StatusPending, "DECLINED", true),
		orderBody("VOIDED", "", ""):                                                               state(gateway.StatusFailed, "VOIDED", false),
		orderBody("COMPLETED", "", ""):                                                            state(gateway.StatusPending, "COMPLETED", false),
		orderBody("COMPLETED", captureBody("PENDING"), ""):                                        state(gateway.StatusPending, "PENDING", false),
		orderBody("COMPLETED", captureBody("DECLINED"), ""):                                       state(gateway.StatusFailed, "DECLINED", false),
		orderBody("COMPLETED", captureBody("FAILED"), ""):                                         state(gateway.StatusFailed, "FAILED", false),
		orderBody("COMPLETED", captureBody("COMPLETED"), ""):                                      done("COMPLETED"),
		orderBody("COMPLETED", captureBody("REFUNDED"), ""):                                       done("REFUNDED"),
		orderBody("COMPLETED", captureBody("PARTIALLY_REFUNDED")+","+captureBody("DECLINED"), ""): done("PARTIALLY_REFUNDED"),
	} {
		p, _ := sandbox(t, one(getOrder, 200, body))
		if r, err := p.Query(t.Context(), cfg, query); err != nil || r != want {
			t.Errorf("%s\n%+v %v", body, r, err)
		}
	}
	good := orderBody("COMPLETED", captureBody("COMPLETED"), "")
	for _, body := range []string{"x", "{}", orderBody("LẠ", "", ""), orderBody("COMPLETED", captureBody("LẠ"), ""), orderBody("COMPLETED", captureBody("COMPLETED")+","+captureBody("COMPLETED"), ""),
		strings.Replace(good, orderID, "5O190127TN364715X", 1), strings.Replace(good, `"intent":"CAPTURE"`, `"intent":"AUTHORIZE"`, 1), strings.Replace(good, "12.05", "0.00", 1),
		strings.Replace(good, "12.05", "12.5", 1), strings.Replace(good, "12.05", "1e3", 1), strings.Replace(good, "USD", "EUR", 1), strings.Replace(good, txnID, "", 1)} {
		p, _ := sandbox(t, one(getOrder, 200, body))
		if r, err := p.Query(t.Context(), cfg, query); err == nil {
			t.Error("chấp nhận", body, r)
		}
	}
	p, _ := sandbox(t, one(getOrder, 404, `{"name":"RESOURCE_NOT_FOUND","message":"m","details":[{"issue":"INVALID_RESOURCE_ID"}]}`))
	if r, err := p.Query(t.Context(), cfg, query); err != nil || r.Status != gateway.StatusNotFound || r.Ref != ref {
		t.Error(r, err)
	}
	if _, err := p.Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); err == nil {
		t.Error("chưa có mã đơn")
	}
}

func TestCapture(t *testing.T) {
	p, f := sandbox(t, one(doCapture, 201, orderBody("COMPLETED", captureBody("COMPLETED"), "")))
	if r, err := p.Capture(t.Context(), cfg, query); err != nil || r.Status != gateway.StatusPaid || r.Amount != 1205 || r.Ref != ref || f.sent[0].Header.Get("PayPal-Request-Id") != "capture-"+ref {
		t.Error(r, err)
	}
	for _, issue := range []string{"INSTRUMENT_DECLINED", "PAYER_ACTION_REQUIRED"} {
		p, _ = sandbox(t, one(doCapture, 422, refusal(issue)))
		if r, err := p.Capture(t.Context(), cfg, query); err != nil || r.Status != gateway.StatusFailed || r.RawCode != issue || r.Ref != ref {
			t.Error(r, err)
		}
	}
	p, _ = sandbox(t, map[string][]answer{doCapture: {{422, refusal("ORDER_ALREADY_CAPTURED")}}, getOrder: {{200, orderBody("COMPLETED", captureBody("COMPLETED"), "")}}})
	if r, err := p.Capture(t.Context(), cfg, query); err != nil || r.Status != gateway.StatusPaid {
		t.Error("trang quay về và webhook cùng thu một lúc", r, err)
	}
	for name, a := range map[string]answer{"lỗi lạ chưa chắc là chưa thu": {422, refusal("LẠ")}, "lỗi máy chủ": {500, "{}"}, "đơn khác": {201, "{}"}} {
		p, _ = sandbox(t, one(doCapture, a.status, a.body))
		if r, err := p.Capture(t.Context(), cfg, query); err == nil {
			t.Error(name, r)
		}
	}
	if _, err := p.Capture(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); err == nil {
		t.Error("chưa có mã đơn")
	}
}

func TestToken(t *testing.T) {
	const ask = "POST /v1/oauth2/token"
	good := orderBody("CREATED", "", "")
	p, f := sandbox(t, map[string][]answer{getOrder: {{401, `{"error":"invalid_token"}`}, {200, good}}})
	if _, err := p.Query(t.Context(), cfg, query); err != nil || f.tokens != 2 {
		t.Error("mã bị thu hồi sớm thì xin mã mới", err, f.tokens)
	}
	p, f = sandbox(t, one(getOrder, 401, `{"error":"invalid_token","error_description":"d"}`))
	if _, err := p.Query(t.Context(), cfg, query); code(err) != "invalid_token" || f.tokens != 2 {
		t.Error("không được thử mãi", err, f.tokens)
	}
	p, f = sandbox(t, map[string][]answer{getOrder: {{200, good}}, ask: {{200, `{"access_token":"T1","expires_in":1}`}, {200, `{"access_token":"T2","expires_in":9000}`}}})
	for range 3 {
		if _, err := p.Query(t.Context(), cfg, query); err != nil {
			t.Error(err)
		}
	}
	if f.tokens != 2 || len(p.tokens) != 1 {
		t.Error("mã sắp hết hạn phải được thay", f.tokens, len(p.tokens))
	}
	// Câu trả lời thật của sandbox khi sai khoá.
	p, _ = sandbox(t, one(ask, 401, `{"error":"invalid_client","error_description":"Client Authentication failed"}`))
	if _, err := p.Query(t.Context(), cfg, query); code(err) != "invalid_client" {
		t.Error(err)
	}
	for name, a := range map[string]answer{"mất kết nối": {0, ""}, "không có mã": {200, "{}"}, "không phải JSON": {502, "x"}} {
		p, _ = sandbox(t, one(ask, a.status, a.body))
		if _, err := p.Query(t.Context(), cfg, query); err == nil || code(err) != "" {
			t.Error(name, err)
		}
	}
}

func TestConfig(t *testing.T) {
	for _, prod := range []bool{false, true} {
		info := New(prod).Info()
		in := map[string]string{"client_id": "a", "client_secret": "b", "webhook_id": "0NH55953DH663215D"}
		if set, sec, err := info.SplitConfig(in, nil); err != nil || (set["endpoint"] == liveURL) != prod || sec["client_secret"] != "b" || set["client_secret"] != "" {
			t.Error(set, sec, err)
		}
	}
	if New(true).checkEndpoint(testURL) == nil || New(false).checkEndpoint("https://evil.example") == nil || New(true).checkEndpoint(liveURL) != nil {
		t.Error("địa chỉ API")
	}
	if checkWebhookID("a b") == nil || checkWebhookID("") == nil {
		t.Error("Webhook ID")
	}
	p, _ := sandbox(t, nil)
	if _, err := p.Query(t.Context(), with("endpoint", "https://evil.example"), query); err == nil {
		t.Error("gửi khoá tới nơi lạ")
	}
	var nilC interface {
		Deadline() (time.Time, bool)
		Done() <-chan struct{}
		Err() error
		Value(any) any
	}
	if _, err := p.token(nilC, cfg, true); err == nil {
		t.Error("thiếu context")
	}
	if _, err := p.cert(nilC, testURL); err == nil {
		t.Error("thiếu context")
	}
	p.tokens[tokenKey(cfg)] = token{"T", time.Now().Add(time.Hour)}
	if err := p.call(nilC, cfg, "GET", "/", "", nil, nil); err == nil {
		t.Error("thiếu context")
	}
	if err := p.call(t.Context(), cfg, "POST", "/", "", func() {}, nil); err == nil {
		t.Error("nội dung không thành JSON được")
	}
	if toMoney(5, "USD").Value != "0.05" || toMoney(100000, "USD").Value != "1000.00" {
		t.Error("đổi cent")
	}
}
