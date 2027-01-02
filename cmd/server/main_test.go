package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/conformance"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// Các bài ở đây đặt biến môi trường nên không chạy song song.

type bench struct {
	*testing.T
	db  *pgxpool.Pool
	url string // DATABASE_URL
}

func (b *bench) sql(q string) {
	b.Helper()
	if _, err := b.db.Exec(store.System(b.Context()), q); err != nil {
		b.Fatal(err)
	}
}

func key(b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32))
}

func newBench(t *testing.T) *bench {
	db := testdb.New(t)
	b := &bench{t, db, db.Config().ConnString()}
	b.env("DATABASE_URL", b.url, "MASTER_KEYS", "k1:"+key('a'), "PUBLIC_URL", "http://pay.example", "ADMIN_URL", "http://admin.example", "ENABLE_MOCK", "true",
		"LISTEN_ADDR", "127.0.0.1:0", "WEBHOOK_ALLOW_PRIVATE", "true")
	return b
}

func (b *bench) env(kv ...string) {
	for i := 0; i < len(kv); i += 2 {
		b.Setenv(kv[i], kv[i+1])
	}
}

func (b *bench) try(in string, args ...string) (out, errOut string, err error) {
	var o, e bytes.Buffer
	err = run(b.Context(), args, strings.NewReader(in), &o, &e)
	return o.String(), e.String(), err
}

func (b *bench) ok(want, in string, args ...string) string {
	b.Helper()
	out, _, err := b.try(in, args...)
	if err != nil || !strings.Contains(out, want) {
		b.Fatalf("%v: %q %v, muốn %q", args, out, err, want)
	}
	return strings.TrimSpace(out)
}

func (b *bench) fail(want, in string, args ...string) {
	b.Helper()
	out, _, err := b.try(in, args...)
	if err == nil || !strings.Contains(err.Error(), want) || out != "" {
		b.Errorf("%v: %q %v, muốn lỗi %q", args, out, err, want)
	}
}

func TestManage(t *testing.T) {
	b := newBench(t)
	link := b.ok("http://admin.example/admin/setup?token=", "", "setup-link")
	if strings.Contains(link, "\n") {
		t.Error("stdout chỉ được có link, để kịch bản đọc")
	}
	b.ok("mật khẩu: ", "", "create-admin", "-email", "a@x.vn")
	b.fail("", "", "create-admin", "-email", "a@x.vn")
	b.fail("", "", "setup-link") // đã có tài khoản
	b.ok("mật khẩu: ", "", "reset-password", "-email", "a@x.vn")
	b.ok("đã gỡ", "", "reset-2fa", "-email", "a@x.vn")
	b.fail("", "", "reset-2fa", "-email", "la@x.vn")

	b.ok("đã tạo merchant shop", "", "create-merchant", "-code", "shop", "-name", "S", "-email", "a@x.vn")
	b.fail("", "", "create-merchant", "-code", "shop", "-name", "S")
	if _, e, err := b.try("", "create-merchant", "-code", "b", "-name", "B"); err != nil || !strings.Contains(e, "add-member -merchant b") {
		t.Error(e, err)
	}
	b.ok("đã cho quyền", "", "add-member", "-merchant", "b", "-email", "a@x.vn")
	b.fail("", "", "add-member", "-merchant", "b", "-email", "la@x.vn")

	if k := b.ok("pgk_", "", "create-api-key", "-merchant", "shop", "-name", "k", "-bearer", "-daily-limit", "VND=5, USD=6", "-scopes", "payment:read,card:charge"); strings.Contains(k, "\n") {
		t.Error(k)
	}
	b.ok("pgs_", "", "create-api-key", "-merchant", "shop", "-name", "k2", "-ips", "10.0.0.0/8")
	b.fail("", "", "create-api-key", "-merchant", "shop")
	b.fail("không có merchant", "", "create-api-key", "-merchant", "la", "-name", "k")
	b.fail("-daily-limit", "", "create-api-key", "-merchant", "shop", "-name", "k", "-daily-limit", "VND")
	b.fail("-refund-limit", "", "create-api-key", "-merchant", "shop", "-name", "k", "-refund-limit", "VND=x")

	channel := []string{"create-channel", "-merchant", "shop", "-code", "main", "-provider", "mock", "-name", "M"}
	b.fail("phải là JSON", "x", channel...)
	b.ok("http://pay.example/webhooks/", `{"secret":"s"}`, channel...)
	b.fail("", `{"secret":"s"}`, channel...)
	b.ok("whsec_", "", "set-webhook", "-merchant", "shop", "-url", "http://127.0.0.1:1/")
	b.ok("", "", "set-webhook", "-merchant", "shop", "-url", "http://127.0.0.1:2/")
	b.fail("URL", "", "set-webhook", "-merchant", "shop", "-url", "x")
	b.ok("đã lưu", "", "set-origins", "-merchant", "shop", "-origins", "https://a.vn, https://b.vn")
	b.fail("", "", "set-origins", "-merchant", "shop", "-origins", "x")
	b.ok("niêm phong lại 3 mục", "", "replace-key", "-merchant", "shop") // key của kênh, khoá webhook, API key

	b.env("MASTER_KEYS", "k2:"+key('b')+",k1:"+key('a'))
	b.ok("đã mã hoá lại", "", "rotate-keys")
	b.env("MASTER_KEYS", "k2:"+key('b'))
	b.ok("niêm phong lại 3 mục", "", "replace-key", "-merchant", "shop")
	b.env("MASTER_KEYS", "k3:"+key('c'))
	b.fail("", "", "replace-key", "-merchant", "shop")
	b.fail("", "", "rotate-keys")
}

