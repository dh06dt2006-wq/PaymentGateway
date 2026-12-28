package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

const hookSecret = "khoa-rat-bi-mat-123"

var allScopes = payment.NewAPIKey{Name: "test", Bearer: true, Scopes: payment.Scopes, DailyLimits: map[string]int64{"VND": 1e12, "USD": 1e9}, RefundLimits: map[string]int64{"VND": 1e12, "USD": 1e9}}

type env struct {
	*testing.T
	db   *pgxpool.Pool
	svc  *payment.Service
	mock *mock.Provider
	url  string
}

type merchant struct {
	*env
	id      int64
	code    string
	key     string
	channel payment.Channel
}

func masterKeys(ids ...string) string {
	var out []string
	for _, id := range ids {
		out = append(out, id+":"+base64.StdEncoding.EncodeToString([]byte(strings.Repeat(id[1:], 32)[:32])))
	}
	return strings.Join(out, ",")
}

func newService(t *testing.T, db *pgxpool.Pool, m *mock.Provider, base, keys string) *payment.Service {
	t.Helper()
	k, err := secret.ParseKeyring(keys)
	if err != nil {
		t.Fatal(err)
	}
	return payment.New(db, gateway.NewRegistry(m), secret.LocalBox(k), base, slog.New(slog.DiscardHandler))
}

func setup(t *testing.T) *env {
	t.Helper()
	t.Parallel()
	db := testdb.New(t)
	var h http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(srv.Close)
	m := mock.New(srv.URL)
	svc := newService(t, db, m, srv.URL, masterKeys("k1"))
	h = Handler(svc, slog.New(slog.DiscardHandler), options(m))
	return &env{t, db, svc, m, srv.URL}
}

func (e *env) merchant(code string) *merchant {
	e.Helper()
	ctx := store.System(context.Background())
	id, err := e.svc.CreateMerchant(ctx, audit.CLI, code, code, "")
	if err != nil {
		e.Fatal(err)
	}
	if err := e.svc.SetWallet(ctx, audit.CLI, id, true); err != nil {
		e.Fatal(err)
	}
	key, err := e.svc.CreateAPIKey(ctx, audit.CLI, id, allScopes)
	if err != nil {
		e.Fatal(err)
	}
	ch, err := e.svc.CreateChannel(ctx, audit.CLI, id, payment.NewChannel{Code: "main", Provider: "mock", Currency: "VND",
		MinAmount: 1000, MaxAmount: 1_000_000, Config: map[string]string{"secret": hookSecret + code}})
	if err != nil {
		e.Fatal(err)
	}
	return &merchant{e, id, code, key, ch}
}

func (m *merchant) call(method, path, body string) (int, map[string]any) {
	m.Helper()
	req, _ := http.NewRequest(method, m.url+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+m.key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		m.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		m.Fatal(err)
	}
	return res.StatusCode, out
}

func (m *merchant) topup(reqID string, amount int64) string {
	m.Helper()
	code, out := m.call("POST", "/api/v1/topups", body(reqID, amount))
	if code != 201 || out["pay_url"] == "" {
		m.Fatal(code, out)
	}
	return out["ref"].(string)
}

func body(reqID string, amount int64) string {
	return fmt.Sprintf(`{"request_id":%q,"account_ref":"user-42","channel":"main","amount":%d}`, reqID, amount)
}

