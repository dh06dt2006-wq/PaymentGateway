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
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/payos"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

const payosKey = "checksum-key-test"

// signPayOS viết độc lập với adapter; mọi giá trị ở đây là chuỗi, số hoặc danh sách rỗng.
func signPayOS(data map[string]any) string {
	var parts []string
	for k, v := range data {
		if _, ok := v.([]any); ok {
			v = "[]"
		}
		parts = append(parts, fmt.Sprintf("%s=%v", k, v))
	}
	slices.Sort(parts)
	m := hmac.New(sha256.New, []byte(payosKey))
	m.Write([]byte(strings.Join(parts, "&")))
	b, _ := json.Marshal(map[string]any{"code": "00", "desc": "success", "success": true, "data": data, "signature": hex.EncodeToString(m.Sum(nil))})
	return string(b)
}

type fakePayOS struct {
	mu     sync.Mutex
	status string
	amount int64
	paid   int64
	down   bool
}

func (f *fakePayOS) set(status string, paid int64, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.paid, f.down = status, paid, down
}

func (f *fakePayOS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, "bad gateway", 502)
		return
	}
	if r.Method == "POST" {
		var b struct{ OrderCode, Amount int64 }
		json.NewDecoder(r.Body).Decode(&b)
		if b.Amount == 6666 {
			io.WriteString(w, `{"code":"999","desc":"Kênh chưa kích hoạt"}`)
			return
		}
		f.amount = b.Amount
		io.WriteString(w, signPayOS(map[string]any{"orderCode": b.OrderCode, "amount": b.Amount, "checkoutUrl": "https://pay.example/x", "qrCode": "0002", "paymentLinkId": "pl"}))
		return
	}
	var order int64
	fmt.Sscan(strings.TrimPrefix(r.URL.Path, "/v2/payment-requests/"), &order)
	io.WriteString(w, signPayOS(map[string]any{"orderCode": order, "amount": f.amount, "amountPaid": f.paid, "status": f.status, "transactions": []any{}}))
}

func TestPayOSFlow(t *testing.T) {
	t.Parallel()
	ctx := store.System(context.Background())
	fake := &fakePayOS{}
	api := httptest.NewServer(fake)
	defer api.Close()
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	defer srv.Close()
	db := testdb.New(t)
	keys, err := secret.ParseKeyring(masterKeys("k1"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	svc := payment.New(db, gateway.NewRegistry(payos.NewAt(api.URL)), secret.LocalBox(keys), srv.URL, log)
	h = Handler(svc, log, options(nil))
	id, err := svc.CreateMerchant(ctx, audit.CLI, "a", "a", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetWallet(ctx, audit.CLI, id, true); err != nil {
		t.Fatal(err)
	}
	key, _ := svc.CreateAPIKey(ctx, audit.CLI, id, allScopes)
	ch, err := svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "payos", Currency: "VND", MinAmount: 1000, MaxAmount: 1_000_000,
		Config: map[string]string{"client_id": "c", "api_key": "k", "checksum_key": payosKey}})
	if err != nil {
		t.Fatal(err)
	}
	m := &merchant{&env{T: t, db: db, svc: svc, url: srv.URL}, id, "a", key, ch}
	hook := func(ref string, amount int64) int {
		t.Helper()
		var order int64
		fmt.Sscan(ref, &order)
		res, err := http.Post(srv.URL+"/webhooks/"+ch.UID, "application/json", strings.NewReader(signPayOS(map[string]any{"orderCode": order, "amount": amount,
			"description": "x", "accountNumber": "1", "reference": "FT" + ref, "transactionDateTime": "2026-12-25 10:00:00", "currency": "VND", "paymentLinkId": "pl", "code": "00", "desc": "ok"})))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	// payOS gọi thử với đơn mẫu khi lưu URL webhook: phải trả 200.
	if c := hook("123", 3000); c != 200 {
		t.Error("gọi thử", c)
	}
	// Đủ tiền: cộng ngay cả khi API của payOS đang lỗi.
	r1 := m.topup("r1", 100_000)
	fake.set("PAID", 100_000, true)
	if c := hook(r1, 100_000); c != 200 {
		t.Error(c)
	}
	hook(r1, 100_000)
	m.expect(r1, "paid", 100_000)

	// Chuyển làm hai lần: số chờ duyệt phải là tổng, không phải lần cuối.
	fake.set("PENDING", 0, false)
	r2 := m.topup("r2", 50_000)
	fake.set("UNDERPAID", 20_000, true)
	if c := hook(r2, 20_000); c != 500 {
		t.Error("không hỏi được tổng thì phải để payOS gửi lại", c)
	}
	m.expect(r2, "pending", 100_000)
	fake.set("UNDERPAID", 20_000, false)
	hook(r2, 20_000)
	m.expect(r2, "review", 100_000)
	fake.set("PAID", 50_000, false)
	hook(r2, 30_000)
	m.expect(r2, "review", 100_000)
	if err := svc.ResolveReview(ctx, audit.CLI, id, r2, true, "đủ tiền"); err != nil {
		t.Fatal(err)
	}
	m.expect(r2, "paid", 150_000)

	// Khách bấm huỷ: quay về trang kết quả, hệ thống hỏi lại payOS.
	fake.set("CANCELLED", 0, false)
	r3 := m.topup("r3", 5000)
	res, err := http.Get(srv.URL + "/return/" + r3)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	m.expect(r3, "failed", 150_000)

	// Lý do cổng từ chối được ghi lại cho người quản trị.
	if c, out := m.call("POST", "/api/v1/topups", body("r4", 6666)); c != 502 {
		t.Error(c, out)
	}
	var note string
	if err := db.QueryRow(ctx, `SELECT note FROM transaction_events ORDER BY id DESC LIMIT 1`).Scan(&note); err != nil || !strings.Contains(note, "Kênh chưa kích hoạt") {
		t.Error(note, err)
	}
}
