package web

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/crc32"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/paypal"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

const paypalHook, paypalCert = "0NH55953DH663215D", "/v1/notifications/certs/CERT-1"

type paypalOrder struct {
	status, capture, refunds string
	captured                 int
}

// fakePayPal giữ đơn như PayPal: khách đồng ý rồi mới thu được, và chỉ thu được một lần.
type fakePayPal struct {
	mu     sync.Mutex
	orders map[string]*paypalOrder // theo ref; mã đơn là "ORDER"+ref
	cert   string
	refuse string // lỗi của lệnh thu
	lost   bool   // thu xong nhưng mất phản hồi
}

func (f *fakePayPal) set(ref, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orders[ref].status = status
}

func (f *fakePayPal) count(ref string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.orders[ref].captured
}

func (f *fakePayPal) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	res := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	var in struct {
		CustomID string `json:"custom_id"`
		Units    []struct {
			CustomID string `json:"custom_id"`
		} `json:"purchase_units"`
		Amount struct{ Value string }
	}
	if r.Body != nil {
		json.NewDecoder(r.Body).Decode(&in)
	}
	show := func(ref string) (*http.Response, error) {
		o := f.orders[ref]
		return res(200, fmt.Sprintf(`{"id":"ORDER%s","intent":"CAPTURE","status":%q,"purchase_units":[{"custom_id":%q,"payments":{"captures":[%s],"refunds":[%s]}}]}`, ref, o.status, ref, o.capture, o.refunds))
	}
	switch path := r.URL.Path; {
	case path == "/v1/oauth2/token":
		return res(200, `{"access_token":"T","expires_in":9000}`)
	case path == paypalCert:
		return res(200, f.cert)
	case path == "/v1/customer/disputes":
		return res(200, `{"items":[]}`)
	case path == "/v2/checkout/orders":
		ref := in.Units[0].CustomID
		f.orders[ref] = &paypalOrder{status: "PAYER_ACTION_REQUIRED"}
		return res(200, fmt.Sprintf(`{"id":"ORDER%s","links":[{"rel":"payer-action","href":"https://www.sandbox.paypal.com/checkoutnow?token=ORDER%s"}]}`, ref, ref))
	case strings.HasSuffix(path, "/capture"):
		ref := strings.TrimSuffix(strings.TrimPrefix(path, "/v2/checkout/orders/ORDER"), "/capture")
		o := f.orders[ref]
		issue := f.refuse
		if o.captured > 0 {
			issue = "ORDER_ALREADY_CAPTURED"
		}
		if issue != "" {
			return res(422, `{"name":"UNPROCESSABLE_ENTITY","details":[{"issue":"`+issue+`"}]}`)
		}
		o.captured++
		o.status, o.capture = "COMPLETED", fmt.Sprintf(`{"id":"CAPTURE%s","status":"COMPLETED","amount":{"currency_code":"USD","value":"20.00"}}`, ref)
		if f.lost {
			return res(500, "")
		}
		return show(ref)
	case strings.HasSuffix(path, "/refund"):
		ref := strings.TrimSuffix(strings.TrimPrefix(path, "/v2/payments/captures/CAPTURE"), "/refund")
		b := fmt.Sprintf(`{"id":"REFUND%s","status":"COMPLETED","custom_id":%q,"amount":{"currency_code":"USD","value":%q}}`, in.CustomID, in.CustomID, in.Amount.Value)
		f.orders[ref].refunds = b
		return res(201, b)
	case strings.HasPrefix(path, "/v2/payments/captures/CAPTURE"):
		ref := strings.TrimPrefix(path, "/v2/payments/captures/CAPTURE")
		return res(200, `{"id":"CAPTURE`+ref+`","supplementary_data":{"related_ids":{"order_id":"ORDER`+ref+`"}}}`)
	default:
		return show(strings.TrimPrefix(path, "/v2/checkout/orders/ORDER"))
	}
}

