package vnpay

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const (
	key    = "BIMATVNPAYTEST"
	ref    = "261225000000001"
	payURL = "https://sandbox.vnpayment.vn/paymentv2/vpcpay.html"
	apiURL = "https://sandbox.vnpayment.vn/merchant_webapi/api/transaction"
)

func config(api string) gateway.Config {
	return gateway.NewConfig(map[string]string{"tmn_code": "TESTTMN1", "hash_secret": key, "pay_url": payURL, "api_url": api})
}

var created = time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)

// Các chữ ký mẫu dưới đây do gói npm vnpay 2.5.2 sinh ra hoặc xác nhận là đúng.
func TestCreateMatchesSDK(t *testing.T) {
	pay, err := New(false).CreatePayment(t.Context(), config(apiURL), gateway.PaymentRequest{Ref: ref, Amount: 100000, ClientIP: "127.0.0.1",
		ReturnURL: "https://pay.shop.example/return/" + ref, CreatedAt: created, ExpiresAt: created.Add(15 * time.Minute)})
	want := payURL + "?vnp_Amount=10000000&vnp_Command=pay&vnp_CreateDate=20261225100000&vnp_CurrCode=VND&vnp_ExpireDate=20261225101500&vnp_IpAddr=127.0.0.1&vnp_Locale=vn&vnp_OrderInfo=Nap+tien+261225000000001&vnp_OrderType=other&vnp_ReturnUrl=https%3A%2F%2Fpay.shop.example%2Freturn%2F261225000000001&vnp_TmnCode=TESTTMN1&vnp_TxnRef=261225000000001&vnp_Version=2.1.0&vnp_SecureHash=b76b34bb5c3de89c394d3e3c19dff4a0b40953a4aa7f57fa8fbf2868f66a1bef58a29e14a46e987ffb2a436d2d0bd348a338cda16a15691375cb8cbc5134c0f0"
	if err != nil || pay.PayURL != want {
		t.Errorf("%v\n%s\n%s", err, pay.PayURL, want)
	}
}

const sdkIPN = "vnp_Amount=10000000&vnp_BankCode=NCB&vnp_BankTranNo=VNP14422574&vnp_CardType=ATM&vnp_OrderInfo=Nap+tien+261225000000001&vnp_PayDate=20261225100300&vnp_ResponseCode=00&vnp_TmnCode=TESTTMN1&vnp_TransactionNo=14422574&vnp_TransactionStatus=00&vnp_TxnRef=261225000000001&vnp_SecureHash=ab642db1ff7434fc946893466df446b4777399b2423e051ec13473cfac06f9b270c3d73949d32966fe02124708a60f3807f2179a1d9a8f0ed6881af17eddd508"

func parse(p *Provider, raw string) (gateway.Result, error) {
	q, _ := url.ParseQuery(raw)
	return p.ParseWebhook(config(apiURL), gateway.WebhookRequest{Method: "GET", Query: q})
}

func TestIPN(t *testing.T) {
	r, err := parse(New(false), sdkIPN)
	if err != nil || r.Status != gateway.StatusPaid || r.Amount != 100000 || r.Ref != ref || r.ProviderTxnID != "14422574" || r.Currency != "VND" {
		t.Fatal(r, err)
	}
	for _, bad := range []string{strings.Replace(sdkIPN, "10000000", "20000000", 1), sdkIPN + "&vnp_Extra=1", sdkIPN[:len(sdkIPN)-1], strings.Split(sdkIPN, "&vnp_SecureHash")[0], ""} {
		if _, err := parse(New(false), bad); !errors.Is(err, gateway.ErrInvalidSignature) {
			t.Errorf("%v: %s", err, bad)
		}
	}
	empty := url.Values{"vnp_Amount": {"100"}, "vnp_BankTranNo": {""}, "vnp_ResponseCode": {"24"}, "vnp_TmnCode": {"TESTTMN1"}, "vnp_TransactionStatus": {"02"}, "vnp_TxnRef": {ref}}.Encode()
	if r, err := parse(New(false), empty+"&vnp_SecureHash="+mac(key, empty)); err != nil || r.Status != gateway.StatusFailed {
		t.Error("tham số rỗng ký theo mã mẫu của VNPAY", r, err)
	}
	if _, err := parse(New(false), "vnp_Amount=1&"+sdkIPN); err == nil {
		t.Error("chấp nhận tham số lặp")
	}
	if _, err := parse(New(true), sdkIPN); err == nil {
		t.Error("production chấp nhận tiền từ sandbox")
	}
	for _, c := range []struct {
		code, status, amount, tmn string
		want                      gateway.Status // rỗng: lỗi
	}{
		{"00", "00", "10000000", "TESTTMN1", gateway.StatusPaid}, {"24", "02", "10000000", "TESTTMN1", gateway.StatusFailed},
		{"00", "02", "10000000", "TESTTMN1", gateway.StatusPending}, {"24", "00", "10000000", "TESTTMN1", gateway.StatusPending},
		{"07", "07", "10000000", "TESTTMN1", gateway.StatusPending}, {"07", "02", "10000000", "TESTTMN1", gateway.StatusPending},
		{"00", "", "10000000", "TESTTMN1", gateway.StatusPending}, {"00", "00", "10000050", "TESTTMN1", ""}, {"00", "00", "10000000", "KHAC", ""},
	} {
		q := url.Values{"vnp_Amount": {c.amount}, "vnp_ResponseCode": {c.code}, "vnp_TmnCode": {c.tmn}, "vnp_TransactionStatus": {c.status}, "vnp_TxnRef": {ref}, "vnp_TransactionNo": {"0"}}
		if c.status == "" {
			q.Del("vnp_TransactionStatus")
		}
		s := q.Encode()
		r, err := parse(New(false), s+"&vnp_SecureHash="+strings.ToUpper(mac(key, s)))
		if (err != nil) != (c.want == "") || r.Status != c.want || r.ProviderTxnID != "" {
			t.Errorf("%+v: %+v %v", c, r, err)
		}
	}
}

