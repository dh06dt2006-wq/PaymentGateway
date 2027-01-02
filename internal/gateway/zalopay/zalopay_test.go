package zalopay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	ref = "261225000000001"
	tid = "261225_261225000000001"
)

func config(key2 string) gateway.Config {
	return gateway.NewConfig(map[string]string{"app_id": "2553", "key1": "KEY1", "key2": key2, "endpoint": testURL})
}

var (
	cfg = config("KEY2")
	at  = time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	req = gateway.PaymentRequest{Ref: ref, Amount: 50000, Currency: "VND", AccountRef: "khach-bi-mat", ReturnURL: "https://pay.shop.example/return/" + ref,
		NotifyURL: "https://pay.shop.example/webhooks/u1", CreatedAt: at, ExpiresAt: at.Add(15 * time.Minute)}
)

type fake func(*http.Request) (int, string)

func (f fake) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body := f(r)
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func answer(code int, body string) *Provider {
	return NewWith(false, fake(func(*http.Request) (int, string) { return code, body }))
}

// record trả body và ghi lại những gì đã gửi.
func record(body string, target, sent *string) *Provider {
	return NewWith(false, fake(func(r *http.Request) (int, string) {
		b, _ := io.ReadAll(r.Body)
		*target, *sent = r.Method+" "+r.URL.String(), string(b)
		return 200, body
	}))
}

// mac mẫu tính từ chuỗi ký của gói npm pay-sandbox 0.1.2.
func TestCreate(t *testing.T) {
	const ok = `{"return_code":1,"return_message":"ok","sub_return_code":1,"order_url":"https://qcgateway.zalopay.vn/openinapp?order=x","qr_code":"000201"}`
	var target, sent string
	pay, err := record(ok, &target, &sent).CreatePayment(t.Context(), cfg, req)
	if err != nil || pay != (gateway.Payment{PayURL: "https://qcgateway.zalopay.vn/openinapp?order=x", QRData: "000201", ProviderOrderID: tid}) || target != "POST "+testURL+"/v2/create" {
		t.Fatal(pay, err, target)
	}
	for _, want := range []string{`"mac":"453b520334c5b90181c8e15e5293027224c8d396afab657bac768fe3783b9403"`, `"app_id":2553,`, `"app_time":1798167600000`,
		`"app_trans_id":"` + tid + `"`, `"expire_duration_seconds":900`, `"callback_url":"https://pay.shop.example/webhooks/u1"`} {
		if !strings.Contains(sent, want) {
			t.Error("thiếu", want, "trong", sent)
		}
	}
	if strings.Contains(sent, "KEY1") || strings.Contains(sent, "khach-bi-mat") {
		t.Error("lộ khoá hoặc mã tài khoản", sent)
	}
	short := req
	short.ExpiresAt = at.Add(time.Minute)
	if _, err := record(ok, &target, &sent).CreatePayment(t.Context(), cfg, short); err != nil || !strings.Contains(sent, `"expire_duration_seconds":300`) {
		t.Error(err, sent)
	}
	for _, body := range []string{strings.Replace(ok, "qcgateway.zalopay.vn", "evilzalopay.vn", 1), strings.Replace(ok, "https", "http", 1), `{"return_code":1}`, "{}", "<html>"} {
		if _, err := answer(200, body).CreatePayment(t.Context(), cfg, req); err == nil {
			t.Error("chấp nhận", body)
		}
	}
	// Phản hồi thật của sandbox khi sai khoá.
	_, err = answer(200, `{"return_code":2,"return_message":"Giao dịch thất bại","sub_return_code":-402,"sub_return_message":"Chữ ký không hợp lệ"}`).CreatePayment(t.Context(), cfg, req)
	if r, ok := errors.AsType[*gateway.Rejection](err); !ok || r.Code != "-402" || r.Message != "Chữ ký không hợp lệ" {
		t.Error(err)
	}
}

func hook(p *Provider, c gateway.Config, data string, key string, typ int) (gateway.Result, error) {
	b, _ := json.Marshal(map[string]any{"data": data, "mac": mac(key, data), "type": typ})
	return p.ParseWebhook(c, gateway.WebhookRequest{Method: "POST", Body: b})
}