func TestPayPalFlow(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	x := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, x, x, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakePayPal{orders: map[string]*paypalOrder{}, cert: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))}
	config := map[string]string{"client_id": "ID", "client_secret": "S", "webhook_id": paypalHook, "endpoint": "https://api-m.sandbox.paypal.com"}
	m := providerShop(t, paypal.NewWith(false, fake), "USD", config)
	hook := func(event, resource string) int {
		t.Helper()
		body := fmt.Sprintf(`{"event_type":%q,"resource":%s}`, event, resource)
		at := time.Now().UTC().Format(time.RFC3339)
		sum := sha256.Sum256(fmt.Appendf(nil, "tx|%s|%s|%d", at, paypalHook, crc32.ChecksumIEEE([]byte(body))))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest("POST", m.svc.WebhookURL(m.channel), strings.NewReader(body))
		for k, v := range map[string]string{"Id": "tx", "Time": at, "Sig": base64.StdEncoding.EncodeToString(sig)} {
			req.Header.Set("Paypal-Transmission-"+k, v)
		}
		req.Header.Set("Paypal-Auth-Algo", "SHA256withRSA")
		req.Header.Set("Paypal-Cert-Url", "https://api.paypal.com"+paypalCert)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	approved := func(ref string) int {
		fake.set(ref, "APPROVED")
		return hook("CHECKOUT.ORDER.APPROVED", `{"purchase_units":[{"custom_id":"`+ref+`"}]}`)
	}
	start := func(req string) (id, ref string) {
		t.Helper()
		code, out := m.call("POST", "/api/v1/payments", fmt.Sprintf(`{"request_id":%q,"amount":2000,"currency":"USD","account_ref":"k","channel":"main","flow":"direct"}`, req))
		if code != 201 || !strings.HasPrefix(out["next_action"].(map[string]any)["url"].(string), "https://www.sandbox.paypal.com/checkoutnow?token=ORDER") {
			t.Fatal(code, out)
		}
		return out["id"].(string), m.ref(out["id"])
	}

	// Khách quay về và webhook tới cùng lúc: chỉ thu một lần.
	id, r1 := start("r1")
	if c := hook("PAYMENT.CAPTURE.COMPLETED", `{"custom_id":"`+r1+`","status":"COMPLETED","amount":{"value":"20.00","currency_code":"USD"}}`); c != 200 || m.transaction(r1).Status != "pending" {
		t.Error("tin nội dung webhook mà không hỏi lại PayPal", c)
	}
	fake.set(r1, "APPROVED")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { m.page("/return/" + r1) })
		wg.Go(func() { approved(r1) })
	}
	wg.Wait()
	if v := m.transaction(r1); v.Status != "paid" || *v.PaidAmount != 2000 || v.ProviderTxnID != "CAPTURE"+r1 || fake.count(r1) != 1 {
		t.Fatal(v, fake.count(r1))
	}
	if code, out := m.refund(id, "hoan", 500, ""); code != 201 && code != 202 {
		t.Fatal(code, out)
	}
	hook("PAYMENT.CAPTURE.REFUNDED", `{"links":[{"rel":"up","href":"https://api-m.sandbox.paypal.com/v2/payments/captures/CAPTURE`+r1+`"}]}`)
	if s := m.refundStatus(id); s != "succeeded" {
		t.Error("lần hoàn của app bị ghi hai lần", s)
	}

	// Mất phản hồi của lệnh thu: chưa kết luận, rồi webhook sau đó chốt lại.
	_, r2 := start("r2")
	fake.lost = true
	if c := approved(r2); c != 500 || m.transaction(r2).Status != "pending" {
		t.Error(c, m.transaction(r2).Status)
	}
	fake.lost = false
	if hook("PAYMENT.CAPTURE.COMPLETED", `{"custom_id":"`+r2+`"}`); m.transaction(r2).Status != "paid" || fake.count(r2) != 1 {
		t.Error(m.transaction(r2).Status, fake.count(r2))
	}

	// Nguồn tiền bị từ chối: lần thử này hỏng, khách trả lại được.
	_, r3 := start("r3")
	fake.refuse = "INSTRUMENT_DECLINED"
	if approved(r3); m.transaction(r3).Status != "failed" || fake.count(r3) != 0 {
		t.Error(m.transaction(r3).Status)
	}
	fake.refuse = ""

	// Đồng ý muộn, sau khi giao dịch đã hết hạn: không thu nữa.
	_, r4 := start("r4")
	m.exec(`UPDATE transactions SET status='expired' WHERE ref=$1`, r4)
	if approved(r4); m.transaction(r4).Status != "expired" || fake.count(r4) != 0 {
		t.Error("thu tiền của giao dịch đã hết hạn", m.transaction(r4).Status, fake.count(r4))
	}

	// Khách đã trả bằng kênh khác rồi mới đồng ý ở PayPal: không thu lần thứ hai.
	if _, err := m.svc.CreateChannel(store.System(context.Background()), audit.CLI, m.id, payment.NewChannel{Code: "hai", Provider: "paypal", Currency: "USD", MinAmount: 1, MaxAmount: 1_000_000, Config: config}); err != nil {
		t.Fatal(err)
	}
	_, out := m.call("POST", "/api/v1/payments", `{"request_id":"r5","amount":2000,"currency":"USD","account_ref":"k"}`)
	id = out["id"].(string)
	m.choose(id, "hai")
	late := m.ref(id)
	m.choose(id, "main")
	first := m.ref(id)
	if approved(first); m.payment(id)["status"] != "paid" {
		t.Fatal(m.payment(id))
	}
	fake.set(late, "APPROVED")
	if m.page("/return/" + late); m.transaction(late).Status != "pending" || fake.count(late) != 0 || fake.count(first) != 1 {
		t.Error("thu hai lần cho một đơn hàng", m.transaction(late).Status, fake.count(late))
	}
	// Người quản trị chỉ xem kết quả thì không được thu.
	if r, err := m.svc.QueryProvider(store.System(context.Background()), m.transaction(late)); err != nil || !r.Approved || fake.count(late) != 0 {
		t.Error(r, err)
	}
}