const sdkQuery = `{"vnp_ResponseId":"r1","vnp_Command":"querydr","vnp_ResponseCode":"00","vnp_Message":"Giao dịch thành công","vnp_TmnCode":"TESTTMN1","vnp_TxnRef":"261225000000001","vnp_Amount":"10000000","vnp_BankCode":"NCB","vnp_PayDate":"20261225100300","vnp_TransactionNo":"14422574","vnp_TransactionType":"01","vnp_TransactionStatus":"00","vnp_OrderInfo":"Nap tien 261225000000001","vnp_PromotionCode":"","vnp_PromotionAmount":"","vnp_SecureHash":"43da2fb0c79ea87f25ae02c26bec9b15f3f0e9892fa0f898a3344329a465abb6cd2415def365f32d851f2bf4e39cb08143c2fc7b24fb8278aac45d214e4de18c"}`

func ask(t *testing.T, status int, body string, sent *map[string]string) (gateway.Result, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sent != nil {
			json.NewDecoder(r.Body).Decode(sent)
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	return New(false).query(t.Context(), config(srv.URL), gateway.QueryRequest{Ref: ref, CreatedAt: created}, "REQ1", created.Add(10*time.Minute))
}

func TestQuery(t *testing.T) {
	var sent map[string]string
	r, err := ask(t, 200, sdkQuery, &sent)
	if err != nil || r.Status != gateway.StatusPaid || r.Amount != 100000 || r.ProviderTxnID != "14422574" || r.Ref != ref {
		t.Fatal(r, err)
	}
	if sent["vnp_SecureHash"] != "056aad6d34f58e8b2af1e99d540f3b32878cf397628212ab689ed030a65ae353d634772a0aba11ce814866549e1c8dfa1aa433d7693ee891a93d258cc1340cd6" {
		t.Errorf("chữ ký request khác SDK: %v", sent)
	}
	if r, err := ask(t, 200, `{"vnp_ResponseCode":"91","vnp_Message":"x"}`, nil); err != nil || r.Status != gateway.StatusNotFound {
		t.Error(r, err)
	}
	sign := func(from, to string) string {
		var m map[string]string
		json.Unmarshal([]byte(strings.Replace(sdkQuery, from, to, 1)), &m)
		m["vnp_SecureHash"] = mac(key, join(m, "vnp_ResponseId", "vnp_Command", "vnp_ResponseCode", "vnp_Message", "vnp_TmnCode", "vnp_TxnRef", "vnp_Amount", "vnp_BankCode",
			"vnp_PayDate", "vnp_TransactionNo", "vnp_TransactionType", "vnp_TransactionStatus", "vnp_OrderInfo", "vnp_PromotionCode", "vnp_PromotionAmount"))
		b, _ := json.Marshal(m)
		return string(b)
	}
	for s, want := range map[string]gateway.Status{"01": gateway.StatusPending, "02": gateway.StatusFailed, "04": gateway.StatusPending, "07": gateway.StatusPending} {
		if r, err := ask(t, 200, sign(`Status":"00"`, `Status":"`+s+`"`), nil); err != nil || r.Status != want {
			t.Error(s, r, err)
		}
	}
	for name, body := range map[string]string{
		"sai chữ ký":     strings.Replace(sdkQuery, "10000000", "90000000", 1),
		"giao dịch khác": sign(ref, "261225000000002"),
		"hoàn tiền":      sign(`Type":"01"`, `Type":"02"`),
		"đang hoàn":      sign(`Status":"00"`, `Status":"05"`),
		"lỗi 99":         `{"vnp_ResponseCode":"99","vnp_Message":"Unexpected error"}`,
		"không JSON":     "<html>",
	} {
		if r, err := ask(t, 200, body, nil); err == nil {
			t.Error("chấp nhận", name, r)
		}
	}
	if _, err := ask(t, 500, sdkQuery, nil); err == nil {
		t.Error("chấp nhận HTTP 500")
	}
}

func TestCheckURL(t *testing.T) {
	for u, want := range map[string]bool{payURL: true, "https://pay.vnpay.vn/vpcpay.html": true, "http://pay.vnpay.vn/x": false, "https://vnpay.vn.evil.com/": false,
		"https://evilvnpay.vn/": false, "https://a@pay.vnpay.vn/": false, "https://pay.vnpay.vn:8443/": false, "https://127.0.0.1/": false, "https://pay.vnpay.vn/x?a=1": false} {
		if err := New(false).checkURL(u); (err == nil) != want {
			t.Error(u, err)
		}
	}
	if New(true).checkURL(payURL) == nil || New(true).checkURL("https://pay.vnpay.vn/vpcpay.html") != nil {
		t.Error("luật production sai")
	}
}
