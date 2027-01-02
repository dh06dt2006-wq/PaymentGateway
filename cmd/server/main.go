// Command server chạy PaymentGateway và các lệnh quản trị.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/admin"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/conformance"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/mock"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/momo"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/payos"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/paypal"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/sepay"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/stripe"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/vnpay"
	"github.com/dh06dt2006-wq/paymentgateway/internal/gateway/zalopay"
	"github.com/dh06dt2006-wq/paymentgateway/internal/jobs"
	"github.com/dh06dt2006-wq/paymentgateway/internal/mail"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/recon"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
	"github.com/dh06dt2006-wq/paymentgateway/internal/web"
)

const usage = `Cách dùng: server [lệnh]
  serve            chạy dịch vụ (mặc định)
  check            tự kiểm tra cấu hình, database, khoá chính, đường mạng
  setup-link       in link thiết lập lần đầu, khi chưa có tài khoản nào
  create-admin     -email; tạo quản trị nền tảng, in mật khẩu một lần
  reset-password   -email; in mật khẩu mới một lần
  reset-2fa        -email; gỡ xác thực hai bước khi mất điện thoại
  create-merchant  -code -name [-email]; email là tài khoản có quyền Quản trị ở merchant này
  add-member       -merchant -email; cho tài khoản quyền Quản trị ở merchant
  create-api-key   -merchant -name [-scopes] [-daily-limit VND=…,USD=…] [-refund-limit VND=…] [-ips] [-days] [-bearer]
  create-channel   -merchant -code -provider -currency -min -max [-name]; cấu hình JSON đọc từ stdin
  set-webhook      -merchant -url; lần đầu in ra khoá ký webhook
  set-origins      -merchant -origins https://shop.example,…; tên miền khách được quay về
  conformance      -app -webhook [-listen] [-base] [-quiet]; kiểm tra một plugin bằng core giả, không cần database
  healthcheck      kiểm tra dịch vụ đang chạy trên máy này
  rotate-keys      bọc lại khoá của mọi merchant bằng khoá đầu tiên trong MASTER_KEYS, hoặc bằng KMS_URL
  replace-key      -merchant; đổi khoá riêng của một merchant khi nghi bị lộ
  public-key       in MASTER_PUBLIC_KEY cho tiến trình ROLE=admin
  version          in phiên bản
Dùng bởi kịch bản sao lưu ở deploy/private:
  backup-seal, backup-open [-info], mark-backup, verify-data, after-restore`

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "lỗi:", err)
		os.Exit(1)
	}
}

