package web

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/momo"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

type momoFake struct{ notify string }

func (f *momoFake) RoundTrip(r *http.Request) (*http.Response, error) {
	var in struct {
		OrderID, IpnURL string
		Amount          int64
	}
	json.NewDecoder(r.Body).Decode(&in)
	body := fmt.Sprintf(`{"partnerCode":"P","orderId":%q,"amount":7000,"transId":9,"resultCode":0}`, in.OrderID)
	if strings.HasSuffix(r.URL.Path, "/create") {
		f.notify = in.IpnURL
		body = fmt.Sprintf(`{"orderId":%q,"amount":%d,"resultCode":0,"payUrl":"https://test-payment.momo.vn/pay"}`, in.OrderID, in.Amount)
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestMoMoFlow(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	defer srv.Close()
	db := testdb.New(t)
	keys, err := secret.ParseKeyring(masterKeys("k1"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	fake := &momoFake{}
	svc := payment.New(db, gateway.NewRegistry(momo.NewWith(false, fake)), secret.LocalBox(keys), srv.URL, log)
	h = Handler(svc, log, options(nil))
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	key, _ := svc.CreateAPIKey(ctx, audit.CLI, id, allScopes)
	ch, err := svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "momo", Currency: "VND", MinAmount: 1000, MaxAmount: 1_000_000,
		Config: map[string]string{"partner_code": "P", "access_key": "A", "secret_key": "S", "endpoint": "https://test-payment.momo.vn"}})
	if err != nil {
		t.Fatal(err)
	}
	m := &merchant{&env{T: t, db: db, svc: svc, url: srv.URL}, id, "a", key, ch}
	ipn := func(ref string, amount, code int, secret string) int {
		t.Helper()
		mac := hmac.New(sha256.New, []byte(secret))
		fmt.Fprintf(mac, "accessKey=A&amount=%d&extraData=&message=m&orderId=%s&orderInfo=i&orderType=momo_wallet&partnerCode=P&payType=qr&requestId=%s&responseTime=1&resultCode=%d&transId=5", amount, ref, ref, code)
		body := fmt.Sprintf(`{"partnerCode":"P","orderId":%q,"requestId":%q,"amount":%d,"orderInfo":"i","orderType":"momo_wallet","transId":5,"resultCode":%d,"message":"m","payType":"qr","responseTime":1,"extraData":"","signature":%q}`,
			ref, ref, amount, code, hex.EncodeToString(mac.Sum(nil)))
		res, err := http.Post(fake.notify, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	r1, r2, r3, r4 := m.buy("r1", 100_000), m.buy("r2", 50_000), m.buy("r3", 8000), m.buy("r4", 7000)
	for i, c := range []struct {
		ref          string
		amount, code int
		secret       string
		want         int
	}{{r1, 100_000, 0, "sai", 401}, {r1, 100_000, 9000, "S", 204}, {r1, 100_000, 0, "S", 204}, {r1, 100_000, 0, "S", 204},
		{"999", 1, 0, "S", 404}, {r2, 10_000, 0, "S", 204}, {r3, 8000, 1006, "S", 204}} {
		if got := ipn(c.ref, c.amount, c.code, c.secret); got != c.want {
			t.Errorf("bước %d: HTTP %d, muốn %d", i, got, c.want)
		}
	}
	m.expect(r1, "paid", 100_000)
	m.expect(r2, "review", 100_000)
	m.expect(r3, "failed", 100_000)
	// Mất IPN: khách quay về thì app hỏi lại MoMo và cộng tiền.
	if res, err := http.Get(srv.URL + "/return/" + r4); err != nil || res.StatusCode != 200 {
		t.Fatal(res, err)
	}
	m.expect(r4, "paid", 107_000)
}

// Liên kết ví, trừ tiền theo lịch, rồi khách gỡ liên kết trong ứng dụng MoMo.
func TestMoMoWallet(t *testing.T) {
	t.Parallel()
	const secretKey = "0123456789abcdef"
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	plain := []byte(`{"value":"T1","userAlias":"******3801","profileId":"0900003801"}`)
	n := 16 - len(plain)%16
	plain = append(plain, bytes.Repeat([]byte{byte(n)}, n)...)
	block, _ := aes.NewCipher([]byte(secretKey))
	cipher.NewCBCEncrypter(block, make([]byte, 16)).CryptBlocks(plain, plain)
	answers, calls := map[string]string{
		"create":               `{"resultCode":0,"payUrl":"https://test-payment.momo.vn/link"}`,
		"tokenization/cbQuery": `{"resultCode":1000}`,
		"tokenization/bind":    `{"resultCode":0,"aesToken":"` + base64.StdEncoding.EncodeToString(plain) + `"}`,
		"tokenization/pay":     `{"resultCode":0}`,
		"tokenization/delete":  `{"resultCode":2001}`,
	}, map[string]int{}
	m := providerShop(t, momo.NewWith(false, roundTrip(func(r *http.Request) (*http.Response, error) {
		op := strings.TrimPrefix(r.URL.Path, "/v2/gateway/api/")
		calls[op]++
		body := answers[op]
		if op == "query" {
			var in struct{ OrderID string }
			json.NewDecoder(r.Body).Decode(&in)
			body = fmt.Sprintf(`{"partnerCode":"P","orderId":%q,"amount":50000,"transId":9,"resultCode":0}`, in.OrderID)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})), "VND", map[string]string{"partner_code": "P", "access_key": "A", "secret_key": secretKey, "endpoint": "https://test-payment.momo.vn", "public_key": base64.StdEncoding.EncodeToString(der)})

	code, k := m.call("POST", "/api/v1/cards", `{"account_ref":"user-42","channel":"main"}`)
	if code != 201 || k["setup_url"] != "https://test-payment.momo.vn/link" {
		t.Fatal(code, k)
	}
	card := k["id"].(string)
	notify := func() {
		t.Helper()
		mac := hmac.New(sha256.New, []byte(secretKey))
		fmt.Fprintf(mac, "accessKey=A&amount=0&callbackToken=CB&extraData=&message=&orderId=%s&orderInfo=&orderType=&partnerClientId=%s&partnerCode=P&payType=&requestId=&responseTime=1&resultCode=0&transId=1", card, card)
		b, _ := json.Marshal(map[string]any{"amount": 0, "callbackToken": "CB", "orderId": card, "partnerClientId": card, "partnerCode": "P", "responseTime": 1, "resultCode": 0, "transId": 1, "signature": hex.EncodeToString(mac.Sum(nil))})
		res, err := http.Post(m.svc.WebhookURL(m.channel), "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		if res.Body.Close(); res.StatusCode != 204 {
			t.Error(res.Status)
		}
	}
	get := func() map[string]any { _, k := m.call("GET", "/api/v1/cards/"+card, ""); return k }
	if notify(); get()["status"] != "pending" {
		t.Error("tin nói đã liên kết nhưng MoMo chưa xác nhận")
	}
	answers["tokenization/cbQuery"] = `{"resultCode":0,"callbackToken":"CB"}`
	notify()
	notify()
	if k := get(); k["status"] != "active" || k["brand"] != "momo" || k["last4"] != "3801" || calls["tokenization/bind"] != 1 {
		t.Fatal(k, calls)
	}

	a := m.autopay("d", "user-42", card, `"every":"day","amount":50000`)
	m.now(a)
	m.tick()
	if got := m.collected("user-42"); got != 50_000 || calls["tokenization/pay"] != 1 {
		t.Fatal(got, calls)
	}
	answers["tokenization/pay"] = `{"resultCode":2001}`
	m.now(a)
	m.tick()
	if _, out := m.call("GET", "/api/v1/autopays/"+a, ""); out["status"] != "paused" || out["paused_reason"] != "unlinked" || calls["tokenization/pay"] != 2 {
		t.Error("liên kết đã bị gỡ thì phải dừng ngay", out, calls)
	}
	if code, _ := m.call("DELETE", "/api/v1/cards/"+card, ""); code != 200 && code != 204 {
		t.Error(code)
	}
	var left int
	if m.scan(&left, `SELECT count(*) FROM cards WHERE method_id <> ''`); left != 0 {
		t.Error("chưa gỡ liên kết ở MoMo")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