// Callback mẫu trên docs.zalopay.vn/docs/specs/callback-api, ký bằng khoá demo công khai của app 2553.
const officialCallback = `{"data":"{\"app_id\":2553,\"app_trans_id\":\"200904_2553_1598435687208\",\"app_time\":1599189392817,\"app_user\":\"demo\",\"amount\":10000,\"embed_data\":\"{\\\"merchantinfo\\\":\\\"embeddata123\\\",\\\"promotioninfo\\\":\\\"\\\"}\",\"item\":\"[{\\\"itemid\\\":\\\"knb\\\",\\\"itemname\\\":\\\"kim nguyen bao\\\",\\\"itemprice\\\":198400,\\\"itemquantity\\\":1}]\",\"zp_trans_id\":200904000000389,\"server_time\":1599189413498,\"channel\":38,\"merchant_user_id\":\"7ZMSl3nEg5sOUJzOLSoUFT8xKNQVaLOLXHB--8Eytqc\",\"user_fee_amount\":0,\"discount_amount\":0}","mac":"d8d33baf449b31d7f9b94fa50d7c942c08cd4d83f28fa185557da21acb104f67","type":1}`

func TestCallback(t *testing.T) {
	demo := config("kLtgPl8HHhfvMuDHPwKfgfsY4Ydm9eIz")
	r, err := New(false).ParseWebhook(demo, gateway.WebhookRequest{Body: []byte(officialCallback)})
	if err != nil || r.Status != gateway.StatusPaid || r.Amount != 10000 || r.ProviderTxnID != "200904000000389" || r.Ref != "200904_2553_1598435687208" {
		t.Fatal(r, err)
	}
	if _, err := New(false).ParseWebhook(demo, gateway.WebhookRequest{Body: []byte(strings.Replace(officialCallback, "10000", "90000", 1))}); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("sửa số tiền", err)
	}

	data := `{"app_id":2553,"app_trans_id":"` + tid + `","amount":50000,"zp_trans_id":261225000000389}`
	want := gateway.Result{Ref: ref, ProviderTxnID: "261225000000389", Status: gateway.StatusPaid, Amount: 50000, Currency: "VND", RawCode: "1"}
	if r, err := hook(New(false), cfg, data, "KEY2", 1); err != nil || r != want {
		t.Error(r, err)
	}
	for name, key := range map[string]string{"key1": "KEY1", "khoá rỗng": ""} {
		if _, err := hook(New(false), cfg, data, key, 1); !errors.Is(err, gateway.ErrInvalidSignature) {
			t.Error(name, err)
		}
	}
	if _, err := hook(New(false), config(""), data, "", 1); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("kênh thiếu key2", err)
	}
	if _, err := hook(New(false), cfg, data, "KEY2", 3); !errors.Is(err, gateway.ErrIgnored) {
		t.Error("loại callback lạ", err)
	}
	if _, err := hook(New(true), cfg, data, "KEY2", 1); err == nil {
		t.Error("production chấp nhận tiền thử")
	}
	for _, bad := range []string{strings.Replace(data, "2553", "9", 1), strings.Replace(data, `"amount":50000`, `"amount":0`, 1),
		strings.Replace(data, `"amount":50000,`, "", 1), strings.Replace(data, `"zp_trans_id":261225000000389`, `"x":1`, 1), "null", "x"} {
		if r, err := hook(New(false), cfg, bad, "KEY2", 1); err == nil {
			t.Error("chấp nhận", bad, r)
		}
	}
}

func TestQuery(t *testing.T) {
	q := gateway.QueryRequest{Ref: ref}
	var target, sent string
	r, err := record(`{"return_code":1,"sub_return_code":1,"amount":50000,"zp_trans_id":261225000000389}`, &target, &sent).Query(t.Context(), cfg, q)
	if err != nil || r.Status != gateway.StatusPaid || r.Amount != 50000 || r.ProviderTxnID != "261225000000389" || r.Ref != ref || target != "POST "+testURL+"/v2/query" {
		t.Fatal(r, err, target)
	}
	if !strings.Contains(sent, `"mac":"c012a8fe58f50e22b408fd69f47be11734385d2b66cd6ae27db97da7dc8f8fb2"`) || strings.Contains(sent, "KEY1") {
		t.Error(sent)
	}
	for _, c := range []struct {
		code, sub int
		want      gateway.Status // rỗng: phải báo lỗi, không kết luận
	}{{3, 3, gateway.StatusPending}, {2, -101, gateway.StatusNotFound}, {2, -54, gateway.StatusFailed}, {2, -63, gateway.StatusPending}, {2, -1331, gateway.StatusPending},
		{2, -402, ""}, {2, -429, ""}, {2, -500, ""}, {2, -999, ""}, {2, 2, ""}, {9, 1, ""}, {1, 1, ""}, {0, 0, ""}} {
		r, err := answer(200, fmt.Sprintf(`{"return_code":%d,"sub_return_code":%d,"amount":0,"zp_trans_id":0}`, c.code, c.sub)).Query(t.Context(), cfg, q)
		if (err != nil) != (c.want == "") || r.Status != c.want {
			t.Errorf("%+v: %+v %v", c, r, err)
		}
	}
	if _, err := answer(500, `{"return_code":3}`).Query(t.Context(), cfg, q); err == nil {
		t.Error("chấp nhận HTTP 500")
	}
	if _, err := answer(200, "{}").Query(t.Context(), cfg, gateway.QueryRequest{Ref: "1"}); err == nil {
		t.Error("chấp nhận ref ngắn")
	}
}