func run() error {
	cmd, args := "serve", os.Args[1:]
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	if cmd == "healthcheck" { // cho Docker: image không có shell hay curl
		return healthcheck()
	}
	if cmd == "conformance" { // kiểm tra plugin, không cần database
		return runConformance(args)
	}
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	merchant := fs.String("merchant", "", "mã merchant")
	code := fs.String("code", "", "mã")
	name := fs.String("name", "", "tên hiển thị")
	email := fs.String("email", "", "email người quản trị")
	provider := fs.String("provider", "", "mã cổng")
	currency := fs.String("currency", "VND", "tiền tệ")
	minAmount := fs.Int64("min", 1000, "số tiền tối thiểu, đơn vị nhỏ nhất")
	maxAmount := fs.Int64("max", 50_000_000, "số tiền tối đa, đơn vị nhỏ nhất")
	scopes := fs.String("scopes", strings.Join(payment.PluginScopes, ","), "quyền của API key")
	limits := fs.String("daily-limit", "", "tổng tiền trừ thẻ mỗi ngày, ví dụ VND=10000000")
	refundLimits := fs.String("refund-limit", "", "tổng tiền hoàn cho khách mỗi ngày, ví dụ VND=10000000")
	ips := fs.String("ips", "", "IP hoặc CIDR được dùng key, cách nhau bằng dấu phẩy")
	days := fs.Int("days", 365, "hạn dùng API key, 0 là không hết hạn")
	bearer := fs.Bool("bearer", false, "gửi thẳng key thay vì ký từng yêu cầu")
	if cmd == "version" {
		fmt.Println(currentVersion())
		return nil
	}
	if f, ok := opsCommands[cmd]; ok {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		return f(store.System(ctx), cfg, args)
	}
	switch cmd {
	case "serve", "create-admin", "reset-2fa", "reset-password", "add-member", "create-merchant", "create-api-key", "create-channel", "set-webhook", "set-origins", "rotate-keys", "replace-key":
	default:
		return errors.New(usage)
	}
	hookURL := fs.String("url", "", "nơi ứng dụng nhận webhook")
	origins := fs.String("origins", "", "tên miền khách được quay về, dạng https://shop.example, cách nhau bằng dấu phẩy")
	fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	providers := []gateway.Provider{payos.New(), vnpay.New(cfg.Production), momo.New(cfg.Production), zalopay.New(cfg.Production), sepay.New(cfg.Production), paypal.New(cfg.Production), stripe.New(cfg.Production)} // cổng mới: thêm một dòng ở đây
	var mockPay http.Handler
	if cfg.EnableMock {
		m := mock.New(cfg.PublicURL)
		providers = append(providers, m)
		mockPay = m
	}
	svc := payment.New(db, gateway.NewRegistry(providers...), cfg.Box, cfg.PublicURL, log)
	svc.UseBilling(cfg.Billing)

	serveCtx := ctx
	ctx = store.System(ctx) // lệnh trên máy chủ; dịch vụ thì tự đặt phạm vi cho từng yêu cầu
	var merchantID int64
	if slices.Contains([]string{"create-api-key", "create-channel", "set-webhook", "set-origins", "replace-key", "add-member"}, cmd) {
		if merchantID, err = svc.MerchantID(ctx, *merchant); err != nil {
			return err
		}
	}
	switch cmd {
	case "create-merchant":
		if _, err := svc.CreateMerchant(ctx, audit.CLI, *code, *name, *email); err != nil {
			return err
		}
		fmt.Println("đã tạo merchant", *code)
		if *email == "" {
			fmt.Fprintln(os.Stderr, "Chưa ai vào được trang quản trị của merchant này. Cho quyền bằng: add-member -merchant", *code, "-email <email>")
		}
	case "create-api-key":
		n := payment.NewAPIKey{Name: *name, Scopes: list(*scopes), Bearer: *bearer, AllowedIPs: list(*ips), ValidFor: time.Duration(*days) * 24 * time.Hour}
		if n.DailyLimits, err = parseLimits("-daily-limit", list(*limits)); err != nil {
			return err
		}
		if n.RefundLimits, err = parseLimits("-refund-limit", list(*refundLimits)); err != nil {
			return err
		}
		key, err := svc.CreateAPIKey(ctx, audit.CLI, merchantID, n)
		if err != nil {
			return err
		}
		fmt.Println(key)
		fmt.Fprintln(os.Stderr, "Hãy lưu lại ngay, key này không xem lại được.")
	case "create-channel":
		var values map[string]string
		if err := json.NewDecoder(os.Stdin).Decode(&values); err != nil {
			return fmt.Errorf("cấu hình trên stdin phải là JSON {\"trường\":\"giá trị\"}: %w", err)
		}
		ch, err := svc.CreateChannel(ctx, audit.CLI, merchantID, payment.NewChannel{Code: *code, Provider: *provider, Name: *name,
			Currency: *currency, MinAmount: *minAmount, MaxAmount: *maxAmount, Config: values})
		if err != nil {
			return err
		}
		fmt.Println("webhook URL:", svc.WebhookURL(ch))
	case "set-webhook":
		secret, err := notify.New(db, cfg.Box, cfg.AllowPrivateWebhooks, log).SetURL(ctx, audit.CLI, merchantID, *hookURL)
		if err != nil {
			return err
		}
		if secret == "" {
			fmt.Fprintln(os.Stderr, "đã đổi địa chỉ, khoá ký giữ nguyên")
			return nil
		}
		fmt.Println(secret)
		fmt.Fprintln(os.Stderr, "Hãy lưu lại ngay, khoá này không xem lại được.")
	case "set-origins":
		if err := svc.SetReturnOrigins(ctx, audit.CLI, merchantID, list(*origins)); err != nil {
			return err
		}
		fmt.Println("đã lưu")
	case "rotate-keys":
		n, err := svc.RotateKeys(ctx, audit.CLI, cfg.UserKeys)
		if err != nil {
			return err
		}
		fmt.Printf("đã mã hoá lại %d khoá\n", n)
	case "replace-key":
		n, err := svc.ReplaceMerchantKey(ctx, audit.CLI, merchantID)
		if err != nil {
			return err
		}
		fmt.Printf("đã đổi khoá và niêm phong lại %d mục\n", n)
		fmt.Fprintln(os.Stderr, "Key của cổng có thể đã lộ cùng khoá cũ: hãy đổi cả ở phía cổng.")
	case "create-admin":
		pw, err := account.New(db, cfg.UserKeys).CreateUser(ctx, audit.CLI, *email, true)
		if err != nil {
			return err
		}
		fmt.Println("mật khẩu:", pw)
		fmt.Fprintln(os.Stderr, "Hãy lưu lại ngay, mật khẩu này không xem lại được. Đăng nhập tại", cfg.AdminURL+"/admin/")
	case "add-member":
		if err := account.New(db, cfg.UserKeys).SetMember(ctx, audit.CLI, merchantID, *email, account.Admin); err != nil {
			return err
		}
		fmt.Println("đã cho quyền Quản trị")
	case "reset-password":
		acc := account.New(db, cfg.UserKeys)
		id, err := acc.UserID(ctx, *email)
		if err != nil {
			return err
		}
		pw, err := acc.ResetPassword(ctx, audit.CLI, id)
		if err != nil {
			return err
		}
		fmt.Println("mật khẩu:", pw)
	case "reset-2fa":
		acc := account.New(db, cfg.UserKeys)
		id, err := acc.UserID(ctx, *email)
		if err == nil {
			err = acc.ResetTOTP(ctx, audit.CLI, id)
		}
		if err != nil {
			return err
		}
		fmt.Println("đã gỡ, lần đăng nhập sau phải thiết lập lại")
	case "serve":
		ctx, cancel := context.WithCancel(serveCtx)
		rec := recon.New(ctx, db, svc, log)
		defer rec.Wait() // chạy sau cancel, trước khi đóng database
		defer cancel()
		hooks := notify.New(db, cfg.Box, cfg.AllowPrivateWebhooks, log)
		o := web.Options{Limits: cfg.Limits, AdminURL: cfg.AdminURL, AdminHost: adminHost(cfg), Public: cfg.Role.Is(config.RolePublic), MockPay: mockPay, Ready: db.Ping, MetricsToken: cfg.MetricsToken,
			Metrics: func(ctx context.Context, w io.Writer) error { return ops.Metrics(ctx, db, w) }}
		if o.Public {
			o.Status = func(ctx context.Context) (ops.Status, error) { return ops.PublicStatus(ctx, db) }
		}
		if cfg.Role.Is(config.RoleAdmin) {
			acc := account.New(db, cfg.UserKeys)
			acc.UsePasskeys(cfg.AdminURL)
			if cfg.Mail != nil {
				acc.UseLinks(cfg.AdminURL)
			}
			o.Admin = admin.Handler(db, svc, acc, rec, hooks, admin.System{Version: currentVersion(), PublicURL: cfg.PublicURL, AdminURL: cfg.AdminURL, Signup: account.SignupPolicy(cfg.Signup), Check: newChecker(db, cfg).Run}, strings.HasPrefix(cfg.AdminURL, "https://"), log)
		}
		var background []func(context.Context)
		if cfg.Role.Is(config.RoleWorker) { // chạy nhiều bản được: mỗi việc do đúng một bản nhận
			background = []func(context.Context){
				func(ctx context.Context) { jobs.Run(ctx, svc, rec, cfg.ReconAt, log) },
				func(ctx context.Context) { jobs.Autopay(ctx, svc, log) },
				func(ctx context.Context) { jobs.Refunds(ctx, svc, log) },
				func(ctx context.Context) { jobs.Deliver(ctx, hooks, log) },
				func(ctx context.Context) { ops.Watch(ctx, db, log) },
				func(ctx context.Context) { mail.Run(ctx, db, cfg.Mail, log) },
			}
		}
		log.Info("khởi động", "version", currentVersion(), "role", cfg.Role)
		return serve(ctx, cfg.ListenAddr, web.TrustProxies(cfg.TrustedProxies, web.Handler(svc, log, o)), background, log)
	}
	return nil
}

