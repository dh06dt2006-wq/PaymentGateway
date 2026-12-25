package payos

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

const ref = "261225000000001"

var cfg = gateway.NewConfig(map[string]string{"client_id": "cid", "api_key": "apikey", "checksum_key": "ck"})

// Bộ mẫu lấy nguyên từ SDK chính thức, giấy phép ở testdata/LICENSE.payos.
func TestOfficialWebhookVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/webhook-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		ChecksumKey string
		Cases       []struct{ ID, Expect, Body string }
	}
	if err := json.Unmarshal(raw, &f); err != nil || len(f.Cases) != 26 {
		t.Fatal(len(f.Cases), err)
	}
	c := gateway.NewConfig(map[string]string{"checksum_key": f.ChecksumKey})
	for _, v := range f.Cases {
		_, err := New().ParseWebhook(c, gateway.WebhookRequest{Body: []byte(v.Body)})
		if accepted := err == nil || errors.Is(err, gateway.ErrIgnored); accepted != (v.Expect == "accept") {
			t.Errorf("%s: %v", v.ID, err)
		}
	}
}

// Ví dụ trong https://payos.vn/docs/tich-hop-webhook/kiem-tra-du-lieu-voi-signature
func TestDocumentedWebhook(t *testing.T) {
	body := `{"code":"00","desc":"success","success":true,"data":{"orderCode":123,"amount":3000,"description":"VQRIO123","accountNumber":"12345678",
		"reference":"TF230204212323","transactionDateTime":"2023-02-04 18:25:00","currency":"VND","paymentLinkId":"124c33293c43417ab7879e14c8d9eb18",
		"code":"00","desc":"Thành công","counterAccountBankId":"","counterAccountBankName":"","counterAccountName":"","counterAccountNumber":"",
		"virtualAccountName":"","virtualAccountNumber":""},"signature":"412e915d2871504ed31be63c8f62a149a4410d34c4c42affc9006ef9917eaa03"}`
	c := gateway.NewConfig(map[string]string{"checksum_key": "1a54716c8f0efb2744fb28b6e38b25da7f67a925d98bc1c18bd8faaecadd7675"})
	r, err := New().ParseWebhook(c, gateway.WebhookRequest{Body: []byte(body)})
	if err != nil || r.Ref != "123" || r.Amount != 3000 || r.ProviderTxnID != "TF230204212323" || r.Status != gateway.StatusPaid {
		t.Error(r, err)
	}
}

func signed(t *testing.T, data string) string {
	t.Helper()
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		t.Fatal(err)
	}
	s, err := canonical(m)
	if err != nil {
		t.Fatal(err)
	}
	return `{"code":"00","desc":"success","data":` + data + `,"signature":"` + mac("ck", s) + `"}`
}

func serve(t *testing.T, status int, body string, seen *[]byte) *Provider {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-client-id") != "cid" || r.Header.Get("x-api-key") != "apikey" {
			t.Error("thiếu header xác thực")
		}
		if seen != nil {
			*seen, _ = io.ReadAll(r.Body)
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return NewAt(srv.URL)
}

func TestCreate(t *testing.T) {
	req := gateway.PaymentRequest{Ref: ref, Amount: 100000, ReturnURL: "https://x/return/1?a=b&c", ExpiresAt: time.Unix(1800000000, 0)}
	ok := `{"orderCode":261225000000001,"amount":100000,"checkoutUrl":"https://pay.payos.vn/web/x","qrCode":"000201","paymentLinkId":"pl1","status":"PENDING"}`
	var sent []byte
	pay, err := serve(t, 200, signed(t, ok), &sent).CreatePayment(t.Context(), cfg, req)
	if err != nil || pay.PayURL != "https://pay.payos.vn/web/x" || pay.QRData != "000201" || pay.ProviderOrderID != "pl1" {
		t.Fatal(pay, err)
	}
	var b createBody
	json.Unmarshal(sent, &b)
	want := mac("ck", "amount=100000&cancelUrl=https://x/return/1?a=b&c&description=000000001&orderCode=261225000000001&returnUrl=https://x/return/1?a=b&c")
	if b.Signature != want || b.ExpiredAt != 1800000000 || b.Amount != 100000 {
		t.Errorf("%s", sent)
	}
	for name, body := range map[string]string{
		"sai chữ ký":  strings.Replace(signed(t, ok), "pl1", "pl2", 1),
		"sai số tiền": signed(t, strings.Replace(ok, "100000,", "1000,", 1)),
		"không JSON":  "<html>",
	} {
		if _, err := serve(t, 200, body, nil).CreatePayment(t.Context(), cfg, req); err == nil {
			t.Error("chấp nhận", name)
		}
	}
	_, err = serve(t, 200, `{"code":"214","desc":"Cổng không tồn tại"}`, nil).CreatePayment(t.Context(), cfg, req)
	if rej, ok := errors.AsType[*gateway.Rejection](err); !ok || rej.Code != "214" {
		t.Error(err)
	}
}

func TestQueryStatuses(t *testing.T) {
	for _, c := range []struct {
		status string
		paid   string
		want   gateway.Status // rỗng: phải báo lỗi
	}{
		{"PAID", "100000", gateway.StatusPaid}, {"PAID", "0", ""}, {"PENDING", "0", gateway.StatusPending}, {"PENDING", "40000", gateway.StatusPaid},
		{"PROCESSING", "100000", gateway.StatusPending}, {"UNDERPAID", "40000", gateway.StatusPaid}, {"EXPIRED", "0", gateway.StatusPending},
		{"EXPIRED", "40000", gateway.StatusPaid}, {"CANCELLED", "0", gateway.StatusFailed}, {"CANCELLED", "40000", gateway.StatusPaid},
		{"FAILED", "0", gateway.StatusFailed}, {"LA", "0", ""}, {"PAID", "1.5", ""},
	} {
		// Tên người chuyển có ký tự mà json của Go escape còn JavaScript thì không.
		body := signed(t, `{"id":"pl1","orderCode":261225000000001,"amount":100000,"amountPaid":`+c.paid+`,"status":"`+c.status+`","canceledAt":null,
			"transactions":[{"reference":"FT1","amount":`+c.paid+`,"counterAccountName":"A&B <C>"}]}`)
		r, err := serve(t, 200, body, nil).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref})
		if (err != nil) != (c.want == "") || r.Status != c.want || (err == nil && (r.Ref != ref || r.ProviderTxnID != "FT1")) {
			t.Errorf("%s/%s: %+v %v", c.status, c.paid, r, err)
		}
	}
	for _, code := range []int{302, 401, 500} {
		if r, err := serve(t, code, `{"code":"x"}`, nil).Query(t.Context(), cfg, gateway.QueryRequest{Ref: ref}); err == nil {
			t.Error(code, r)
		}
	}
}

// Chuỗi ký phải giống hệt JavaScript: payOS ký bằng JSON.stringify với khoá sắp xếp.
func TestCanonical(t *testing.T) {
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(`{"z":null,"b":[{"y":"A&B <C>","x":null}],"a":10,"c":"null","d":""}`))
	d.UseNumber()
	d.Decode(&m)
	if s, err := canonical(m); err != nil || s != `a=10&b=[{"x":null,"y":"A&B <C>"}]&c=&d=&z=` {
		t.Error(s, err)
	}
}
