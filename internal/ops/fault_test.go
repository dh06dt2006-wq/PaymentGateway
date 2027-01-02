package ops

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/mail"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/testdb"
)

// bench là một bản cài có một merchant, một kênh và dữ liệu đủ để mọi phép kiểm tra có việc làm.
type bench struct {
	*testing.T
	ctx  context.Context
	db   *pgxpool.Pool
	svc  *payment.Service
	id   int64
	self *httptest.Server
	page http.HandlerFunc
}

func newBench(t *testing.T) *bench {
	b := &bench{T: t, ctx: store.System(context.Background()), db: testdb.New(t)}
	b.svc = payment.New(b.db, gateway.NewRegistry(mock.New("http://x")), secret.LocalBox(keys(t, "k1", 'a')), "http://x", slog.New(slog.DiscardHandler))
	var err error
	b.id, err = b.svc.CreateMerchant(b.ctx, audit.CLI, "a", "A", "")
	b.must(err)
	_, err = b.svc.CreateChannel(b.ctx, audit.CLI, b.id, payment.NewChannel{Code: "main", Provider: "mock", Currency: "VND", MinAmount: 1, MaxAmount: 10, Config: map[string]string{"secret": "s"}})
	b.must(err)
	b.page = func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }
	b.self = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b.page(w, r) }))
	t.Cleanup(b.self.Close)
	return b
}

func (b *bench) must(err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

func (b *bench) sql(q string, args ...any) {
	b.Helper()
	_, err := b.db.Exec(b.ctx, q, args...)
	b.must(err)
}

func (b *bench) checker() Checker {
	return Checker{DB: b.db, Svc: b.svc, Cfg: config.Config{Box: secret.LocalBox(keys(b.T, "k1", 'a')), PublicURL: b.self.URL}, Client: b.self.Client()}
}

// check trả kết quả các mục có tên name, mỗi mục một dòng "mức nội dung".
func (b *bench) check(c Checker, name string) (out string) {
	b.Helper()
	for _, r := range c.Run(b.ctx) {
		if r.Name == name {
			out += r.Mark() + " " + r.Detail + "\n"
		}
	}
	return out
}

func (b *bench) want(got, want string) {
	b.Helper()
	if !strings.Contains(got, want) {
		b.Errorf("%q thiếu %q", got, want)
	}
}

func TestDatabaseFaults(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	log := slog.New(slog.DiscardHandler)
	b.sql(`INSERT INTO admin_users (email, password_hash, is_platform_admin) VALUES ('a@x.vn','x',true)`)
	long := time.Now().Add(-72 * time.Hour)
	for _, verified := range []bool{false, true} {
		testdb.Retry(t, b.ctx, func(ctx context.Context) error { return MarkBackup(ctx, b.db, long, verified) })
	}
	var st State
	testdb.Retry(t, b.ctx, func(ctx context.Context) (err error) { st, err = Load(ctx, b.db); return err })
	if !st.StaleBackup() || st.Verified == nil {
		t.Error(st)
	}
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { // worker chết đã lâu, vừa sống lại
		b.sql(`DELETE FROM incidents`)
		b.sql(`INSERT INTO system_state (key, value) VALUES ($1,'2020-01-01T00:00:00Z') ON CONFLICT (key) DO UPDATE SET value=excluded.value`, keyWorker)
		return Tick(ctx, b.db, log)
	})
	b.must(MarkBackup(b.ctx, b.db, time.Now(), false))
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { // sao lưu đã chạy lại
		b.sql(`UPDATE incidents SET ended_at=NULL, mailed=true, seen_at=now()-interval '1 hour' WHERE kind=$1`, KindBackup)
		return Tick(ctx, b.db, log)
	})
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { _, err := PublicStatus(ctx, b.db); return err })
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { return Metrics(ctx, b.db, io.Discard) })
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { return SetNotice(ctx, b.db, audit.CLI, "x") })
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { _, err := VerifyData(ctx, b.db, b.svc, nil); return err })
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { _, err := AfterRestore(ctx, b.db, long); return err })
	b.want(b.check(b.checker(), "Sau khôi phục"), "Chú ý")
	testdb.Retry(t, b.ctx, func(ctx context.Context) error { return AckRestore(ctx, b.db, audit.CLI) })

	// Trang tự kiểm tra không được im lặng khi database trục trặc: lần nào cũng có ít nhất một mục hỏng.
	b.must(MarkBackup(b.ctx, b.db, time.Now(), false))
	quiet := 0
	n, _ := testdb.Sweep(b.ctx, func(ctx context.Context) error {
		for _, r := range b.checker().Run(ctx) {
			if r.Level == Bad {
				return nil
			}
		}
		quiet++
		return nil
	})
	if n < 5 || quiet != 1 {
		t.Error("lần không báo gì", quiet, "trên", n)
	}
}