func (e *env) hook(uid, key, ref string, st gateway.Status, amount int64) (int, string) {
	b, h := mock.Sign(key, ref, st, amount, "VND")
	req, _ := http.NewRequest("POST", e.url+"/webhooks/"+uid, bytes.NewReader(b))
	req.Header = h
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.Error(err)
		return 0, ""
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func (m *merchant) pay(ref string, st gateway.Status, amount int64) (int, string) {
	return m.hook(m.channel.UID, hookSecret+m.code, ref, st, amount)
}

// expect kiểm tra trạng thái, số dư, và bất biến số dư = tổng sổ cái.
func (m *merchant) expect(ref, status string, balance int64) {
	m.Helper()
	if _, out := m.call("GET", "/api/v1/topups/"+ref, ""); out["status"] != status {
		m.Errorf("trạng thái %v, muốn %s", out["status"], status)
	}
	_, out := m.call("GET", "/api/v1/wallets/user-42", "")
	var got int64
	for _, b := range out["balances"].([]any) {
		got += int64(b.(map[string]any)["balance"].(float64))
	}
	var ledger int64
	if err := m.db.QueryRow(store.System(context.Background()), `SELECT coalesce(sum(amount),0) FROM ledger_entries WHERE merchant_id=$1`, m.id).Scan(&ledger); err != nil {
		m.Fatal(err)
	}
	if got != balance || ledger != balance {
		m.Errorf("số dư %d, sổ cái %d, muốn %d", got, ledger, balance)
	}
}

// Tiêu chí 1.
func TestConcurrentWebhooksCreditOnce(t *testing.T) {
	m := setup(t).merchant("a")
	ref := m.topup("r1", 100_000)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if code, out := m.pay(ref, gateway.StatusPaid, 100_000); code != 200 {
				m.Errorf("%d %s", code, out)
			}
		})
	}
	wg.Wait()
	m.expect(ref, "paid", 100_000)
	m.pay(ref, gateway.StatusFailed, 100_000) // thành công là trạng thái cuối
	m.expect(ref, "paid", 100_000)
	ref2 := m.topup("r2", 5000)
	m.pay(ref2, gateway.StatusPaid, 5000)
	m.expect(ref2, "paid", 105_000)
}

// Tiêu chí 2.
func TestForgedWebhooks(t *testing.T) {
	e := setup(t)
	a, b := e.merchant("a"), e.merchant("b")
	ref := a.topup("r1", 100_000)
	if code, _ := e.hook(a.channel.UID, "sai-khoa", ref, gateway.StatusPaid, 100_000); code != 401 {
		t.Error(code)
	}
	// Merchant b ký hợp lệ trên kênh của mình nhưng trỏ tới giao dịch của a.
	if code, _ := b.pay(ref, gateway.StatusPaid, 100_000); code != 404 {
		t.Error(code)
	}
	if code, _ := e.hook("khong-co", "x", ref, gateway.StatusPaid, 100_000); code != 404 {
		t.Error(code)
	}
	a.expect(ref, "pending", 0)
}

// Tiêu chí 3.
func TestAmountMismatchGoesToReview(t *testing.T) {
	m := setup(t).merchant("a")
	ref := m.topup("r1", 100_000)
	m.pay(ref, gateway.StatusPaid, 10_000)
	m.expect(ref, "review", 0)
	m.pay(ref, gateway.StatusPaid, 100_000) // đã vào review thì chờ người duyệt
	m.expect(ref, "review", 0)
}

// Tiêu chí 4, kèm hết hạn rồi trả muộn.
func TestPollingRecoversLostWebhook(t *testing.T) {
	m := setup(t).merchant("a")
	ctx := store.System(context.Background())
	ref := m.topup("r1", 100_000)
	m.mock.SetStatus(ref, gateway.StatusPaid, 100_000)
	if n, err := m.svc.PollPending(context.Background(), payment.DefaultPollPolicy); n != 0 || err != nil {
		t.Fatal("giao dịch còn quá mới", n, err)
	}
	now := payment.PollPolicy{Batch: 10, ExpireGrace: 0, ErrorGrace: time.Hour}
	if n, err := m.svc.PollPending(context.Background(), now); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	m.expect(ref, "paid", 100_000)

	late := m.topup("r2", 7000)
	m.svc.PollPending(context.Background(), now)
	m.expect(late, "pending", 100_000) // chưa tới hạn
	if _, err := m.db.Exec(ctx, `UPDATE transactions SET expires_at=now()-interval '1 minute' WHERE ref=$1`, late); err != nil {
		t.Fatal(err)
	}
	m.svc.PollPending(context.Background(), now)
	m.expect(late, "expired", 100_000)
	m.pay(late, gateway.StatusPaid, 7000)
	m.expect(late, "paid", 107_000)
}

