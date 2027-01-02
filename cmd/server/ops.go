package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dh06dt2006-wq/paymentgateway/internal/account"
	"github.com/dh06dt2006-wq/paymentgateway/internal/config"
	"github.com/dh06dt2006-wq/paymentgateway/internal/ops"
	"github.com/dh06dt2006-wq/paymentgateway/internal/payment"
	"github.com/dh06dt2006-wq/paymentgateway/internal/secret"
	"github.com/dh06dt2006-wq/paymentgateway/internal/store"
)

// Các lệnh cho kịch bản cài đặt, sao lưu và nâng cấp ở deploy/private.

func runCheck(c *cli) error {
	if err := c.load(); err != nil {
		return err
	}
	ctx := store.System(c.ctx)
	db, err := store.Pool(ctx, c.cfg.DatabaseURL) // không nâng cấp database
	if err != nil {
		return err
	}
	defer db.Close()
	bad := 0
	for _, r := range newChecker(db, c.cfg).Run(ctx) {
		if r.Level == ops.Bad {
			bad++
		}
		fmt.Fprintf(c.out, "%-6s %s: %s\n", r.Mark(), r.Name, r.Detail)
	}
	if bad > 0 {
		return fmt.Errorf("%d mục hỏng", bad)
	}
	return nil
}

func newChecker(db *pgxpool.Pool, cfg config.Config) ops.Checker {
	return ops.Checker{DB: db, Cfg: cfg, Svc: payment.New(db, nil, cfg.Box, cfg.PublicURL, nil)}
}

func setupLink(c *cli) error {
	return c.withDB(func(db *pgxpool.Pool) error {
		token, err := account.New(db, c.cfg.UserKeys).NewSetupToken(c.ctx)
		if err == nil {
			fmt.Fprintln(c.out, c.cfg.AdminURL+"/admin/setup?token="+token)
			fmt.Fprintf(c.errOut, "Link dùng được một lần, trong %d phút. Đừng gửi cho người khác.\n", int(account.SetupTTL.Minutes()))
		}
		return err
	})
}

// masterKeys: bản sao lưu dùng khoá suy ra từ MASTER_KEYS. Bản trung tâm dùng KMS thì sao lưu bằng công cụ của database.
func (c *cli) masterKeys() (*secret.Keyring, error) {
	err := c.load()
	if err == nil && c.cfg.Keys == nil {
		err = errors.New("lệnh này cần MASTER_KEYS")
	}
	return c.cfg.Keys, err
}

// publicKey in giá trị MASTER_PUBLIC_KEY cho tiến trình ROLE=admin.
func publicKey(c *cli) error {
	k, err := c.masterKeys()
	if err == nil {
		fmt.Fprintln(c.out, k.PublicKey())
	}
	return err
}

func backupSeal(c *cli) error {
	k, err := c.masterKeys()
	if err != nil {
		return err
	}
	return k.SealBackup(c.out, c.in, currentVersion(), time.Now())
}

// backupOpen giải mã ra stdout. -info chỉ in lúc tạo, phiên bản và khoá chính đã dùng.
func backupOpen(c *cli) error {
	info := c.flags.Bool("info", false, "chỉ in thông tin của bản sao lưu")
	k, err := c.masterKeys()
	if *info { // không cần khoá
		b, err := secret.ReadBackupInfo(c.in)
		if err == nil {
			fmt.Fprintln(c.out, b.CreatedAt.Format(time.RFC3339), b.Version, b.KeyID)
		}
		return err
	}
	if err != nil {
		return err
	}
	_, err = k.OpenBackup(c.out, c.in)
	return err
}

func (c *cli) at() *time.Time {
	t := new(time.Time)
	c.flags.Func("at", "thời điểm của bản sao lưu, dạng 2026-01-02T15:04:05Z", func(s string) (err error) {
		*t, err = time.Parse(time.RFC3339, s)
		return err
	})
	return t
}

var errNoTime = errors.New("thiếu -at, thời điểm của bản sao lưu")

func markBackup(c *cli) error {
	at := c.at()
	verified := c.flags.Bool("verified", false, "đã khôi phục thử thành công")
	return c.withDB(func(db *pgxpool.Pool) error {
		if at.IsZero() {
			return errNoTime
		}
		return ops.MarkBackup(c.ctx, db, *at, *verified)
	})
}

// withNamedDB làm trên một database khác cùng máy chủ, như bản vừa khôi phục.
func (c *cli) withNamedDB(do func(db *pgxpool.Pool) error) error {
	name := c.flags.String("db", "", "tên database cần xử lý")
	if err := c.load(); err != nil {
		return err
	}
	if *name == "" {
		return errors.New("thiếu -db, tên database cần xử lý")
	}
	u, err := config.WithDatabase(c.cfg.DatabaseURL, *name)
	if err != nil {
		return err
	}
	c.ctx = store.System(c.ctx)
	db, err := store.Open(c.ctx, u)
	if err != nil {
		return err
	}
	defer db.Close()
	return do(db)
}

func verifyData(c *cli) error {
	return c.withNamedDB(func(db *pgxpool.Pool) error {
		s, err := ops.VerifyData(c.ctx, db, payment.New(db, nil, c.cfg.Box, c.cfg.PublicURL, nil), c.cfg.UserKeys)
		if err != nil {
			return err
		}
		latest := "chưa có giao dịch nào"
		if s.Latest != nil {
			latest = "giao dịch mới nhất lúc " + s.Latest.In(time.FixedZone("ICT", 7*3600)).Format("02/01/2006 15:04")
		}
		fmt.Fprintf(c.out, "%d merchant, %d kênh, %d thanh toán, %d giao dịch, %s\n", s.Merchants, s.Channels, s.Payments, s.Transactions, latest)
		return nil
	})
}

func afterRestore(c *cli) error {
	at := c.at()
	return c.withNamedDB(func(db *pgxpool.Pool) error {
		if at.IsZero() {
			return errNoTime
		}
		paused, err := ops.AfterRestore(c.ctx, db, *at)
		if err == nil {
			fmt.Fprintf(c.out, "đã tạm dừng %d lịch trừ thẻ và huỷ mọi phiên đăng nhập\n", paused)
		}
		return err
	})
}
