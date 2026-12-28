package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/stripe"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

func stripeSession(ref, status, payment string, amount int) string {
	return fmt.Sprintf(`{"id":"cs_test_%s","object":"checkout.session","client_reference_id":"%s","mode":"payment","status":"%s","payment_status":"%s",
		"amount_total":%d,"currency":"vnd","payment_intent":"pi_%s","livemode":false,"url":"https://checkout.stripe.com/x"}`, ref, ref, status, payment, amount, ref)
}

type stripeFake struct{ query string }

func (f *stripeFake) RoundTrip(r *http.Request) (*http.Response, error) {
	body := f.query
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(b))
		body = stripeSession(form.Get("client_reference_id"), "open", "unpaid", 1)
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestStripeFlow(t *testing.T) {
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
	fake := &stripeFake{}
	svc := payment.New(db, gateway.NewRegistry(stripe.NewWith(false, fake)), secret.LocalBox(keys), srv.URL, log)
	h = Handler(svc, log, options(nil))
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetWallet(ctx, audit.CLI, id, true); err != nil {
		t.Fatal(err)
	}
	key, _ := svc.CreateAPIKey(ctx, audit.CLI, id, allScopes)
	ch, err := svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "stripe", Currency: "VND", MinAmount: 1000, MaxAmount: 1_000_000,
		Config: map[string]string{"secret_key": "sk_test_a", "webhook_secret": "whsec_a"}})
	if err != nil {
		t.Fatal(err)
	}
	m := &merchant{&env{T: t, db: db, svc: svc, url: srv.URL}, id, "a", key, ch}
	send := func(typ, object, secret string) int {
		t.Helper()
		body := fmt.Sprintf(`{"id":"evt_1","object":"event","type":"checkout.session.%s","livemode":false,"data":{"object":%s}}`, typ, object)
		ts := fmt.Sprint(time.Now().Unix())
		mac := hmac.New(sha256.New, []byte(secret))
		io.WriteString(mac, ts+"."+body)
		req, _ := http.NewRequest("POST", svc.WebhookURL(ch), strings.NewReader(body))
		req.Header.Set("Stripe-Signature", "t="+ts+",v1="+hex.EncodeToString(mac.Sum(nil)))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	r1, r2, r3, r4 := m.topup("r1", 100_000), m.topup("r2", 50_000), m.topup("r3", 7000), m.topup("r4", 8000)
	for i, c := range []struct {
		typ, object, secret string
		code                int
		ref, status         string
		balance             int64
	}{
		{"completed", stripeSession(r1, "complete", "paid", 100_000), "whsec_sai", 400, r1, "pending", 0},
		{"completed", stripeSession(r1, "complete", "unpaid", 100_000), "whsec_a", 200, r1, "pending", 0},
		{"async_payment_succeeded", stripeSession(r1, "complete", "paid", 100_000), "whsec_a", 200, r1, "paid", 100_000},
		{"async_payment_succeeded", stripeSession(r1, "complete", "paid", 100_000), "whsec_a", 200, r1, "paid", 100_000},
		{"completed", stripeSession("don-cua-he-thong-khac", "complete", "paid", 9), "whsec_a", 200, r1, "paid", 100_000},
		{"completed", stripeSession(r2, "complete", "paid", 10_000), "whsec_a", 200, r2, "review", 100_000},
		{"expired", stripeSession(r3, "expired", "unpaid", 7000), "whsec_a", 200, r3, "failed", 100_000},
	} {
		if got := send(c.typ, c.object, c.secret); got != c.code {
			t.Errorf("bước %d: HTTP %d, muốn %d", i, got, c.code)
		}
		m.expect(c.ref, c.status, c.balance)
	}
	// Mất webhook: khách quay về thì hỏi lại Stripe bằng mã Checkout Session đã lưu.
	fake.query = stripeSession(r4, "complete", "paid", 8000)
	res, err := http.Get(srv.URL + "/return/" + r4)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	m.expect(r4, "paid", 108_000)
}
