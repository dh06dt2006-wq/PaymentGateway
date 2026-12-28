package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/vnpay"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

func TestVNPayFlow(t *testing.T) {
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
	svc := payment.New(db, gateway.NewRegistry(vnpay.New(false)), secret.LocalBox(keys), srv.URL, log)
	h = Handler(svc, log, options(nil))
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetWallet(ctx, audit.CLI, id, true); err != nil {
		t.Fatal(err)
	}
	key, _ := svc.CreateAPIKey(ctx, audit.CLI, id, allScopes)
	cfg := map[string]string{"tmn_code": "TMN", "hash_secret": "bimat", "pay_url": "https://evil.example/pay", "api_url": "https://sandbox.vnpayment.vn/merchant_webapi/api/transaction"}
	n := payment.NewChannel{Code: "main", Provider: "vnpay", Currency: "VND", MinAmount: 1000, MaxAmount: 1_000_000, Config: cfg}
	if _, err := svc.CreateChannel(ctx, audit.CLI, id, n); !payment.IsCode(err, payment.CodeInvalid) || !strings.Contains(err.Error(), "URL thanh toán") {
		t.Error("chấp nhận URL lạ", err)
	}
	cfg["pay_url"] = "https://sandbox.vnpayment.vn/paymentv2/vpcpay.html"
	ch, err := svc.CreateChannel(ctx, audit.CLI, id, n)
	if err != nil {
		t.Fatal(err)
	}
	m := &merchant{&env{T: t, db: db, svc: svc, url: srv.URL}, id, "a", key, ch}
	ipn := func(ref, amount, code, status, secret string) string {
		t.Helper()
		s := url.Values{"vnp_Amount": {amount}, "vnp_BankCode": {"NCB"}, "vnp_OrderInfo": {"Nap tien " + ref}, "vnp_ResponseCode": {code}, "vnp_TmnCode": {"TMN"},
			"vnp_TransactionNo": {"1"}, "vnp_TransactionStatus": {status}, "vnp_TxnRef": {ref}}.Encode()
		mac := hmac.New(sha512.New, []byte(secret))
		mac.Write([]byte(s))
		res, err := http.Get(srv.URL + "/webhooks/" + ch.UID + "?" + s + "&vnp_SecureHash=" + hex.EncodeToString(mac.Sum(nil)))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Error(res.Status)
		}
		return strings.Split(string(b), `"`)[3]
	}
	r1, r2, r3 := m.topup("r1", 100_000), m.topup("r2", 50_000), m.topup("r3", 7000)
	for i, c := range []struct{ ref, amount, code, status, secret, want string }{
		{r1, "10000000", "00", "00", "sai", "97"}, {r1, "10000000", "00", "00", "bimat", "00"}, {r1, "10000000", "00", "00", "bimat", "02"},
		{"999", "10000000", "00", "00", "bimat", "01"}, {r2, "1000000", "00", "00", "bimat", "04"}, {r3, "700000", "24", "02", "bimat", "00"},
	} {
		if got := ipn(c.ref, c.amount, c.code, c.status, c.secret); got != c.want {
			t.Errorf("bước %d: RspCode %s, muốn %s", i, got, c.want)
		}
	}
	m.expect(r1, "paid", 100_000)
	m.expect(r2, "review", 100_000)
	m.expect(r3, "failed", 100_000)
}
