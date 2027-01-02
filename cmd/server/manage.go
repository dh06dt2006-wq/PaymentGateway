package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/audit"
	"github.com/dh06dt2006-wq/paymentgateway/internal/notify"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Các lệnh quản trị gõ trên máy chủ. Chúng thấy mọi merchant.

// withDB nạp cấu hình, mở database (nâng cấp nếu cần) rồi chạy do.
func (c *cli) withDB(do func(db *pgxpool.Pool) error) error {
	if err := c.load(); err != nil {
		return err
	}
	c.ctx = store.System(c.ctx)
	db, err := store.Open(c.ctx, c.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	return do(db)
}

// withMerchant là withDB cho lệnh nhắm vào một merchant.
func (c *cli) withMerchant(do func(svc *payment.Service, db *pgxpool.Pool, merchantID int64) error) error {
	code := c.flags.String("merchant", "", "mã merchant")
	return c.withDB(func(db *pgxpool.Pool) error {
		svc, _ := newService(c.cfg, db, c.log)
		id, err := svc.MerchantID(c.ctx, *code)
		if err != nil {
			return err
		}
		return do(svc, db, id)
	})
}

func (c *cli) keep(what string) {
	fmt.Fprintf(c.errOut, "Hãy lưu lại ngay, %s này không xem lại được.\n", what)
}

func createMerchant(c *cli) error {
	code, name := c.flags.String("code", "", "mã"), c.flags.String("name", "", "tên hiển thị")
	email := c.flags.String("email", "", "tài khoản có quyền Quản trị ở merchant này")
	return c.withDB(func(db *pgxpool.Pool) error {
		svc, _ := newService(c.cfg, db, c.log)
		if _, err := svc.CreateMerchant(c.ctx, audit.CLI, *code, *name, *email); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "đã tạo merchant", *code)
		if *email == "" {
			fmt.Fprintln(c.errOut, "Chưa ai vào được trang quản trị của merchant này. Cho quyền bằng: add-member -merchant", *code, "-email <email>")
		}
		return nil
	})
}

func createAPIKey(c *cli) error {
	name := c.flags.String("name", "", "tên hiển thị")
	scopes := c.flags.String("scopes", strings.Join(payment.PluginScopes, ","), "quyền của API key")
	limits := c.flags.String("daily-limit", "", "tổng tiền trừ thẻ mỗi ngày, ví dụ VND=10000000")
	refundLimits := c.flags.String("refund-limit", "", "tổng tiền hoàn cho khách mỗi ngày, ví dụ VND=10000000")
	ips := c.flags.String("ips", "", "IP hoặc CIDR được dùng key, cách nhau bằng dấu phẩy")
	days := c.flags.Int("days", 365, "hạn dùng API key, 0 là không hết hạn")
	bearer := c.flags.Bool("bearer", false, "gửi thẳng key thay vì ký từng yêu cầu")
	return c.withMerchant(func(svc *payment.Service, _ *pgxpool.Pool, merchantID int64) (err error) {
		n := payment.NewAPIKey{Name: *name, Scopes: list(*scopes), Bearer: *bearer, AllowedIPs: list(*ips), ValidFor: time.Duration(*days) * 24 * time.Hour}
		if n.DailyLimits, err = parseLimits("-daily-limit", list(*limits)); err != nil {
			return err
		}
		if n.RefundLimits, err = parseLimits("-refund-limit", list(*refundLimits)); err != nil {
			return err
		}
		key, err := svc.CreateAPIKey(c.ctx, audit.CLI, merchantID, n)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out, key)
		c.keep("key")
		return nil
	})
}

func createChannel(c *cli) error {
	var n payment.NewChannel
	c.flags.StringVar(&n.Code, "code", "", "mã")
	c.flags.StringVar(&n.Name, "name", "", "tên hiển thị")
	c.flags.StringVar(&n.Provider, "provider", "", "mã cổng")
	c.flags.StringVar(&n.Currency, "currency", "VND", "tiền tệ")
	c.flags.Int64Var(&n.MinAmount, "min", 1000, "số tiền tối thiểu, đơn vị nhỏ nhất")
	c.flags.Int64Var(&n.MaxAmount, "max", 50_000_000, "số tiền tối đa, đơn vị nhỏ nhất")
	return c.withMerchant(func(svc *payment.Service, _ *pgxpool.Pool, merchantID int64) error {
		if err := json.NewDecoder(c.in).Decode(&n.Config); err != nil {
			return fmt.Errorf("cấu hình trên stdin phải là JSON {\"trường\":\"giá trị\"}: %w", err)
		}
		ch, err := svc.CreateChannel(c.ctx, audit.CLI, merchantID, n)
		if err != nil {
			return err
		}
		fmt.Fprintln(c.out, "webhook URL:", svc.WebhookURL(ch))
		return nil
	})
}

