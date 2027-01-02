package paypal

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/crc32"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
)

// Lần gửi mẫu trong https://developer.paypal.com/api/rest/webhooks/rest/, ký bằng khoá thật của sandbox. Tài liệu che
// mất một địa chỉ email trong nội dung nên không có nguyên văn, chỉ biết CRC32 của nó (tìm lại từ chữ ký).
const (
	hookID      = "0NH55953DH663215D"
	officialID  = "db49fb10-1343-11ef-ac58-e32457403f67"
	officialAt  = "2024-05-16T05:19:23Z"
	officialCRC = 101323061
	certPath    = "/v1/notifications/certs/CERT-360caa42-fca2a594-ab66f33d"
	officialSig = "ab2tJk1VCFm4EqdSuKqezr38rTdY3JeRQlw94V1xYAIQVgLScAFn2XLRAhtyo/1jp8RZPO80hLpWfbdvvwyxK1u6L6NX/bnr0vA1wpfkwbqDT/Z01YP2VvJiYQdhpf/yXosoIKwP+37pYdAhwCsIu2D5fJAaDXpM8A06SpZJkR4f5+k566PDVPP7RCED9Xny4Yo0WyVaFORkiDJkBLGhUUIoO7Jv5JP5RQmFqVxhwSAaf4YYy/2r21r5HMQgAIgtS7oHYRea43Ze03Zz0EWqJu/hvKBzKHqhcvUPF64hVg8Nk2yqjnW7ZHgBWoHil2SJ1xQzaq2vDCXv5gWDn5+TZA=="
)

//go:embed testdata/cert.pem
var officialCert string

// forge thêm 4 byte để nội dung bất kỳ có đúng CRC32 cho trước.
func forge(body []byte, want uint32) []byte {
	crc := ^want
	tab := crc32.MakeTable(crc32.IEEE)
	for range 4 { // chạy ngược bảng CRC
		for i, v := range tab {
			if v>>24 == crc>>24 {
				crc = (crc^v)<<8 | uint32(i)
				break
			}
		}
	}
	return binary.LittleEndian.AppendUint32(body, crc^^crc32.ChecksumIEEE(body))
}

func delivery(body []byte, id, at, sig, cert string) gateway.WebhookRequest {
	h := http.Header{}
	h.Set("PAYPAL-TRANSMISSION-ID", id)
	h.Set("PAYPAL-TRANSMISSION-TIME", at)
	h.Set("PAYPAL-TRANSMISSION-SIG", sig)
	h.Set("PAYPAL-CERT-URL", cert)
	h.Set("PAYPAL-AUTH-ALGO", "SHA256withRSA")
	return gateway.WebhookRequest{Method: "POST", Header: h, Body: body}
}

func TestOfficialSignature(t *testing.T) {
	p, _ := sandbox(t, one("GET "+certPath, 200, officialCert))
	body := forge([]byte(`{"event_type":"PAYMENT.CAPTURE.COMPLETED"}`), officialCRC)
	if crc32.ChecksumIEEE(body) != officialCRC {
		t.Fatal("giả CRC32 không đúng")
	}
	r := delivery(body, officialID, officialAt, officialSig, "https://api.sandbox.paypal.com"+certPath)
	if err := p.verify(t.Context(), cfg, r); err != nil {
		t.Fatal("chữ ký thật của PayPal phải qua được, kể cả với nội dung khác cùng CRC32:", err)
	}
	r.Body = body[1:]
	if err := p.verify(t.Context(), cfg, r); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error(err)
	}
	r.Body = body
	if err := p.verify(t.Context(), with("webhook_id", "0NH55953DH663215X"), r); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("webhook của kênh khác", err)
	}
}

type signer struct {
	key *rsa.PrivateKey
	pem string
}