func TestOps(t *testing.T) {
	b := newBench(t)
	u, _ := url.Parse(b.url)
	name := strings.TrimPrefix(u.Path, "/")
	const at = "2026-12-25T00:00:00Z"
	if pub := b.ok("", "", "public-key"); len(pub) < 40 {
		t.Error(pub)
	}
	b.ok("", "", "mark-backup", "-at", at, "-verified")
	b.fail("thiếu -at", "", "mark-backup")
	b.fail("invalid value", "", "mark-backup", "-at", "hôm qua")

	b.ok("1 merchant", "", "verify-data", "-db", func() string { b.ok("", "", "create-merchant", "-code", "a", "-name", "A"); return name }())
	b.ok("đã tạm dừng 0", "", "after-restore", "-db", name, "-at", at)
	b.fail("thiếu -at", "", "after-restore", "-db", name)
	b.fail("thiếu -db", "", "verify-data")
	b.fail("", "", "verify-data", "-db", "khong_co")
	b.sql(`INSERT INTO channels (merchant_id, code, name, uid, provider, currency, min_amount, max_amount) SELECT id, 'c', 'C', 'u', 'mock', 'VND', 1, 2 FROM merchants`)
	b.sql(`INSERT INTO transactions (merchant_id, channel_id, ref, request_id, account_ref, amount, currency, status, expires_at, created_at) SELECT merchant_id, id, 'r', 'r', '', 1, 'VND', 'expired', now(), '2026-12-25T00:00:00Z' FROM channels`)
	b.ok("25/12/2026 07:00", "", "verify-data", "-db", name)

	// Bản sao lưu: niêm phong, xem thông tin không cần khoá, mở lại đúng như cũ.
	sealed, _, err := b.try("dữ liệu", "backup-seal")
	if err != nil || strings.Contains(sealed, "dữ liệu") {
		t.Fatal(err)
	}
	b.ok("dữ liệu", sealed, "backup-open")
	b.ok(" dev k1", sealed, "backup-open", "-info")
	b.fail("", "x", "backup-open", "-info")
	b.fail("", sealed[:len(sealed)-1], "backup-open")

	self := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
	b.env("PUBLIC_URL", self.URL)
	defer self.Close()
	if out, _, err := b.try("", "check"); err == nil || err.Error() != "1 mục hỏng" || !strings.Contains(out, "Xem lại lịch chạy sao lưu") {
		t.Error(out, err)
	}
	b.ok("", "", "mark-backup", "-at", time.Now().Format(time.RFC3339))
	b.ok("Database", "", "check")

	b.ok("", `{"secret":"s"}`, "create-channel", "-merchant", "a", "-code", "main", "-provider", "mock", "-name", "M")
	b.env("MASTER_KEYS", "k9:"+key('z'))
	b.fail("", "", "verify-data", "-db", name)

	b.env("DATABASE_URL", "host=127.0.0.1")
	b.fail("postgres://", "", "verify-data", "-db", "x")
	b.env("DATABASE_URL", "postgres://127.0.0.1:1/x?connect_timeout=1")
	for _, args := range [][]string{{"serve"}, {"mark-backup"}, {"verify-data", "-db", "x"}, {"rotate-keys"}} {
		b.fail("", "", args...)
	}
	b.env("DATABASE_URL", "postgres://x:la/")
	b.fail("", "", "check")
	b.env("MASTER_KEYS", "", "KMS_URL", "http://127.0.0.1:1/v1/transit/keys/x", "KMS_TOKEN", "t", "ADMIN_KEYS", "k1:"+key('a'))
	for _, args := range [][]string{{"public-key"}, {"backup-seal"}, {"backup-open"}} {
		b.fail("cần MASTER_KEYS", "", args...)
	}
	b.env("DATABASE_URL", "")
	for _, args := range [][]string{{"serve"}, {"check"}, {"mark-backup"}, {"verify-data"}, {"public-key"}} {
		b.fail("thiếu DATABASE_URL", "", args...)
	}
}

