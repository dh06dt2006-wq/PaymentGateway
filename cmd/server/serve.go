package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/admin"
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

// newService trả thêm trang thanh toán của cổng giả lập, nil khi không bật.
func newService(cfg config.Config, db *pgxpool.Pool, log *slog.Logger) (*payment.Service, http.Handler) {
	providers := []gateway.Provider{payos.New(), vnpay.New(cfg.Production), momo.New(cfg.Production), zalopay.New(cfg.Production),
		sepay.New(cfg.Production), paypal.New(cfg.Production), stripe.New(cfg.Production)} // cổng mới: thêm vào đây
	var mockPay http.Handler
	if cfg.EnableMock {
		m := mock.New(cfg.PublicURL)
		providers, mockPay = append(providers, m), m
	}
	svc := payment.New(db, gateway.NewRegistry(providers...), cfg.Box, cfg.PublicURL, log)
	svc.UseBilling(cfg.Billing)
	return svc, mockPay
}

func serve(c *cli) error {
	if err := c.load(); err != nil {
		return err
	}
	cfg, log := c.cfg, c.log
	ctx, cancel := context.WithCancel(c.ctx) // không có phạm vi: mỗi yêu cầu tự đặt
	defer cancel()
	db, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	svc, mockPay := newService(cfg, db, log)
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
	return listen(ctx, cfg.ListenAddr, web.TrustProxies(cfg.TrustedProxies, web.Handler(svc, log, o)), background, log)
}

func listen(ctx context.Context, addr string, h http.Handler, background []func(context.Context), log *slog.Logger) error {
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

// adminHost khác rỗng khi trang quản trị có tên miền riêng.
func adminHost(cfg config.Config) string {
	if cfg.AdminURL == cfg.PublicURL {
		return ""
	}
	u, _ := url.Parse(cfg.AdminURL) // config đã kiểm tra
	return u.Hostname()
}

func healthcheck(*cli) error {
	_, port, err := net.SplitHostPort(config.ListenAddr())
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New(res.Status)
	}
	return nil
}

func runConformance(c *cli) error {
	app := c.flags.String("app", "http://127.0.0.1:9000", "địa chỉ ứng dụng cần kiểm tra, có hai đường dẫn thử /orders")
	hook := c.flags.String("webhook", "http://127.0.0.1:9000/webhook", "nơi ứng dụng nhận webhook")
	addr := c.flags.String("listen", "127.0.0.1:18099", "địa chỉ core giả")
	base := c.flags.String("base", "", "địa chỉ ứng dụng dùng để gọi core giả, mặc định là http://<listen>")
	quiet := c.flags.Duration("quiet", time.Second, "chờ bao lâu để chắc ứng dụng không giao hàng sai; tăng lên nếu ứng dụng xử lý qua hàng đợi")
	if err := c.flags.Parse(c.args); err != nil {
		return err
	}
	kit := conformance.New(cmp.Or(*base, "http://"+*addr), conformance.Config{App: *app, Webhook: *hook, Quiet: *quiet})
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: kit, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(l)
	defer srv.Close()
	fmt.Fprintf(c.out, "core giả:      %s\nAPI key:       %s\nkhoá webhook:  %s\n\n", cmp.Or(*base, "http://"+*addr), conformance.APIKey, conformance.WebhookSecret)
	failed := kit.Run(c.ctx, func(r conformance.Result) {
		if r.Err != nil {
			fmt.Fprintf(c.out, "HỎNG  %s\n      %s\n", r.Name, strings.ReplaceAll(r.Err.Error(), "\n", "\n      "))
			return
		}
		fmt.Fprintln(c.out, "đạt  ", r.Name)
	})
	if failed > 0 {
		return fmt.Errorf("%d tình huống chưa đạt", failed)
	}
	return c.ctx.Err()
}