func setWebhook(c *cli) error {
	url := c.flags.String("url", "", "nơi ứng dụng nhận webhook")
	return c.withMerchant(func(_ *payment.Service, db *pgxpool.Pool, merchantID int64) error {
		secret, err := notify.New(db, c.cfg.Box, c.cfg.AllowPrivateWebhooks, c.log).SetURL(c.ctx, audit.CLI, merchantID, *url)
		if err != nil {
			return err
		}
		if secret == "" {
			fmt.Fprintln(c.errOut, "đã đổi địa chỉ, khoá ký giữ nguyên")
			return nil
		}
		fmt.Fprintln(c.out, secret)
		c.keep("khoá")
		return nil
	})
}

func setOrigins(c *cli) error {
	origins := c.flags.String("origins", "", "tên miền khách được quay về, dạng https://shop.example, cách nhau bằng dấu phẩy")
	return c.withMerchant(func(svc *payment.Service, _ *pgxpool.Pool, merchantID int64) error {
		err := svc.SetReturnOrigins(c.ctx, audit.CLI, merchantID, list(*origins))
		if err == nil {
			fmt.Fprintln(c.out, "đã lưu")
		}
		return err
	})
}

func rotateKeys(c *cli) error {
	return c.withDB(func(db *pgxpool.Pool) error {
		svc, _ := newService(c.cfg, db, c.log)
		n, err := svc.RotateKeys(c.ctx, audit.CLI, c.cfg.UserKeys)
		if err == nil {
			fmt.Fprintf(c.out, "đã mã hoá lại %d khoá\n", n)
		}
		return err
	})
}

func replaceKey(c *cli) error {
	return c.withMerchant(func(svc *payment.Service, _ *pgxpool.Pool, merchantID int64) error {
		n, err := svc.ReplaceMerchantKey(c.ctx, audit.CLI, merchantID)
		if err == nil {
			fmt.Fprintf(c.out, "đã đổi khoá và niêm phong lại %d mục\n", n)
			fmt.Fprintln(c.errOut, "Key của cổng có thể đã lộ cùng khoá cũ: hãy đổi cả ở phía cổng.")
		}
		return err
	})
}

func createAdmin(c *cli) error {
	email := c.flags.String("email", "", "email người quản trị")
	return c.withDB(func(db *pgxpool.Pool) error {
		pw, err := account.New(db, c.cfg.UserKeys).CreateUser(c.ctx, audit.CLI, *email, true)
		if err == nil {
			fmt.Fprintln(c.out, "mật khẩu:", pw)
			c.keep("mật khẩu")
			fmt.Fprintln(c.errOut, "Đăng nhập tại", c.cfg.AdminURL+"/admin/")
		}
		return err
	})
}

func addMember(c *cli) error {
	email := c.flags.String("email", "", "email người quản trị")
	return c.withMerchant(func(_ *payment.Service, db *pgxpool.Pool, merchantID int64) error {
		err := account.New(db, c.cfg.UserKeys).SetMember(c.ctx, audit.CLI, merchantID, *email, account.Admin)
		if err == nil {
			fmt.Fprintln(c.out, "đã cho quyền Quản trị")
		}
		return err
	})
}

func (c *cli) withUser(do func(acc *account.Service, id int64) error) error {
	email := c.flags.String("email", "", "email của tài khoản")
	return c.withDB(func(db *pgxpool.Pool) error {
		acc := account.New(db, c.cfg.UserKeys)
		id, err := acc.UserID(c.ctx, *email)
		if err != nil {
			return err
		}
		return do(acc, id)
	})
}

func resetPassword(c *cli) error {
	return c.withUser(func(acc *account.Service, id int64) error {
		pw, err := acc.ResetPassword(c.ctx, audit.CLI, id)
		if err == nil {
			fmt.Fprintln(c.out, "mật khẩu:", pw)
		}
		return err
	})
}

func resetTOTP(c *cli) error {
	return c.withUser(func(acc *account.Service, id int64) error {
		err := acc.ResetTOTP(c.ctx, audit.CLI, id)
		if err == nil {
			fmt.Fprintln(c.out, "đã gỡ, lần đăng nhập sau phải thiết lập lại")
		}
		return err
	})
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

// list tách chuỗi theo dấu phẩy, bỏ phần rỗng.
func list(v string) (out []string) {
	for s := range strings.SplitSeq(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