func TestServe(t *testing.T) {
	b := newBench(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	b.env("LISTEN_ADDR", addr, "SMTP_URL", "smtps://u:p@127.0.0.1:1", "MAIL_FROM", "a@x.vn", "METRICS_TOKEN", "0123456789abcdef")
	if _, _, err := b.try(""); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Error("cổng mạng đang bận", err)
	}
	l.Close()
	b.fail("refused", "", "healthcheck")

	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- run(ctx, nil, nil, io.Discard, io.Discard) }()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, _, err := b.try("", "healthcheck"); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal(err)
		}
	}
	get := func(host, path, token string) (int, string) {
		r, _ := http.NewRequest("GET", "http://"+addr+path, nil)
		r.Host = host
		r.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	for _, c := range []struct {
		host, path string
		want       int
	}{{"admin.example", "/admin/login", 200}, {"pay.example", "/admin/login", 404}, {"pay.example", "/status", 200}, {"pay.example", "/metrics", 200}} {
		if code, body := get(c.host, c.path, "0123456789abcdef"); code != c.want {
			t.Error(c, code, body)
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Error("dừng bình thường không phải là lỗi", err)
	}

	b.env("LISTEN_ADDR", "x")
	b.fail("", "", "healthcheck")
	if adminHost(config.Config{PublicURL: "http://a", AdminURL: "http://a"}) != "" {
		t.Error("chung tên miền")
	}
	sick := httptest.NewServer(http.NotFoundHandler())
	defer sick.Close()
	b.env("LISTEN_ADDR", strings.TrimPrefix(sick.URL, "http://"))
	b.fail("404", "", "healthcheck")
}

func TestConformanceCommand(t *testing.T) {
	b := &bench{T: t}
	app := httptest.NewServer(http.NotFoundHandler())
	defer app.Close()
	out, _, err := b.try("", "conformance", "-app", app.URL, "-webhook", app.URL, "-listen", "127.0.0.1:0", "-quiet", "1ms")
	if err == nil || !strings.Contains(err.Error(), "chưa đạt") || !strings.Contains(out, "HỎNG  Trả tiền bình thường\n      POST /orders trả 404") {
		t.Error(out, err)
	}
	b.fail("address already in use", "", "conformance", "-listen", strings.TrimPrefix(app.URL, "http://"))
	b.fail("not defined", "", "conformance", "-la")
	if _, e, err := b.try("", "conformance", "-h"); err != nil || !strings.Contains(e, "core giả") {
		t.Error("hỏi cách dùng không phải là lỗi", e, err)
	}
}

// goodApp giao hàng đúng chuẩn: kiểm tra chữ ký, hỏi lại core, so tiền rồi mới giao một lần.
func goodApp(core string) http.Handler {
	type order struct {
		ID       string `json:"order_id"`
		Amount   int64
		Currency string
		times    int
	}
	var mu sync.Mutex
	orders := map[string]*order{}
	call := func(method, path string, body []byte) (p payment.PaymentView) {
		r, _ := http.NewRequest(method, core+path, bytes.NewReader(body))
		ts, nonce := fmt.Sprint(time.Now().Unix()), rand.Text()
		for k, v := range map[string]string{"X-Key-Id": conformance.KeyID, "X-Timestamp": ts, "X-Nonce": nonce, "X-Signature": payment.SignRequest(conformance.APIKey, ts, nonce, method, path, body)} {
			r.Header.Set(k, v)
		}
		if res, err := http.DefaultClient.Do(r); err == nil {
			defer res.Body.Close()
			json.NewDecoder(res.Body).Decode(&p)
		}
		return p
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/orders":
			o := new(order)
			json.Unmarshal(body, o)
			mu.Lock()
			orders[o.ID] = o
			mu.Unlock()
			b, _ := json.Marshal(map[string]any{"request_id": o.ID, "amount": o.Amount, "currency": o.Currency})
			json.NewEncoder(w).Encode(map[string]string{"checkout_url": call("POST", "/api/v1/payments", b).CheckoutURL})
		case r.Method == "GET":
			mu.Lock()
			defer mu.Unlock()
			n := orders[strings.TrimPrefix(r.URL.Path, "/orders/")].times
			json.NewEncoder(w).Encode(map[string]any{"paid": n > 0, "times_paid": n})
		default:
			var ts int64
			fmt.Sscanf(r.Header.Get("X-Signature"), "t=%d", &ts)
			at := time.Unix(ts, 0)
			_, want, _ := strings.Cut(notify.Sign(at, string(body), conformance.WebhookSecret), ",")
			if time.Since(at).Abs() > 5*time.Minute || !strings.Contains(r.Header.Get("X-Signature"), want) {
				w.WriteHeader(401)
				return
			}
			var m struct{ Data struct{ ID string } }
			json.Unmarshal(body, &m)
			p := call("GET", "/api/v1/payments/"+m.Data.ID, nil)
			mu.Lock()
			defer mu.Unlock()
			if o := orders[p.RequestID]; o != nil && p.Status == "paid" && p.Amount == o.Amount && *p.PaidAmount == o.Amount && p.Currency == o.Currency {
				o.times = 1
			}
		}
	})
}