func parseLimits(flag string, vs []string) (map[string]int64, error) {
	var out map[string]int64
	for _, v := range vs {
		cur, amount, _ := strings.Cut(v, "=")
		x, err := strconv.ParseInt(amount, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s %q phải có dạng VND=10000000", flag, v)
		}
		if out == nil {
			out = map[string]int64{}
		}
		out[cur] = x
	}
	return out, nil
}

// adminHost khác rỗng khi trang quản trị có tên miền riêng.
func adminHost(cfg config.Config) string {
	u, err := url.Parse(cfg.AdminURL)
	if err != nil || cfg.AdminURL == cfg.PublicURL {
		return ""
	}
	return u.Hostname()
}

func runConformance(args []string) error {
	fs := flag.NewFlagSet("conformance", flag.ExitOnError)
	app := fs.String("app", "http://127.0.0.1:9000", "địa chỉ ứng dụng cần kiểm tra, có hai đường dẫn thử /orders")
	hook := fs.String("webhook", "http://127.0.0.1:9000/webhook", "nơi ứng dụng nhận webhook")
	listen := fs.String("listen", "127.0.0.1:18099", "địa chỉ core giả")
	base := fs.String("base", "", "địa chỉ ứng dụng dùng để gọi core giả, mặc định là http://<listen>")
	quiet := fs.Duration("quiet", time.Second, "chờ bao lâu để chắc ứng dụng không giao hàng sai; tăng lên nếu ứng dụng xử lý qua hàng đợi")
	fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	kit := conformance.New(cmp.Or(*base, "http://"+*listen), conformance.Config{App: *app, Webhook: *hook, Quiet: *quiet})
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: kit, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(l)
	defer srv.Close()
	fmt.Printf("core giả:      %s\nAPI key:       %s\nkhoá webhook:  %s\n\n", cmp.Or(*base, "http://"+*listen), conformance.APIKey, conformance.WebhookSecret)
	failed := kit.Run(ctx, func(r conformance.Result) {
		if r.Err != nil {
			fmt.Printf("HỎNG  %s\n      %s\n", r.Name, strings.ReplaceAll(r.Err.Error(), "\n", "\n      "))
			return
		}
		fmt.Println("đạt  ", r.Name)
	})
	if failed > 0 {
		return fmt.Errorf("%d tình huống chưa đạt", failed)
	}
	return ctx.Err()
}

func serve(ctx context.Context, addr string, h http.Handler, background []func(context.Context), log *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute}
	var wg sync.WaitGroup
	for _, f := range background {
		wg.Go(func() { f(ctx) })
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("đang chạy", "addr", addr)

	var err error
	select {
	case err = <-errc:
	case <-ctx.Done():
		sctx, scancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer scancel()
		err = srv.Shutdown(sctx)
	}
	cancel()
	wg.Wait()
	return err
}

// list tách chuỗi theo dấu phẩy, bỏ phần rỗng.
func list(v string) (out []string) {
	for s := range strings.SplitSeq(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func healthcheck() error {
	_, port, err := net.SplitHostPort(config.ListenAddr())
	if err != nil {
		return err
	}
	c := http.Client{Timeout: 3 * time.Second}
	res, err := c.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return nil
}