func selfSigned(t *testing.T, key crypto.Signer) string {
	x := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, x, x, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func (s signer) send(t *testing.T, body string, at time.Time) gateway.WebhookRequest {
	when := at.UTC().Format(time.RFC3339)
	sum := sha256.Sum256(fmt.Appendf(nil, "tx-1|%s|%s|%d", when, hookID, crc32.ChecksumIEEE([]byte(body))))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	// Tên miền trong header là của kẻ lạ: chứng thư vẫn phải được tải từ PayPal.
	return delivery([]byte(body), "tx-1", when, base64.StdEncoding.EncodeToString(sig), "https://evil.example"+certPath)
}

func TestWebhook(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	s := signer{key, selfSigned(t, key)}
	p, _ := sandbox(t, one("GET "+certPath, 200, s.pem))
	event := func(typ, resource string) string {
		return `{"event_type":"` + typ + `","resource":` + resource + `}`
	}
	hint := gateway.Result{Ref: ref, Status: gateway.StatusPending, Unsigned: true}
	back := gateway.Result{ProviderTxnID: txnID, Reversal: true}
	up := `{"id":"1JU08902781691411","amount":{"value":"10.99","currency_code":"USD"},"links":[{"rel":"self","href":"https://api-m.paypal.com/v2/payments/refunds/1JU08902781691411"},{"rel":"up","href":"https://api-m.paypal.com/v2/payments/captures/` + txnID + `"}]}`
	for body, want := range map[string]gateway.Result{
		event("CHECKOUT.ORDER.APPROVED", orderBody("APPROVED", "", "")):                                        hint,
		event("PAYMENT.CAPTURE.COMPLETED", `{"custom_id":"`+ref+`","amount":{"value":"999999.00"}}`):           hint,
		event("PAYMENT.CAPTURE.DENIED", `{"custom_id":"`+ref+`"}`):                                             hint,
		event("PAYMENT.CAPTURE.REFUNDED", up):                                                                  back,
		event("PAYMENT.CAPTURE.REVERSED", up):                                                                  back,
		event("PAYMENT.REFUND.FAILED", up):                                                                     back,
		event("CUSTOMER.DISPUTE.CREATED", `{"disputed_transactions":[{"seller_transaction_id":"`+txnID+`"}]}`): back,
	} {
		r, err := p.ParseWebhook(cfg, s.send(t, body, time.Now()))
		if !want.Reversal {
			want.RawCode = r.RawCode
		}
		if err != nil || r != want {
			t.Error(body, r, err)
		}
	}
	for _, body := range []string{event("CHECKOUT.ORDER.APPROVED", "{}"), event("PAYMENT.CAPTURE.COMPLETED", "{}"), event("PAYMENT.CAPTURE.REFUNDED", "{}"), event("CUSTOMER.DISPUTE.CREATED", "{}"), event("BILLING.PLAN.CREATED", "{}")} {
		if r, err := p.ParseWebhook(cfg, s.send(t, body, time.Now())); !errors.Is(err, gateway.ErrIgnored) {
			t.Error("việc của hệ thống khác", body, r, err)
		}
	}
	if _, err := p.ParseWebhook(cfg, s.send(t, "x", time.Now())); err == nil || errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("ký đúng nhưng không phải JSON", err)
	}
	good := event("PAYMENT.CAPTURE.COMPLETED", `{"custom_id":"`+ref+`"}`)
	for name, change := range map[string]func(*gateway.WebhookRequest){
		"sửa nội dung": func(r *gateway.WebhookRequest) {
			r.Body = bytes.Replace(r.Body, []byte(ref), []byte("270102123456780"), 1)
		},
		"thiếu header":       func(r *gateway.WebhookRequest) { r.Header = http.Header{} },
		"đổi mã lần gửi":     func(r *gateway.WebhookRequest) { r.Header.Set("Paypal-Transmission-Id", "tx-2") },
		"thuật toán khác":    func(r *gateway.WebhookRequest) { r.Header.Set("Paypal-Auth-Algo", "none") },
		"chữ ký cụt":         func(r *gateway.WebhookRequest) { r.Header.Set("Paypal-Transmission-Sig", "AAAA") },
		"giờ hỏng":           func(r *gateway.WebhookRequest) { r.Header.Set("Paypal-Transmission-Time", "hôm qua") },
		"chứng thư nơi khác": func(r *gateway.WebhookRequest) { r.Header.Set("Paypal-Cert-Url", "https://api.paypal.com/v1/../x") },
		"địa chỉ hỏng":       func(r *gateway.WebhookRequest) { r.Header.Set("Paypal-Cert-Url", "https://a b/%zz") },
	} {
		r := s.send(t, good, time.Now())
		change(&r)
		if _, err := p.ParseWebhook(cfg, r); !errors.Is(err, gateway.ErrInvalidSignature) {
			t.Error(name, err)
		}
	}
	for _, at := range []time.Time{time.Now().Add(-48 * time.Hour), time.Now().Add(48 * time.Hour)} {
		if _, err := p.ParseWebhook(cfg, s.send(t, good, at)); !errors.Is(err, gateway.ErrInvalidSignature) {
			t.Error("gửi lúc chứng thư không có hiệu lực", err)
		}
	}
	if _, err := p.ParseWebhook(with("webhook_id", ""), s.send(t, good, time.Now())); !errors.Is(err, gateway.ErrInvalidSignature) {
		t.Error("kênh chưa có Webhook ID", err)
	}
	if _, err := New(true).ParseWebhook(cfg, s.send(t, good, time.Now())); err == nil {
		t.Error("production nhận webhook của bản thử")
	}

	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]answer{"không có": {404, ""}, "máy chủ lỗi": {500, ""}, "không phải PEM": {200, "x"}, "mất kết nối": {0, ""},
		"PEM hỏng": {200, "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"}, "khoá loại khác": {200, selfSigned(t, ec)}} {
		p, _ := sandbox(t, one("GET "+certPath, a.status, a.body))
		_, err := p.ParseWebhook(cfg, s.send(t, good, time.Now()))
		if err == nil || errors.Is(err, gateway.ErrInvalidSignature) != (name == "không có") || len(p.certs) != 0 {
			t.Error(name, err)
		}
	}
	for i := range maxCerts {
		p.certs[fmt.Sprint(i)] = cert{}
	}
	delete(p.certs, testURL+certPath)
	if _, err := p.ParseWebhook(cfg, s.send(t, good, time.Now())); err != nil || len(p.certs) != 1 {
		t.Error("bộ nhớ chứng thư phải có giới hạn", err, len(p.certs))
	}
}

func TestReply(t *testing.T) {
	for o, want := range map[gateway.Outcome]int{gateway.OutcomeOK: 200, gateway.OutcomeNotFound: 200, gateway.OutcomeIgnored: 200, gateway.OutcomeError: 500, gateway.OutcomeInvalidSignature: 400, gateway.OutcomeBadRequest: 400} {
		if r := New(false).WebhookReply(o); r.Status != want || !strings.Contains(r.Body, string(o)) {
			t.Error(o, r)
		}
	}
}
