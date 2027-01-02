package momo

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const ref = "261225000000001"

var (
	cfg = gateway.NewConfig(map[string]string{"partner_code": "MOMOTEST", "access_key": "ACCESS", "secret_key": "SECRET", "endpoint": testURL})
	at  = time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	req = gateway.PaymentRequest{Ref: ref, Amount: 50000, Currency: "VND", ReturnURL: "https://pay.shop.example/return/" + ref,
		NotifyURL: "https://pay.shop.example/webhooks/u1", CreatedAt: at, ExpiresAt: at.Add(15 * time.Minute)}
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

// Chữ ký mẫu do gói npm momo-payment 0.2.2 sinh ra hoặc xác nhận là đúng.
func TestCreate(t *testing.T) {
	const ok = `{"partnerCode":"MOMOTEST","orderId":"261225000000001","amount":50000,"resultCode":0,"message":"ok","payUrl":"https://test-payment.momo.vn/v2/pay?t=1"}`
	var sent map[string]any
	var target string
	p := NewWith(false, fake(func(r *http.Request) (int, string) {
		target = r.Method + " " + r.URL.String()
		json.NewDecoder(r.Body).Decode(&sent)
		return 200, ok
	}))
	pay, err := p.CreatePayment(t.Context(), cfg, req)
	if err != nil || pay.PayURL != "https://test-payment.momo.vn/v2/pay?t=1" || target != "POST https://test-payment.momo.vn/v2/gateway/api/create" {
		t.Fatal(pay, err, target)
	}
	if sent["signature"] != "ca35a9c62d05d7d8db14a53a855795baa5c60cc67972dbed1d59e033fc429dd9" || sent["amount"] != 50000.0 || sent["orderExpireTime"] != 15.0 || sent["accessKey"] != nil {
		t.Error(sent)
	}
	for name, body := range map[string]string{
		"trang giả":    strings.Replace(ok, "test-payment.momo.vn", "evilmomo.vn", 1),
		"http":         strings.Replace(ok, "https", "http", 1),
		"sai số tiền":  strings.Replace(ok, `"amount":50000`, `"amount":5000`, 1),
		"đơn khác":     strings.Replace(ok, ref, "1", 1),
		"thiếu link":   `{"orderId":"261225000000001","amount":50000,"resultCode":0}`,
		"không phải J": "<html>",
	} {
		if _, err := answer(200, body).CreatePayment(t.Context(), cfg, req); err == nil {
			t.Error("chấp nhận", name)
		}
	}
	_, err = answer(400, `{"resultCode":22,"message":"ngoài mức"}`).CreatePayment(t.Context(), cfg, req)
	if r, ok := errors.AsType[*gateway.Rejection](err); !ok || r.Code != "22" {
		t.Error(err)
	}
}

const sdkIPN = `{"partnerCode":"MOMOTEST","orderId":"261225000000001","requestId":"261225000000001","amount":50000,"orderInfo":"Nap tien 261225000000001","orderType":"momo_wallet","transId":4088878653,"resultCode":0,"message":"Thành công.","payType":"qr","responseTime":1766631780000,"extraData":"","signature":"dbfc9ba1f7cf692e7074f2f3cab7dcbd7756ed20b476e5d49fa42913ebf32563"}`

func TestIPN(t *testing.T) {
	parse := func(p *Provider, body string) (gateway.Result, error) {
		return p.ParseWebhook(cfg, gateway.WebhookRequest{Method: "POST", Body: []byte(body)})
	}
	want := gateway.Result{Ref: ref, ProviderTxnID: "4088878653", Status: gateway.StatusPaid, Amount: 50000, Currency: "VND", RawCode: "0"}
	if r, err := parse(New(false), sdkIPN); err != nil || r != want {
		t.Fatal(r, err)
	}
	for _, bad := range []string{strings.Replace(sdkIPN, `"amount":50000`, `"amount":90000`, 1), strings.Replace(sdkIPN, `"signature"`, `"x"`, 1), "{}"} {
		if _, err := parse(New(false), bad); !errors.Is(err, gateway.ErrInvalidSignature) {
			t.Error(err, bad)
		}
	}
	if _, err := New(false).ParseWebhook(gateway.NewConfig(nil), gateway.WebhookRequest{Body: []byte("{}")}); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("khoá rỗng", err)
	}
	if _, err := parse(New(true), sdkIPN); err == nil {
		t.Error("production chấp nhận tiền thử")
	}
	for _, body := range []string{"", "null", "[]", "<"} {
		if _, err := parse(New(false), body); err == nil {
			t.Error("chấp nhận", body)
		}
	}
	signed := func(from, to string) string {
		m, _, _ := decode(strings.NewReader(strings.Replace(sdkIPN, from, to, 1)))
		m["signature"] = ipnSignature("ACCESS", "SECRET", m)
		b, _ := json.Marshal(m)
		return string(b)
	}
	for code, want := range map[string]gateway.Status{"1000": gateway.StatusPending, "1006": gateway.StatusFailed, "7002": gateway.StatusPending, "9000": gateway.StatusPending, "12345": gateway.StatusPending} {
		if r, err := parse(New(false), signed(`"resultCode":0`, `"resultCode":`+code)); err != nil || r.Status != want {
			t.Error(code, r, err)
		}
	}
	for _, body := range []string{signed("MOMOTEST", "KHAC"), signed(`"amount":50000`, `"amount":-1`), signed(`"amount":50000`, `"amount":1.5`)} {
		if _, err := parse(New(false), body); err == nil {
			t.Error("chấp nhận", body)
		}
	}
}

