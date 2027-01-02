package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/sepay"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

const sepayIPN = "khoa-ipn-cua-website"

// fakeSePay giữ đơn theo đúng cách sandbox trả: đơn chỉ có sau khi khách chọn cách trả.
type fakeSePay struct {
	mu     sync.Mutex
	method map[string]string // mã đơn → cách trả; chưa có là chưa chọn
	paid   map[string]int64
	void   map[string]bool
	down   bool
	onVoid func() // gọi trước khi trả lời lệnh huỷ
}

func (f *fakeSePay) pay(ref, method string, amount int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.method[ref], f.paid[ref] = method, amount
}

func (f *fakeSePay) RoundTrip(r *http.Request) (*http.Response, error) {
	res := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.down:
		return res(502, "")
	case r.URL.Path == "/v1/checkout/init":
		r.ParseForm()
		out, err := res(302, "")
		out.Header.Set("Location", "https://pay-sandbox.sepay.vn/v1/checkout?"+url.Values(r.PostForm).Encode())
		return out, err
	case r.URL.Path == "/v1/order/voidTransaction":
		b, _ := io.ReadAll(r.Body)
		ref := strings.Split(string(b), `"`)[3]
		f.void[ref] = true
		if f.onVoid != nil {
			f.mu.Unlock()
			f.onVoid()
			f.mu.Lock()
		}
		return res(200, `{"message":"Đã hủy giao dịch thành công"}`)
	}
	ref := strings.TrimPrefix(r.URL.Path, "/v1/order/detail/")
	method, ok := f.method[ref]
	if !ok {
		return res(404, `{"status":404,"error":404,"messages":{"error":"Not Found"}}`)
	}
	status, txs := "AUTHENTICATION_NOT_NEEDED", ""
	if n := f.paid[ref]; n > 0 {
		status, txs = "CAPTURED", fmt.Sprintf(`{"id":"p%s","payment_method":%q,"transaction_type":"PAYMENT","transaction_amount":"%d","transaction_currency":"VND","transaction_status":"APPROVED"}`, ref, method, n)
		if f.void[ref] {
			txs += fmt.Sprintf(`,{"id":"v%s","payment_method":%q,"transaction_type":"VOID","transaction_amount":"%d","transaction_currency":"VND","transaction_status":"APPROVED"}`, ref, method, n)
		}
	}
	return res(200, fmt.Sprintf(`{"data":{"order_id":"PAY%s","order_invoice_number":%q,"order_status":%q,"order_amount":"1.00","order_currency":"VND","transactions":[%s]}}`, ref, ref, status, txs))
}

func TestSePayFlow(t *testing.T) {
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
	fake := &fakeSePay{method: map[string]string{}, paid: map[string]int64{}, void: map[string]bool{}}
	svc := payment.New(db, gateway.NewRegistry(sepay.NewWith(false, fake)), secret.LocalBox(keys), srv.URL, log)
	h = Handler(svc, log, options(nil))
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	key, _ := svc.CreateAPIKey(ctx, audit.CLI, id, allScopes)
	ch, err := svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "sepay", Currency: "VND", MinAmount: 1000, MaxAmount: 1_000_000,
		Config: map[string]string{"merchant_id": "M1", "secret_key": "spsk_test_1", "ipn_secret": sepayIPN, "endpoint": "https://pgapi-sandbox.sepay.vn"}})
	if err != nil {
		t.Fatal(err)
	}
	m := &merchant{&env{T: t, db: db, svc: svc, url: srv.URL}, id, "a", key, ch}
	hook := func(kind, ref string, amount int64, secret string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+"/webhooks/"+ch.UID, strings.NewReader(fmt.Sprintf(
			`{"notification_type":%q,"order":{"order_id":"PAY%s","order_status":"CAPTURED","order_currency":"VND","order_amount":"%d.00","order_invoice_number":%q}}`, kind, ref, amount, ref)))
		req.Header.Set("X-Secret-Key", secret)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	id1, r1 := m.paidStart("r1", 100_000)
	if c := hook("ORDER_PAID", r1, 100_000, "sai"); c != 401 {
		t.Error("sai khoá", c)
	}
	// Lộ khoá IPN cũng không tạo được khoản thu giả: app luôn hỏi lại SePay.
	if c := hook("ORDER_PAID", r1, 100_000, sepayIPN); c != 200 || m.transaction(r1).Status != "pending" {
		t.Error("tin nội dung IPN không có chữ ký", c, m.transaction(r1).Status)
	}
	fake.pay(r1, "CARD", 100_000)
	fake.down = true // không hỏi được thì để SePay gửi lại, không đoán
	if c := hook("ORDER_PAID", r1, 100_000, sepayIPN); c != 500 || m.transaction(r1).Status != "pending" {
		t.Error("không hỏi lại được", c)
	}
	fake.down = false
	for range 2 {
		if c := hook("ORDER_PAID", r1, 1, sepayIPN); c != 200 { // số tiền trong IPN không được dùng
			t.Error(c)
		}
	}
	if x := m.transaction(r1); x.Status != "paid" || *x.PaidAmount != 100_000 || x.ProviderTxnID != "PAY"+r1 {
		t.Fatal(x)
	}
	if c := hook("ORDER_PAID", "270102999999999", 5, sepayIPN); c != 200 {
		t.Error("đơn của hệ thống khác", c)
	}

	// Trả thiếu thì chờ người duyệt.
	_, r2 := m.paidStart("r2", 50_000)
	fake.pay(r2, "BANK_TRANSFER", 20_000)
	hook("ORDER_PAID", r2, 50_000, sepayIPN)
	if x := m.transaction(r2); x.Status != "review" || *x.PaidAmount != 20_000 {
		t.Error(x)
	}

	// Hoàn: IPN huỷ tới trước cả câu trả lời của lệnh huỷ vẫn chỉ là một lần hoàn.
	if code, out := m.refund(id1, "mot-phan", 1, ""); code != 201 && code != 202 {
		t.Fatal(code, out)
	}
	if s := m.refundStatus(id1); s != "failed" {
		t.Error("SePay không hoàn một phần", s)
	}
	fake.onVoid = func() { hook("TRANSACTION_VOID", r1, 100_000, sepayIPN) }
	m.refund(id1, "tron", 100_000, "")
	hook("TRANSACTION_VOID", r1, 100_000, sepayIPN)
	if f := m.refunds(id1); len(f) != 2 || !strings.Contains(m.refundStatus(id1), "succeeded") {
		t.Error(f)
	}

	// Huỷ trên trang của SePay: app tự ghi lại.
	fake.onVoid = nil
	id3, r3 := m.paidStart("r3", 70_000)
	fake.pay(r3, "CARD", 70_000)
	hook("ORDER_PAID", r3, 70_000, sepayIPN)
	fake.void[r3] = true
	hook("TRANSACTION_VOID", r3, 70_000, sepayIPN)
	hook("TRANSACTION_VOID", r3, 70_000, sepayIPN)
	if f := m.refunds(id3); len(f) != 1 || f[0]["origin"] != "gateway" || f[0]["status"] != "succeeded" {
		t.Error(f)
	}
}

// paidStart tạo thanh toán và chọn kênh main, khách chưa trả.
func (m *merchant) paidStart(req string, amount int64) (id, ref string) {
	m.Helper()
	id = m.order(req, amount, "")["id"].(string)
	if code, to := m.choose(id, "main"); code != 303 || !strings.HasPrefix(to, "https://pay-sandbox.sepay.vn/v1/checkout?") {
		m.Fatal(code, to)
	}
	return id, m.ref(id)
}