func TestConfigChecks(t *testing.T) {
	for v, want := range map[string][2]bool{testURL: {true, false}, liveURL: {true, true}, liveURL + "/": {}, "http://openapi.zalopay.vn": {}, "https://openapi.zalopay.vn.evil.com": {}} {
		for i, prod := range []bool{false, true} {
			if (New(prod).checkEndpoint(v) == nil) != want[i] {
				t.Error(v, prod)
			}
		}
	}
	for v, want := range map[string]bool{"2553": true, "": false, "0": false, "-1": false, "+1": false, "1.5": false, "01": false, "a": false, "99999999999": false} {
		if (checkAppID(v) == nil) != want {
			t.Error(v)
		}
	}
}

func TestEdges(t *testing.T) {
	good := map[string]string{"app_id": "2553", "key1": "a", "key2": "b", "endpoint": liveURL}
	if _, _, err := New(true).Info().SplitConfig(good, nil); err != nil {
		t.Error(err)
	}
	p := answer(200, `{"return_code":1}`)
	short := req
	short.Ref = "1"
	if _, err := p.CreatePayment(t.Context(), cfg, short); err == nil {
		t.Error("ref ngắn")
	}
	if _, err := p.Refund(t.Context(), cfg, gateway.RefundRequest{Ref: "1", ProviderTxnID: "x"}); code(err) != "config" {
		t.Error(err)
	}
	if _, err := p.QueryRefund(t.Context(), cfg, gateway.RefundRequest{Ref: "1"}); err == nil {
		t.Error("ref ngắn")
	}
	refund := gateway.RefundRequest{Ref: "261225000000009", PaymentRef: ref, ProviderTxnID: "1", Amount: 1}
	if _, err := answer(502, "").Refund(t.Context(), cfg, refund); err == nil || code(err) != "" {
		t.Error("mất phản hồi không phải là từ chối", err)
	}
	if _, err := answer(502, "").QueryRefund(t.Context(), cfg, refund); err == nil {
		t.Error("lỗi máy chủ")
	}
	if r, err := answer(200, `{"return_code":1,"refund_id":77}`).Refund(t.Context(), cfg, refund); err != nil || r.ProviderRefundID != "77" {
		t.Error(r, err)
	}
	if _, err := hook(New(false), cfg, "x", "KEY2", 1); err == nil {
		t.Error("data không phải JSON")
	}
	if _, err := New(false).ParseWebhook(cfg, gateway.WebhookRequest{Body: []byte("x")}); err == nil {
		t.Error("body không phải JSON")
	}
	if r, err := hook(New(false), cfg, `{"app_id":2553,"app_trans_id":"la","amount":1,"zp_trans_id":2}`, "KEY2", 1); err != nil || r.Ref != "la" {
		t.Error("đơn của hệ thống khác", r, err)
	}
	for o, want := range map[gateway.Outcome]string{gateway.OutcomeOK: `:1,`, gateway.OutcomeAmountMismatch: `:1,`, gateway.OutcomeError: `:0,`, gateway.OutcomeInvalidSignature: `:2,`, gateway.OutcomeNotFound: `:2,`, gateway.OutcomeBadRequest: `:2,`} {
		if r := New(false).WebhookReply(o); r.Status != 200 || !strings.Contains(r.Body, want) {
			t.Error(o, r)
		}
	}
	if _, err := p.Query(t.Context(), gateway.NewConfig(map[string]string{"app_id": "1", "endpoint": "https://evil.example"}), gateway.QueryRequest{Ref: ref}); err == nil {
		t.Error("gửi khoá tới nơi lạ")
	}
	hops := 0
	if _, err := NewWith(false, redirecting{&hops}).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); err == nil || hops != 1 {
		t.Error("không được đi theo chuyển hướng", hops, err)
	}
	down := NewWith(false, failing{})
	if _, err := down.Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); !errors.Is(err, io.EOF) {
		t.Error(err)
	}
}

type failing struct{}

func (failing) RoundTrip(*http.Request) (*http.Response, error) { return nil, io.EOF }

type redirecting struct{ hops *int }

func (r redirecting) RoundTrip(req *http.Request) (*http.Response, error) {
	*r.hops++
	return &http.Response{StatusCode: 307, Header: http.Header{"Location": {"https://evil.example"}}, Body: http.NoBody, Request: req}, nil
}