func TestQuery(t *testing.T) {
	q := gateway.QueryRequest{Ref: ref}
	const ok = `{"partnerCode":"MOMOTEST","orderId":"261225000000001","amount":50000,"transId":4088878653,"resultCode":0,"refundTrans":[]}`
	var sent map[string]string
	p := NewWith(false, fake(func(r *http.Request) (int, string) { json.NewDecoder(r.Body).Decode(&sent); return 200, ok }))
	r, err := p.query(t.Context(), cfg, q, "REQ1")
	if err != nil || r.Status != gateway.StatusPaid || r.Amount != 50000 || r.ProviderTxnID != "4088878653" || r.Ref != ref {
		t.Fatal(r, err)
	}
	if sent["signature"] != "4c656e6dcaa001f23e1c81e54575ee6d2b5faee7c58a4cda26c54947f3b9a53d" {
		t.Error("chữ ký khác SDK", sent)
	}
	for code, want := range map[string]gateway.Status{"1000": gateway.StatusPending, "7000": gateway.StatusPending, "1005": gateway.StatusFailed, "42": gateway.StatusNotFound,
		"9000": "", "11": "", "99": "", "10": ""} { // rỗng: phải báo lỗi, không kết luận
		for _, http := range []int{200, 400} {
			r, err := answer(http, strings.Replace(ok, `"resultCode":0`, `"resultCode":`+code, 1)).Query(t.Context(), cfg, q)
			if (err != nil) != (want == "") || r.Status != want {
				t.Error(code, http, r, err)
			}
		}
	}
	for name, body := range map[string]string{
		"đơn khác": strings.Replace(ok, ref, "1", 1), "đối tác khác": strings.Replace(ok, "MOMOTEST", "X", 1),
		"đã hoàn tiền": strings.Replace(ok, "[]", `[{"amount":1}]`, 1), "thiếu số tiền": strings.Replace(ok, `"amount":50000,`, "", 1), "không mã": "{}",
	} {
		if r, err := answer(200, body).Query(t.Context(), cfg, q); err == nil {
			t.Error("chấp nhận", name, r)
		}
	}
	if _, err := answer(500, ok).Query(t.Context(), cfg, q); err == nil {
		t.Error("chấp nhận HTTP 500")
	}
}

func TestEndpoint(t *testing.T) {
	for v, want := range map[string][2]bool{testURL: {true, false}, liveURL: {true, true}, liveURL + "/": {}, "http://payment.momo.vn": {}, "https://payment.momo.vn.evil.com": {}, "": {}} {
		for i, prod := range []bool{false, true} {
			if (New(prod).checkEndpoint(v) == nil) != want[i] {
				t.Error(v, prod)
			}
		}
	}
}