func TestConformancePasses(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	app := httptest.NewServer(goodApp("http://" + addr))
	defer app.Close()
	b := &bench{T: t}
	if out, _, err := b.try("", "conformance", "-app", app.URL, "-webhook", app.URL+"/webhook", "-listen", addr, "-quiet", "5ms"); err != nil || strings.Contains(out, "HỎNG") {
		t.Error(out, err)
	}
}

func TestMain_(t *testing.T) {
	code := 0
	args := os.Args
	exit = func(c int) { code = c }
	defer func() { exit, os.Args = os.Exit, args }()
	os.Args = []string{"server", "version"}
	if main(); code != 0 {
		t.Error(code)
	}
	os.Args = []string{"server", "la"}
	if main(); code != 1 {
		t.Error("lệnh lạ phải có mã thoát khác 0")
	}
	if !strings.Contains(usage, "serve") {
		t.Error(usage)
	}
	for name := range commands { // lệnh nào cũng phải có trong lời hướng dẫn
		if !strings.Contains(usage, name) {
			t.Error("thiếu hướng dẫn cho", name)
		}
	}
}

func TestVersion(t *testing.T) {
	dev := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "0123456789abcdef"}}}
	for want, got := range map[string]string{"v1.2.3": versionOf("v1.2.3", dev), "dev-0123456789ab": versionOf("", dev), "dev": versionOf("", nil)} {
		if got != want {
			t.Error(got, want)
		}
	}
	if v, _ := json.Marshal(currentVersion()); len(v) < 3 {
		t.Error("rỗng")
	}
}