func TestCheckConfig(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	c := b.checker()
	c.Cfg.EnableMock, c.Cfg.AllowPrivateWebhooks, c.Cfg.Mail = true, true, &mail.Config{Host: "smtp.x.vn"}
	c.Cfg.Signup.TermsURL = "https://x.vn/dk"
	b.want(b.check(c, "Cổng giả lập"), "Chú ý")
	b.want(b.check(c, "Webhook nội bộ"), "Chú ý")
	b.want(b.check(c, "Reverse proxy"), "Chú ý")
	b.want(b.check(c, "Tự đăng ký"), "https://x.vn/dk")
	b.want(b.check(c, "Email"), "Đạt Gửi qua smtp.x.vn")
	c.Cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	if s := b.check(c, "Reverse proxy"); s != "" {
		t.Error(s)
	}

	// Khoá: tiến trình không được mở, và khoá cũ còn sót.
	c.Cfg.Box = secret.NewBox(keys(t, "k1", 'a').Wrapper(), nil, "admin", true)
	b.want(b.check(c, "Khoá chính"), "Đạt Tiến trình này không được giao quyền")
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(s, 32))) }
	both, err := secret.ParseKeyring("k2:" + b64("b") + ",k1:" + b64("a"))
	b.must(err)
	c = b.checker()
	c.Svc = payment.New(b.db, nil, secret.LocalBox(both), "http://x", slog.New(slog.DiscardHandler))
	b.want(b.check(c, "Khoá chính"), "Chú ý Còn 1 mục")

	// Người quản trị và tiến trình nền.
	b.sql(`INSERT INTO admin_users (email, password_hash, is_platform_admin) VALUES ('a@x.vn','x',true), ('b@x.vn','x',true)`)
	b.want(b.check(c, "Quản trị"), "Đạt 2 quản trị")
	seen := func(v string) {
		b.sql(`INSERT INTO system_state (key, value) VALUES ($1,$2) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, keyWorker, v)
	}
	seen(time.Now().UTC().Format(time.RFC3339))
	b.want(b.check(c, "Tiến trình nền"), "Đạt Đang chạy")
	seen("2020-01-01T00:00:00Z")
	b.want(b.check(c, "Tiến trình nền"), "Hỏng Đã dừng từ 01/01/2020")
	b.sql(`INSERT INTO system_state (key, value) VALUES ($1,'hôm qua')`, keyBackup)
	b.want(b.check(c, "Sao lưu"), "Hỏng")
	if _, err := Load(b.ctx, b.db); err == nil {
		t.Error("mốc thời gian hỏng phải báo")
	}

	// Ví của bản cũ lệch sổ: bản sao lưu có thể thiếu dữ liệu.
	b.sql(`INSERT INTO wallets (merchant_id, account_ref, currency, balance) VALUES ($1,'u','VND',70)`, b.id)
	if _, err := VerifyData(b.ctx, b.db, b.svc, nil); err == nil || !strings.Contains(err.Error(), "1 ví") {
		t.Error(err)
	}
	b.sql(`DELETE FROM schema_migrations WHERE name=(SELECT max(name) FROM schema_migrations)`)
	b.want(b.check(c, "Cấu trúc database"), "Chú ý Còn 1 bước")
}

func TestServerReport(t *testing.T) {
	t.Parallel()
	now := time.Now()
	good := server{Version: 160004, Now: now, TLS: true, Host: "db.x.vn", Used: 3, Most: 100}
	for name, c := range map[string]struct {
		change     func(*server)
		production bool
		want       string
	}{
		"tốt":                  {func(*server) {}, true, "Đạt Database"},
		"bản cũ":               {func(s *server) { s.Version = 140000 }, true, "Chú ý Database"},
		"lệch giờ":             {func(s *server) { s.Now = now.Add(-time.Minute) }, true, "Đạt Database, Hỏng Đồng hồ"},
		"quyền quá rộng":       {func(s *server) { s.Bypass = true }, true, "Đạt Database, Hỏng Quyền database"},
		"quyền rộng lúc thử":   {func(s *server) { s.Bypass = true }, false, "Đạt Database, Chú ý Quyền database"},
		"không mã hoá":         {func(s *server) { s.TLS = false }, true, "Đạt Database, Hỏng Mã hoá database"},
		"trong mạng nội bộ":    {func(s *server) { s.TLS, s.Host = false, "10.0.0.5" }, true, "Đạt Database"},
		"cùng máy, qua socket": {func(s *server) { s.TLS, s.Host = false, "/run/pg" }, true, "Đạt Database"},
	} {
		s := good
		c.change(&s)
		var r report
		s.report(&r, now, c.production)
		var got []string
		for _, x := range r.rs {
			got = append(got, x.Mark()+" "+x.Name)
		}
		if g := strings.Join(got, ", "); g != c.want {
			t.Errorf("%s: %s", name, g)
		}
	}
}

// answer thay đường mạng ra ngoài.
type answer func(*http.Request) (*http.Response, error)

func (f answer) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckNetwork(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	c := b.checker()
	b.want(b.check(c, "Địa chỉ công khai"), "Đạt")
	if s := b.check(c, "Chứng chỉ HTTPS"); s != "" {
		t.Error(s)
	}
	old := *b.self.Certificate()
	old.NotAfter = time.Now().Add(50 * time.Hour)
	local := b.self.Client().Transport
	c.Client = &http.Client{Transport: answer(func(r *http.Request) (*http.Response, error) {
		res, err := local.RoundTrip(r)
		if err == nil {
			res.TLS.PeerCertificates[0] = &old
		}
		return res, err
	})}
	b.want(b.check(c, "Chứng chỉ HTTPS"), "Chú ý Còn 2 ngày")
	c.Cfg.PublicURL = "http://\x7f"
	b.want(b.check(c, "Địa chỉ công khai"), "Chú ý")

	// Không đi theo chuyển hướng: trang khác trả lời thay thì không phải dịch vụ này.
	plain := httptest.NewServer(http.RedirectHandler("/readyz", http.StatusFound))
	defer plain.Close()
	c.Client, c.Cfg.PublicURL = nil, plain.URL
	b.want(b.check(c, "Địa chỉ công khai"), "Hỏng "+plain.URL+" trả mã 302")

	// Đường ra tới cổng: VNPAY theo địa chỉ merchant nhập, cổng khác theo danh sách.
	b.sql(`INSERT INTO channels (merchant_id, uid, code, provider, name, currency, min_amount, max_amount, settings, enabled) VALUES
		($1,'v','v','vnpay','V','VND',1,2,'{"api_url":"https://vnp.example/x/y"}',true), ($1,'s','s','stripe','S','VND',1,2,'{}',true), ($1,'m','m','momo','M','VND',1,2,'{}',true)`, b.id)
	c.Client = &http.Client{Transport: answer(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		switch r.URL.Host {
		case "vnp.example":
			rec.Header().Set("Date", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
		case "api.stripe.com":
			return nil, errors.New("tường lửa chặn")
		}
		return rec.Result(), nil
	})}
	b.want(b.check(c, "Đồng hồ"), "so với https://vnp.example")
	b.want(b.check(c, "Gọi ra api.stripe.com"), "Hỏng Không tới được")
	b.want(b.check(c, "Gọi ra test-payment.momo.vn"), "Đạt Tới được")
}

func TestStatusAndWatch(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	b.must(Tick(b.ctx, b.db, slog.New(slog.DiscardHandler)))
	b.sql(`INSERT INTO incidents (kind, detail) VALUES ($1,'x')`, KindHooks)
	s, err := PublicStatus(b.ctx, b.db)
	if err != nil || s.OK || s.Parts[1].Note != "Đang chậm. Kết quả sẽ tới muộn hơn bình thường." {
		t.Error(s, err)
	}
	if n := ProviderName("moi"); n != "moi" {
		t.Error(n)
	}
	var out bytes.Buffer
	b.db.Close()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		Watch(ctx, b.db, slog.New(slog.NewTextHandler(&out, nil)))
	})
	if strings.Count(out.String(), "bộ giám sát lỗi") != 2 {
		t.Error(out.String())
	}
}
