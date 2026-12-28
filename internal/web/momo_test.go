package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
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
	if err := svc.SetWallet(ctx, audit.CLI, id, true); err != nil {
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
	r1, r2, r3, r4 := m.topup("r1", 100_000), m.topup("r2", 50_000), m.topup("r3", 8000), m.topup("r4", 7000)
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