// Tiêu chí 5, kèm đổi khoá chính.
func TestSecretsAtRestAndRotation(t *testing.T) {
	m := setup(t).merchant("a")
	ctx := store.System(context.Background())
	raw := func() (s string) {
		if err := m.db.QueryRow(ctx, `SELECT string_agg(c::text, '') FROM channels c`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if strings.Contains(raw(), hookSecret) || strings.Contains(raw(), m.key) || !strings.Contains(raw(), "v2:") {
		t.Fatal(raw())
	}
	// Dữ liệu của bản trước mã hoá thẳng bằng khoá chính: vẫn đọc được, và rotate-keys chuyển sang khoá riêng.
	old, err := secret.ParseKeyring(masterKeys("k1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec(ctx, `UPDATE channels SET secrets=jsonb_build_object('secret', $1::text)`, old.Encrypt(hookSecret+"a", "channel:"+m.channel.UID+":secret")); err != nil {
		t.Fatal(err)
	}
	was := m.topup("r0", 5000)
	b, h := mock.Sign(hookSecret+"a", was, gateway.StatusPaid, 5000, "VND")
	if rep := newService(t, m.db, m.mock, m.url, masterKeys("k1")).HandleWebhook(context.Background(), m.channel.UID, gateway.WebhookRequest{Header: h, Body: b}); rep.Status != 200 {
		t.Fatal(rep)
	}
	m.expect(was, "paid", 5000)
	rot := newService(t, m.db, m.mock, m.url, masterKeys("k2", "k1"))
	if n, err := rot.RotateKeys(ctx, audit.CLI, nil); n != 2 || err != nil { // khoá của merchant và bí mật dạng cũ
		t.Fatal(n, err)
	}
	if strings.Contains(raw(), "v1:k1:") {
		t.Fatal(raw())
	}
	only := newService(t, m.db, m.mock, m.url, masterKeys("k2"))
	ref := m.topup2(only, "r1", 5000)
	b, h = mock.Sign(hookSecret+"a", ref, gateway.StatusPaid, 5000, "VND")
	if rep := only.HandleWebhook(context.Background(), m.channel.UID, gateway.WebhookRequest{Header: h, Body: b}); rep.Status != 200 {
		t.Fatal(rep)
	}
	m.expect(ref, "paid", 10_000)

	// Đổi khoá riêng của merchant: bí mật chuyển hết sang khoá mới, khoá cũ bị xoá, mọi thứ vẫn chạy.
	before := raw()
	if _, err := only.ReplaceMerchantKey(ctx, audit.CLI, m.id); err != nil {
		t.Fatal(err)
	}
	var keys int
	m.scan(&keys, `SELECT count(*) FROM merchant_keys WHERE merchant_id=(SELECT merchant_id FROM channels)`)
	if keys != 1 || raw() == before {
		t.Error("số khoá", keys)
	}
	ref = m.topup2(newService(t, m.db, m.mock, m.url, masterKeys("k2")), "r2", 5000)
	b, h = mock.Sign(hookSecret+"a", ref, gateway.StatusPaid, 5000, "VND")
	if rep := only.HandleWebhook(context.Background(), m.channel.UID, gateway.WebhookRequest{Header: h, Body: b}); rep.Status != 200 {
		t.Fatal(rep)
	}
	m.expect(ref, "paid", 15_000)
}

func (m *merchant) topup2(svc *payment.Service, reqID string, amount int64) string {
	m.Helper()
	c, err := svc.Authenticate(store.System(context.Background()), payment.Credentials{Bearer: m.key})
	if err != nil {
		m.Fatal(err)
	}
	tx, _, err := svc.CreateTopup(store.System(context.Background()), c, payment.TopupRequest{RequestID: reqID, AccountRef: "user-42", Channel: "main", Amount: amount})
	if err != nil {
		m.Fatal(err)
	}
	return tx.Ref
}

// Tiêu chí 7: hai merchant trùng mọi mã do họ tự đặt.
func TestMerchantIsolation(t *testing.T) {
	e := setup(t)
	a, b := e.merchant("a"), e.merchant("b")
	ra, rb := a.topup("same", 100_000), b.topup("same", 30_000)
	a.pay(ra, gateway.StatusPaid, 100_000)
	a.expect(ra, "paid", 100_000)
	b.expect(rb, "pending", 0)
	if code, _ := b.call("GET", "/api/v1/topups/"+ra, ""); code != 404 {
		t.Error("đọc được giao dịch của merchant khác", code)
	}
	if code, _ := b.call("GET", "/api/v1/transactions?after="+ra, ""); code != 404 {
		t.Error("dùng được cursor của merchant khác", code)
	}
	if _, out := b.call("GET", "/api/v1/transactions", ""); len(out["data"].([]any)) != 1 {
		t.Error(out)
	}
	// Database tự chặn trỏ chéo kể cả khi code sai.
	if _, err := e.db.Exec(store.System(context.Background()), `UPDATE transactions SET channel_id=$1 WHERE ref=$2`, b.channel.ID, ra); err == nil {
		t.Error("database cho phép giao dịch trỏ tới kênh của merchant khác")
	}
	if _, err := e.db.Exec(store.System(context.Background()), `UPDATE ledger_entries SET amount=1`); err == nil {
		t.Error("sổ cái sửa được")
	}
	// Khoá merchant: API dừng, webhook vẫn được xử lý.
	e.db.Exec(store.System(context.Background()), `UPDATE merchants SET enabled=false WHERE id=$1`, b.id)
	if code, _ := b.call("GET", "/api/v1/channels", ""); code != 401 {
		t.Error(code)
	}
	if code, _ := b.pay(rb, gateway.StatusPaid, 30_000); code != 200 {
		t.Error(code)
	}
}

func TestIdempotencyAndValidation(t *testing.T) {
	m := setup(t).merchant("a")
	var wg sync.WaitGroup
	var mu sync.Mutex
	refs, created := map[any]bool{}, 0
	for range 20 {
		wg.Go(func() {
			code, out := m.call("POST", "/api/v1/topups", body("r1", 5000))
			mu.Lock()
			defer mu.Unlock()
			refs[out["ref"]] = true
			if code == 201 {
				created++
			}
		})
	}
	wg.Wait()
	if len(refs) != 1 || created != 1 {
		t.Error(refs, created)
	}
	for _, c := range []struct {
		body string
		code int
	}{
		{body("r1", 6000), 409}, {body("r2", 999), 400}, {body("r3", 1_000_001), 400}, {body("r4", -5000), 400},
		{body("", 5000), 400}, {`{"amount":1.5}`, 400}, {`{"la":1}`, 400},
		{strings.Replace(body("r5", 5000), "main", "khac", 1), 404},
		{strings.Replace(body("r6", 5000), "}", `,"return_url":"javascript:alert(1)"}`, 1), 400},
	} {
		if code, out := m.call("POST", "/api/v1/topups", c.body); code != c.code {
			t.Errorf("%s: %d %v, muốn %d", c.body, code, out, c.code)
		}
	}
	for i := range 4 {
		m.topup(fmt.Sprint("p", i), 5000)
	}
	_, p1 := m.call("GET", "/api/v1/transactions?limit=3", "")
	_, p2 := m.call("GET", fmt.Sprintf("/api/v1/transactions?limit=3&after=%v", p1["next_after"]), "")
	if len(p1["data"].([]any)) != 3 || len(p2["data"].([]any)) != 2 || p2["next_after"] != nil {
		t.Error(p1, p2)
	}
}

// Đầu cuối qua trang thanh toán giả lập, gồm cả lúc webhook không tới.
func TestHostedPageFlow(t *testing.T) {
	m := setup(t).merchant("a")
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	_, out := m.call("POST", "/api/v1/topups", strings.Replace(body("r1", 5000), "}", `,"return_url":"https://shop.example/kq?x=1"}`, 1))
	ref := out["ref"].(string)
	res, err := noFollow.PostForm(out["pay_url"].(string), url.Values{"action": {"silent"}})
	if err != nil {
		t.Fatal(err)
	}
	m.expect(ref, "pending", 0)
	res, err = noFollow.Get(res.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://shop.example/kq?ref=" + ref + "&status=paid&x=1"; res.Header.Get("Location") != want {
		t.Error(res.StatusCode, res.Header)
	}
	m.expect(ref, "paid", 5000)
}
