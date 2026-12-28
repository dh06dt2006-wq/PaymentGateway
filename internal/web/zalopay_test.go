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
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/zalopay"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

type zaloFake struct{ notify, query string }

func (f *zaloFake) RoundTrip(r *http.Request) (*http.Response, error) {
	body := f.query
	if strings.HasSuffix(r.URL.Path, "/create") {
		var in struct {
			CallbackURL string `json:"callback_url"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		f.notify = in.CallbackURL
		body = `{"return_code":1,"order_url":"https://qcgateway.zalopay.vn/x"}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestZaloPayFlow(t *testing.T) {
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
	fake := &zaloFake{}
	svc := payment.New(db, gateway.NewRegistry(zalopay.NewWith(false, fake)), secret.LocalBox(keys), srv.URL, log)
	h = Handler(svc, log, options(nil))
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetWallet(ctx, audit.CLI, id, true); err != nil {
		t.Fatal(err)
	}
	key, _ := svc.CreateAPIKey(ctx, audit.CLI, id, allScopes)
	ch, err := svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "zalopay", Currency: "VND", MinAmount: 1000, MaxAmount: 1_000_000,
		Config: map[string]string{"app_id": "7", "key1": "K1", "key2": "K2", "endpoint": "https://sb-openapi.zalopay.vn"}})
	if err != nil {
		t.Fatal(err)
	}
	m := &merchant{&env{T: t, db: db, svc: svc, url: srv.URL}, id, "a", key, ch}
	notify := func(ref string, amount int, secret string) int {
		t.Helper()
		data := fmt.Sprintf(`{"app_id":7,"app_trans_id":"%s_%s","amount":%d,"zp_trans_id":5}`, ref[:6], ref, amount)
		mac := hmac.New(sha256.New, []byte(secret))
		io.WriteString(mac, data)
		b, _ := json.Marshal(map[string]any{"data": data, "mac": hex.EncodeToString(mac.Sum(nil)), "type": 1})
		res, err := http.Post(fake.notify, "application/json", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			ReturnCode int `json:"return_code"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != 200 {
			t.Error(res.Status, err)
		}
		return out.ReturnCode
	}
	r1, r2, r3, r4 := m.topup("r1", 100_000), m.topup("r2", 50_000), m.topup("r3", 7000), m.topup("r4", 8000)
	for i, c := range []struct {
		ref    string
		amount int
		secret string
		want   int
	}{{r1, 100_000, "K1", 2}, {r1, 100_000, "K2", 1}, {r1, 100_000, "K2", 1}, {"261225999999999", 1, "K2", 2}, {r2, 10_000, "K2", 1}} {
		if got := notify(c.ref, c.amount, c.secret); got != c.want {
			t.Errorf("bước %d: return_code %d, muốn %d", i, got, c.want)
		}
	}
	m.expect(r1, "paid", 100_000)
	m.expect(r2, "review", 100_000)
	// Mất callback: khách quay về thì hỏi lại ZaloPay. Lỗi chữ ký không được coi là giao dịch thất bại.
	for _, c := range []struct {
		ref, answer, status string
		balance             int64
	}{{r3, `{"return_code":1,"sub_return_code":1,"amount":7000,"zp_trans_id":6}`, "paid", 107_000}, {r4, `{"return_code":2,"sub_return_code":-402}`, "pending", 107_000}} {
		fake.query = c.answer
		res, err := http.Get(srv.URL + "/return/" + c.ref)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		m.expect(c.ref, c.status, c.balance)
	}
}
